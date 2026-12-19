package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"strings"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

var errTransfer = errors.New("PostgreSQL transfer failed")

type TransferTotals struct {
	Rows   int64  `json:"rows"`
	Pages  int64  `json:"pages"`
	SHA256 string `json:"sha256"`
}

type TransferReport struct {
	Owners       map[string]TransferTotals `json:"owners"`
	ExcludedRows map[string]int64          `json:"excluded_rows"`
	Rewrites     TransferRewrites          `json:"rewrites"`
}

type TransferRewrites struct {
	JobsCanceled         int64 `json:"jobs_canceled"`
	RunsAborted          int64 `json:"runs_aborted"`
	AttemptsAborted      int64 `json:"attempts_aborted"`
	SealedWithoutWitness int64 `json:"sealed_without_replay_witness"`
}

type transferTable struct {
	name    string
	columns []string
	keys    int
	digest  hash.Hash
	totals  TransferTotals
}

func transferTables() map[string]*transferTable {
	tables := make(map[string]*transferTable)
	add := func(name, cols string, keys int) {
		h := sha256.New()
		h.Write([]byte("phebs-transfer-v1\x00" + name + "\x00" + cols + "\x00"))
		tables[name] = &transferTable{name: name, columns: strings.Split(cols, ","), keys: keys, digest: h}
	}
	add("auth_setup", "singleton,completed_at", 1)
	add("auth_user", "id,email,normalized_email,display_name,password_hash,oidc_issuer,oidc_subject,is_admin,disabled,created_at,updated_at,last_login_at", 1)
	add("api_key", keyColumns, 1)
	add("auth_session", "token_hash,data,expiry", 1)
	add("audit_event", "id,action,target,actor_id,actor_email,api_key_id,auth_method,source_ip,status,created_at", 1)
	add("usage_event", "id,kind,actor_id,api_key_id,repos,match_count,file_count,duration_ms,created_at", 1)
	add("repo", "name,display_name,clone_url,web_url,default_branch,is_fork,is_archived,is_public,metadata,pushed_at,external_id,host_type,host_url,incarnation,source_epoch,evidence_revision,deleting,indexed_at,head,revisions,analysis_unit,latest_status,caller_revision", 1)
	add("repo_connection", "connection,repo", 2)
	add("repo_permission", "repo,identity", 2)
	add("job", "kind,id,target,status,attempts,error,created_at,not_before,claimed_at,heartbeat_at,finished_at,claimed_by,lease,recovery,force", 2)
	add("typed_index_intent", "repo,body", 1)
	add("evidence_run", runColumns, 1)
	add("evidence_atom", "id,payload", 1)
	add("evidence_occurrence", "run_id,id,atom,payload", 2)
	add("evidence_assertion", "run_id,id,predicate,subject,object_value,lineage,unresolved,refs,payload", 2)
	add("evidence_chunk", "run_id,id,digest,facts,rows_count,refs", 2)
	add("evidence_attempt", "scope,repo,run_id,status,payload", 1)
	add("evidence_outcome", "repo,domain,scope,repair,payload", 2)
	add("proof_bundle", "id,content,repositories,run_ids,retained_sec,retained_ns", 1)
	add("evidence_pin", "run_id,owner,owner_key,partitioned,proof_id", 2)
	add("service_object", "digest,payload", 1)
	add("service_authority", "identity,logical_digest", 1)
	add("catalog_history", "digest,repo,backend,recorded,authority,collecting,logical_bytes", 1)
	add("catalog_edge", "root,member", 2)
	add("service_candidate", "repo,backend,root,revision,published", 2)
	add("service_summary", "repo,backend,revision,digest,payload", 3)
	add("service_state", "repo,backend,service_key,revision,payload", 4)
	add("service_reference", "generation,repo,root,payload", 1)
	add("service_selector", "repo,backend,revision,payload", 1)
	return tables
}

