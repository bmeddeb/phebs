package postgres

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

var errArchive = errors.New("invalid PostgreSQL data archive")

// Fixed order is also the foreign key order. A backup never supplies SQL,
// identifiers, schema objects, roles or a replacement installation row.
var archiveTables = []string{
	"auth_setup", "auth_user", "api_key", "auth_session", "audit_event", "usage_event",
	"repo", "repo_connection", "repo_permission", "job", "typed_index_intent",
	"service_object", "service_authority", "catalog_history", "catalog_edge", "service_candidate",
	"service_summary", "service_state", "service_reference", "service_selector",
	"evidence_run", "evidence_atom", "evidence_occurrence", "evidence_assertion", "evidence_chunk",
	"evidence_attempt", "evidence_outcome", "proof_bundle", "evidence_pin",
}

// Omitted tables still have to be empty on first admission. Startup rebuilds
// derived control rows from canonical data and verified local artifacts.
var regeneratedTables = []string{
	"candidate_manifest", "resolver_catalog", "resolver_declaration", "caller_admission",
	"caller_publication", "caller_outcome", "current_job", "generation_repo", "generation_schedule",
	"generation_chunk", "service_plan", "service_drain", "typed_index_request", "typed_index_attempt",
	"typed_index_state", "typed_index_current", "typed_index_plan", "typed_retirement", "lifecycle_cursor", "evidence_root",
}

const (
	archiveRows   = 128
	archivePage   = 8 << 20
	archiveMaxRow = 128 << 20
	copyPrefix    = "PGCOPY\n\xff\r\n\x00\x00\x00\x00\x00\x00\x00\x00\x00"
	// The evidence pin trigger reconstitutes pin counts. Roots are derived.
	runColumns = "id,repo,scope,head,unit,domain,started,metadata,status,candidate,binding,plan,seal,seal_hash,refused,active,facts,rows_count,refs,chunks"
)

func archiveHeader(src BackupSource) string {
	return fmt.Sprintf("phebs-postgresql-binary-v1 %d %s %d\n", src.SchemaVersion, src.Installation, src.Epoch)
}

func archiveSelect(table string) string {
	switch table {
	case "evidence_run":
		// Unsealed work has no worker after restore. Preserve sealed bytes and
		// their pins, but never leave an incomplete partition permanently active.
		return `SELECT id,repo,scope,head,unit,domain,started,metadata,
 CASE WHEN status='staged' AND seal='' THEN 'aborted' ELSE status END,
 candidate,binding,plan,seal,seal_hash,refused,false,facts,rows_count,refs,chunks FROM phebs.evidence_run`
	case "evidence_attempt":
		return `SELECT scope,repo,run_id,CASE WHEN status='staged' AND NOT EXISTS
 (SELECT FROM phebs.evidence_run r WHERE r.id=a.run_id AND r.seal<>'') THEN 'aborted' ELSE status END,payload FROM phebs.evidence_attempt a`
	case "evidence_outcome":
		// Match ClearAllCandidateManifestPublications when retiring a pointer.
		return "SELECT o.* FROM phebs.evidence_outcome o WHERE NOT EXISTS(SELECT FROM phebs.candidate_manifest c WHERE c.repo=o.repo)"
	case "repo":
		// Retiring the caller pointer must invalidate old visibility receipts.
		return `SELECT name,display_name,clone_url,web_url,default_branch,is_fork,is_archived,is_public,metadata,pushed_at,
      external_id,host_type,host_url,incarnation,source_epoch,evidence_revision,deleting,indexed_at,head,revisions,
      analysis_unit,latest_status,caller_revision+CASE WHEN EXISTS(SELECT FROM phebs.caller_publication p WHERE p.repo=r.name) THEN 1 ELSE 0 END
      FROM phebs.repo r`
	case "job":
		// Preserve IDs and history but never transfer an in-flight lease or
		// dispatch work against source-specific publications or workspaces.
		return `SELECT kind,id,target,CASE WHEN retire THEN 'canceled' ELSE status END,attempts,
      CASE WHEN retire THEN 'interrupted by restore' ELSE error END,created_at,not_before,claimed_at,heartbeat_at,
      CASE WHEN retire THEN ARRAY[extract(epoch FROM transaction_timestamp())::bigint,0::bigint] ELSE finished_at END,
      claimed_by,''::text,recovery,force FROM
      (SELECT *,status IN ('claimed','running') OR (status='pending' AND kind NOT IN
      ('connection_sync_job','repo_fetch_job','indexing_job')) AS retire FROM phebs.job) j`
	case "service_state", "service_summary":
		// Exclude uncommitted prefixes of a V3 activation or reconciliation.
		return "SELECT v.* FROM phebs." + table + ` v WHERE backend<>'v3' OR revision<=coalesce(
      (SELECT revision FROM phebs.service_selector s WHERE s.repo=v.repo AND s.backend='v3'),0)`
	default:
		return "SELECT * FROM phebs." + table
	}
}