// TransferOffline rechecks the target under the installation lock. A
// rehearsal follows the same import and validation path through rollback.
func TransferOffline(ctx context.Context, cfg config.Storage, expected TransferTarget, source *store.Surreal, at time.Time, cut TransferCutover) (*TransferReport, error) {
	c, err := poolConfig(cfg, migrator)
	if err != nil {
		return nil, err
	}
	conn, err := pgx.ConnectConfig(ctx, c.ConnConfig)
	if err != nil {
		return nil, failure(ctx, errConnection)
	}
	defer closeSession(conn)
	if err := c.AfterConnect(ctx, conn); err != nil {
		return nil, err
	}
	got, err := inspectLockedTransferTarget(ctx, conn)
	if err != nil {
		return nil, err
	}
	if got != expected {
		return nil, ErrIdentity
	}
	if cut.Validate == nil {
		return nil, errTransfer
	}
	if cut.Install != nil {
		if cut.Binding == "" || cut.Target == "" || cut.Stage == "" {
			return nil, errTransfer
		}
		if err := quarantineTarget(ctx, conn, got.Installation, cut.Binding, cut.Target); err != nil {
			return nil, failure(ctx, errTransfer)
		}
		if err := bindDirectory(cut.Stage, got.Installation, 0); err != nil {
			return nil, ErrIdentity
		}
		if err := bindRestoreReceipt(cut.Stage, got.Installation, cut.Binding, cut.Target, true); err != nil {
			return nil, ErrIdentity
		}
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, failure(ctx, errTransfer)
	}
	// Closing the dedicated session also aborts the transaction on failure.
	if _, err := tx.Exec(ctx, "SET LOCAL synchronous_commit = on; SET LOCAL idle_in_transaction_session_timeout = 0; SET LOCAL statement_timeout = 0"); err != nil {
		return nil, failure(ctx, errTransfer)
	}
	tables := transferTables()
	// Do not silently omit a new durable owner added to native recovery.
	if len(tables) != len(archiveTables) {
		return nil, errTransfer
	}
	for _, name := range archiveTables {
		if tables[name] == nil {
			return nil, errTransfer
		}
	}
	report := &TransferReport{Owners: make(map[string]TransferTotals, len(tables))}
	if err := source.VisitOfflineRows(ctx, transferWriters(ctx, tx, tables, at, &report.Rewrites)); err != nil {
		return nil, failure(ctx, fmt.Errorf("%w: %w", errTransfer, err))
	}
	if err := source.VisitOfflineEvidence(ctx, evidenceWriters(ctx, tx, tables, &report.Rewrites)); err != nil {
		return nil, failure(ctx, fmt.Errorf("%w: %w", errTransfer, err))
	}
	if err := reconcileEvidence(ctx, tx); err != nil {
		return nil, err
	}
	if err := source.VisitOfflineServices(ctx, serviceWriters(ctx, tx, tables)); err != nil {
		return nil, failure(ctx, fmt.Errorf("%w: %w", errTransfer, err))
	}
	var linked bool
	err = tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM phebs.api_key k WHERE k.user_id<>$1 AND NOT EXISTS
 (SELECT FROM phebs.auth_user u WHERE u.id=k.user_id))
 AND NOT EXISTS (SELECT FROM phebs.job WHERE lease<>'' OR status IN ('claimed','running'))`, store.LegacyAPIKeyUserID).Scan(&linked)
	if err != nil || !linked {
		return nil, failure(ctx, errTransfer)
	}
	for name, t := range tables {
		var count int64
		expectedRows := t.totals.Rows
		// A source with no setup guard keeps the pristine target singleton.
		if name == "auth_setup" && expectedRows == 0 {
			expectedRows = 1
		}
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM phebs."+name).Scan(&count); err != nil || count != expectedRows {
			return nil, failure(ctx, errTransfer)
		}
		t.totals.SHA256 = fmt.Sprintf("sha256:%x", t.digest.Sum(nil))
		report.Owners[name] = t.totals
	}
	if err := cut.Validate(ArchiveView{tx}); err != nil {
		return nil, failure(ctx, errService)
	}
	if cut.Install != nil {
		if err := commitTransfer(ctx, tx, got.Installation, cut); err != nil {
			return nil, err
		}
		return report, nil
	}
	if err := tx.Rollback(ctx); err != nil {
		return nil, failure(ctx, errTransfer)
	}
	if err := checkEmptyTables(ctx, conn); err != nil {
		return nil, err
	}
	return report, ctx.Err()
}

// Keep the binary report in its original column order. Pins are keyed by
// the owner digest, not by the preceding unbounded owner text.
func (t *transferTable) keyIndex(i int) int {
	if t.name == "evidence_pin" && i == 1 {
		return 2
	}
	return i
}

// Fetch only this page by primary key, preserving the source scan order.
// Keys are always parameters. All identifiers come from transferTables.
func (t *transferTable) pageQuery(batch [][]any) (string, []any, error) {
	args := []any{pgx.QueryResultFormats{pgx.BinaryFormatCode}}
	if t.name == "auth_setup" {
		return "SELECT * FROM phebs.auth_setup", args, nil
	}
	var arrays, keys, on []string
	for i := 0; i < t.keys; i++ {
		index := t.keyIndex(i)
		col := t.columns[index]
		kind := "text"
		switch col {
		case "owner_key":
			kind = "bytea"
		case "revision":
			kind = "bigint"
		}
		vals := make([]any, len(batch))
		for j, row := range batch {
			if index >= len(row) || row[index] == nil {
				return "", nil, errTransfer
			}
			if kind == "text" {
				if key, ok := row[index].(string); !ok || key == "" {
					return "", nil, errTransfer
				}
			}
			vals[j] = row[index]
		}
		args = append(args, vals)
		keys = append(keys, col)
		arrays = append(arrays, fmt.Sprintf("$%d::%s[]", i+1, kind))
		// The parameter arrays have default collation. Let each table
		// column supply its own collation so its index matches the join,
		// including composite keys with differently collated columns.
		on = append(on, "r."+col+"=k."+col)
	}
	sql := "SELECT r." + strings.Join(t.columns, ",r.") + " FROM unnest(" + strings.Join(arrays, ",") + ") WITH ORDINALITY AS k(" + strings.Join(keys, ",") + ",ord) JOIN phebs." + t.name + " r ON " + strings.Join(on, " AND ") + " ORDER BY k.ord"
	return sql, args, nil
}

// Compare every field in its PostgreSQL binary representation, distinguishing
// NULL from empty bytes. Hash length-prefixed fields in source record order.
func (t *transferTable) copyPage(ctx context.Context, tx pgx.Tx, batch [][]any) error {
	if len(batch) == 0 || len(batch) > archiveRows {
		return errTransfer
	}
	if t.name == "auth_setup" {
		if _, err := tx.Exec(ctx, "DELETE FROM phebs.auth_setup WHERE completed_at IS NULL"); err != nil {
			return errTransfer
		}
	}
	n, err := tx.CopyFrom(ctx, pgx.Identifier{"phebs", t.name}, t.columns, pgx.CopyFromRows(batch))
	if err != nil || n != int64(len(batch)) {
		return errors.New("copy rejected")
	}
	sql, args, err := t.pageQuery(batch)
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return errTransfer
	}
	defer rows.Close()
	fields := rows.FieldDescriptions()
	if len(fields) != len(t.columns) {
		return errTransfer
	}
	for _, row := range batch {
		if !rows.Next() {
			return errTransfer
		}
		for i, v := range rows.RawValues() {
			if fields[i].Name != t.columns[i] {
				return errors.New("column order mismatch")
			}
			want, err := tx.Conn().TypeMap().Encode(fields[i].DataTypeOID, pgx.BinaryFormatCode, row[i], make([]byte, 0))
			if err != nil || (want == nil) != (v == nil) || !bytes.Equal(want, v) {
				return fmt.Errorf("mismatched %s column", t.columns[i])
			}
			size := len(v)
			if v == nil {
				size = -1
			}
			t.digest.Write(binary.BigEndian.AppendUint64(nil, uint64(size)))
			t.digest.Write(v)
		}
	}
	if rows.Next() || rows.Err() != nil {
		return errTransfer
	}
	t.totals.Rows += n
	t.totals.Pages++
	return nil
}