func writeArchive(ctx context.Context, tx pgx.Tx, out io.Writer, src BackupSource) error {
	w := bufio.NewWriter(out)
	if _, err := w.WriteString(archiveHeader(src)); err != nil {
		return err
	}
	for _, name := range archiveTables {
		if _, err := w.WriteString(name + "\n"); err != nil {
			return err
		}
		if err := exportRows(ctx, tx, w, name); err != nil {
			return fmt.Errorf("export %s: %w", name, err)
		}
	}
	return w.Flush()
}

// Preserve bytea and nanosecond pairs without a JSON or text conversion.
// Use the PostgreSQL binary COPY row representation in bounded frames.
func exportRows(ctx context.Context, tx pgx.Tx, w io.Writer, name string) error {
	// Explicit projections must track migrations even for empty tables.
	// Only the two trigger-maintained counters are absent from the COPY.
	var expected int
	switch name {
	case "repo", "job", "evidence_run", "evidence_attempt":
		err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_catalog.pg_attribute
        WHERE attrelid=to_regclass('phebs.' || $1::text) AND attnum>0 AND NOT attisdropped
        AND NOT ($1::text='evidence_run' AND attname IN ('pins','roots'))`, name).Scan(&expected)
		if err != nil || expected == 0 {
			return failure(ctx, errBackupSnapshot)
		}
	}
	rows, err := tx.Query(ctx, archiveSelect(name), pgx.QueryResultFormats{pgx.BinaryFormatCode})
	if err != nil {
		return failure(ctx, errBackupSnapshot)
	}
	defer rows.Close()
	if expected != 0 && len(rows.FieldDescriptions()) != expected {
		return fmt.Errorf("%w: projection differs from table column count", errArchive)
	}
	var page []byte
	var count uint32
	flush := func() error {
		var header [8]byte
		binary.BigEndian.PutUint32(header[:4], count)
		binary.BigEndian.PutUint32(header[4:], uint32(len(page)))
		if _, err := w.Write(header[:]); err != nil {
			return err
		}
		if _, err := w.Write(page); err != nil {
			return err
		}
		page = page[:0]
		count = 0
		return nil
	}
	for rows.Next() {
		fields := rows.RawValues()
		size := 2 + len(fields)*4
		for _, field := range fields {
			size += len(field)
		}
		if size > archiveMaxRow {
			return errArchive
		}
		if count != 0 && (count == archiveRows || len(page)+size > archivePage) {
			if err := flush(); err != nil {
				return err
			}
		}
		page = binary.BigEndian.AppendUint16(page, uint16(len(fields)))
		for _, field := range fields {
			n := len(field)
			if field == nil {
				n = -1
			}
			page = binary.BigEndian.AppendUint32(page, uint32(n))
			page = append(page, field...)
		}
		count++
	}
	if rows.Err() != nil {
		return failure(ctx, errBackupSnapshot)
	}
	if count != 0 {
		if err := flush(); err != nil {
			return err
		}
	}
	return flush()
}

// Validate the administrator's canonical profile before any import. Like
// SurrealDB restore, keep its epoch but require explicit reinstallation.
func restoredIntents(ctx context.Context, data []byte, count uint32) ([]byte, error) {
	var out []byte
	for ; count > 0; count-- {
		if len(data) < 2 || binary.BigEndian.Uint16(data) != 2 {
			return nil, errArchive
		}
		data = data[2:]
		var values [2][]byte
		for i := range values {
			if len(data) < 4 {
				return nil, errArchive
			}
			size := binary.BigEndian.Uint32(data)
			data = data[4:]
			if size == 0 || size > uint32(len(data)) {
				return nil, errArchive
			}
			values[i], data = data[:size], data[size:]
		}
		intent, _, err := store.DecodeTypedIndexIntent(ctx, string(values[0]), string(values[1]))
		if err != nil {
			return nil, errArchive
		}
		intent.Desired, intent.Canceled, intent.RestoreRequired = "", false, true
		values[1], err = json.Marshal(intent)
		if err != nil {
			return nil, errArchive
		}
		out = binary.BigEndian.AppendUint16(out, 2)
		for _, v := range values {
			out = binary.BigEndian.AppendUint32(out, uint32(len(v)))
			out = append(out, v...)
		}
	}
	if len(data) != 0 {
		return nil, errArchive
	}
	return out, nil
}

func validRows(data []byte, n uint32) bool {
	for ; n > 0; n-- {
		if len(data) < 2 {
			return false
		}
		fields := int(binary.BigEndian.Uint16(data))
		if fields == 0 || fields > 1600 {
			return false
		}
		data = data[2:]
		for ; fields > 0; fields-- {
			if len(data) < 4 {
				return false
			}
			size := int32(binary.BigEndian.Uint32(data))
			data = data[4:]
			if size < -1 || int(size) > len(data) {
				return false
			}
			if size > 0 {
				data = data[size:]
			}
		}
	}
	return len(data) == 0
}

type archivePageReader func(string, int64, uint32, []byte) error

func walkArchive(ctx context.Context, in io.Reader, src BackupSource, visit archivePageReader) (int64, error) {
	r := bufio.NewReader(in)
	expect := func(s string) bool {
		b := make([]byte, len(s))
		_, err := io.ReadFull(r, b)
		return err == nil && bytes.Equal(b, []byte(s))
	}
	if !src.Valid() || !expect(archiveHeader(src)) {
		return 0, errArchive
	}
	var page []byte
	var position int64
	for _, table := range archiveTables {
		if !expect(table + "\n") {
			return 0, errArchive
		}
		var total int64
		for {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
			var header [8]byte
			if _, err := io.ReadFull(r, header[:]); err != nil {
				return 0, errArchive
			}
			count, size := binary.BigEndian.Uint32(header[:4]), binary.BigEndian.Uint32(header[4:])
			if count == 0 && size == 0 {
				break
			}
			if count == 0 || count > archiveRows || size == 0 || size > archiveMaxRow || size > archivePage && count != 1 {
				return 0, errArchive
			}
			if cap(page) < int(size) {
				page = make([]byte, size)
			}
			page = page[:size]
			if _, err := io.ReadFull(r, page); err != nil {
				return 0, errArchive
			}
			body := page
			if table == "typed_index_intent" {
				var err error
				body, err = restoredIntents(ctx, page, count)
				if err != nil {
					return 0, err
				}
			} else if !validRows(page, count) {
				return 0, errArchive
			}
			if visit != nil {
				if err := visit(table, position, count, body); err != nil {
					return 0, err
				}
			}
			position++
			total += int64(count)
		}
		if table == "auth_setup" && total != 1 {
			return 0, errArchive
		}
	}
	if _, err := r.ReadByte(); err != io.EOF {
		return 0, errArchive
	}
	return position, ctx.Err()
}

// VerifyArchive checks the complete frame stream before target admission.
func VerifyArchive(ctx context.Context, in io.Reader, src BackupSource) error {
	_, err := walkArchive(ctx, in, src, nil)
	return err
}
