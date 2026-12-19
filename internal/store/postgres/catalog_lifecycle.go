package postgres

import (
	"context"
	"encoding/json"
	"errors"

	sc "github.com/bmeddeb/phebs/internal/servicecatalog"
	v3 "github.com/bmeddeb/phebs/internal/servicecatalogv3"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

// Schema 18 stored only the bytes of superseded roots. They have no reliable
// wall time. Protect all ties until newer dated rows fill the rollback floor.
func indexCatalogHistory(ctx context.Context, tx pgx.Tx) error {
	after := ""
	for {
		var digest string
		var raw []byte
		err := tx.QueryRow(ctx, "SELECT digest,payload FROM phebs.service_object WHERE digest>$1 ORDER BY digest LIMIT 1", after).Scan(&digest, &raw)
		if errors.Is(err, pgx.ErrNoRows) {
			_, err = tx.Exec(ctx, "UPDATE phebs.catalog_history SET recorded='-infinity'")
			return err
		}
		if err != nil {
			return err
		}
		after = digest
		if r, e := v3.DecodeRoot(raw); e == nil && r.Digest == digest {
			if err := recordV3(ctx, tx, r); err != nil {
				return err
			}
			continue
		}
		var p sc.Publication
		if json.Unmarshal(raw, &p) == nil && p.GenerationDigest == digest && sc.ValidatePublication(p, false) == nil {
			if err := recordCatalog(ctx, tx, p.Repository, legacy, digest, 0, ""); err != nil {
				return err
			}
		} else if callerDigest(raw) != digest {
			return errService
		}
	}
}

func recordCatalog(ctx context.Context, tx pgx.Tx, repo, backend, digest string, logical int, authority string) error {
	tag, err := tx.Exec(ctx, `INSERT INTO phebs.catalog_history as h(digest,repo,backend,logical_bytes,recorded,authority)
 VALUES($1,$2,$3,$4,date_trunc('second',transaction_timestamp()),nullif($5,'')) ON CONFLICT(digest) DO UPDATE SET collecting=false
 WHERE h.repo=excluded.repo AND h.backend=excluded.backend AND h.logical_bytes=excluded.logical_bytes
 AND h.authority IS NOT DISTINCT FROM excluded.authority`, digest, repo, backend, logical, authority)
	if err != nil {
		return serviceErr(ctx, err)
	}
	if tag.RowsAffected() != 1 {
		return store.ErrConflict
	}
	return nil
}

// Publication holds the same repository lock as sweepCatalog. Clearing
// collecting and filling in every missing edge from the validated generation
// happen in the candidate transaction, including after a partially drained root.
func recordV3(ctx context.Context, tx pgx.Tx, r v3.Root) error {
	a, err := authorityID(r.Binding.Repository, segmented, r.Binding.Authority, r.Binding.Override)
	if err != nil {
		return err
	}
	if err := recordCatalog(ctx, tx, r.Binding.Repository, segmented, r.Digest, r.LogicalBytes, a); err != nil {
		return err
	}
	var members []string
	for _, list := range [][]v3.MemberDescriptor{r.ServiceMembers, r.PlacementMembers} {
		for _, m := range list {
			members = append(members, m.Digest)
		}
	}
	return serviceExec(ctx, tx, `INSERT INTO phebs.catalog_edge(root,member) SELECT $1,unnest($2::text[]) ON CONFLICT DO NOTHING`, r.Digest, members)
}

func (s *Store) SweepCatalogLifecycle(ctx context.Context, after string, scan, limit, retain int) (store.CatalogLifecycleSweep, error) {
	v, err := s.sweepCatalog(ctx, legacy, after, scan, limit, retain)
	return store.CatalogLifecycleSweep{Cursor: v.Cursor, Scanned: v.Scanned, Deleted: v.Deleted, More: v.More}, err
}
func (s *Store) SweepServiceCatalogV3Lifecycle(ctx context.Context, after string, scan, limit, retain int) (store.ServiceCatalogV3LifecycleSweep, error) {
	return s.sweepCatalog(ctx, segmented, after, scan, limit, retain)
}

// A turn visits one root. Hold the same repository lock as publication,
// activation, recovery pins and selector handoff, then re-read all roots.
// Keep the predecessor until even the final shared edge has been released.
func (s *Store) sweepCatalog(ctx context.Context, backend, after string, scan, limit, retain int) (store.ServiceCatalogV3LifecycleSweep, error) {
	var out store.ServiceCatalogV3LifecycleSweep
	if (after != "" && !store.ValidCallerGenerationDigest(after)) || scan < 1 || scan > 64 || limit < 1 || limit > 16 || retain < 1 || retain > 8 {
		return out, errLifecycle
	}
	type candidate struct{ Digest, Repo string }
	rows, err := readRows(ctx, s, errService, `SELECT digest,repo FROM phebs.catalog_history WHERE backend=$1 AND digest>$2 ORDER BY digest LIMIT 2`, pgx.RowToStructByPos[candidate], backend, after)
	if err != nil || len(rows) == 0 {
		out.More = after != "" && backend == segmented
		return out, err
	}
	r := rows[0]
	if !store.ValidCallerGenerationDigest(r.Digest) || r.Repo == "" {
		return out, errLifecycle
	}
	out.Scanned = 1
	out.More = true
	out.Cursor = r.Digest
	err = s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var name string
		err := tx.QueryRow(ctx, "SELECT name FROM phebs.repo WHERE name=$1 FOR NO KEY UPDATE", r.Repo).Scan(&name)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return serviceErr(ctx, err)
		}
		var collecting, protected bool
		var logical int64
		var authority string
		err = tx.QueryRow(ctx, catalogProtection, r.Repo, backend, r.Digest, retain).Scan(&collecting, &logical, &authority, &protected)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return serviceErr(ctx, err)
		}
		if backend == segmented && !collecting {
			var rev, pin uint64
			err = tx.QueryRow(ctx, `SELECT revision,coalesce((SELECT revision FROM phebs.service_selector WHERE repo=$1 AND backend='v3'),revision)
 FROM phebs.service_summary WHERE repo=$1 AND backend='v3' ORDER BY revision DESC LIMIT 1`, r.Repo).Scan(&rev, &pin)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return serviceErr(ctx, err)
			}
			if rev > 1 {
				n, more, err := sweepServiceVersions(ctx, tx, r.Repo, rev, pin, limit)
				if err != nil {
					return err
				}
				if n > 0 || more {
					out.Deleted = n
					out.Cursor = after
					return nil
				}
			}
		}
		if protected {
			return nil
		}
		if backend == segmented {
			if !collecting {
				out.Cursor = after
				out.RetiredLogicalBytes = logical
				return serviceExec(ctx, tx, "UPDATE phebs.catalog_history SET collecting=true WHERE digest=$1", r.Digest)
			}
			// Foreign keys prevent a concurrent publisher from losing a shared
			// object. Serialize last-edge checks across concurrent drains.
			if err := serviceExec(ctx, tx, "SELECT pg_advisory_xact_lock(72844082)"); err != nil {
				return err
			}
			var member string
			err = tx.QueryRow(ctx, `DELETE FROM phebs.catalog_edge WHERE root=$1 AND member=(SELECT member FROM phebs.catalog_edge WHERE root=$1 ORDER BY member LIMIT 1) RETURNING member`, r.Digest).Scan(&member)
			if err == nil {
				out.Cursor = after
				err = tx.QueryRow(ctx, `DELETE FROM phebs.service_object WHERE digest=$1 AND NOT EXISTS(SELECT FROM phebs.catalog_edge WHERE member=$1) RETURNING octet_length(payload)`, member).Scan(&out.DeletedMemberBytes)
				if errors.Is(err, pgx.ErrNoRows) {
					return nil
				}
				out.Deleted = 1
				return serviceErr(ctx, err)
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return serviceErr(ctx, err)
			}
		}
		out.Deleted = 1
		if err := tx.QueryRow(ctx, "DELETE FROM phebs.service_object WHERE digest=$1 RETURNING octet_length(payload)", r.Digest).Scan(&out.DeletedRootBytes); err != nil {
			return serviceErr(ctx, err)
		}
		if authority != "" {
			return serviceExec(ctx, tx, "DELETE FROM phebs.service_authority WHERE identity=$1 AND NOT EXISTS(SELECT FROM phebs.catalog_history WHERE authority=$1)", authority)
		}
		return nil
	})
	if err != nil {
		return store.ServiceCatalogV3LifecycleSweep{Cursor: after, Scanned: 1}, err
	}
	if len(rows) == 1 && out.Cursor == r.Digest && out.Deleted == 0 {
		out.Cursor = ""
		out.More = false
	}
	return out, nil
}

const catalogProtection = `WITH candidate AS (SELECT root FROM phebs.service_candidate WHERE repo=$1 AND backend=$2)
 SELECT collecting,logical_bytes,coalesce(authority,''),
 EXISTS(SELECT FROM candidate WHERE root=$3)
 OR EXISTS(SELECT FROM phebs.service_reference WHERE root=$3)
 OR EXISTS(SELECT FROM phebs.service_state WHERE desired_root=$3 OR active_root=$3)
 OR EXISTS(SELECT FROM phebs.service_summary WHERE desired_root=$3 OR active_root=$3)
 OR (recorded='-infinity' AND NOT collecting AND
 (SELECT count(*) FROM (SELECT digest FROM phebs.catalog_history WHERE repo=$1 AND backend=$2 AND NOT collecting
 AND recorded>'-infinity' AND digest IS DISTINCT FROM (SELECT root FROM candidate)
 ORDER BY recorded DESC,digest DESC LIMIT $4::int) AS dated)
 < $4::int-CASE WHEN $2='v2' OR EXISTS(SELECT FROM candidate) THEN 1 ELSE 0 END)
 OR $3 IN (SELECT digest FROM phebs.catalog_history WHERE repo=$1 AND backend=$2 AND NOT collecting
 AND digest IS DISTINCT FROM (SELECT root FROM candidate)
 ORDER BY recorded DESC,digest DESC LIMIT ($4::int-CASE WHEN $2='v2' OR EXISTS(SELECT FROM candidate) THEN 1 ELSE 0 END))
 FROM phebs.catalog_history WHERE digest=$3 AND repo=$1 AND backend=$2 FOR UPDATE`

// Root metadata and edges are written atomically. Only unattached member
// objects can need orphan recovery after an offline upgrade.
func (s *Store) RepairServiceCatalogV3Startup(ctx context.Context) (store.ServiceCatalogV3StartupReport, error) {
	var out store.ServiceCatalogV3StartupReport
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		const key = "startup:catalog-orphans"
		var after string
		err := tx.QueryRow(ctx, "SELECT cursor FROM phebs.lifecycle_cursor WHERE owner=$1 FOR UPDATE", key).Scan(&after)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return serviceErr(ctx, err)
		}
		var cursor string
		err = tx.QueryRow(ctx, `WITH page AS MATERIALIZED (
 SELECT digest FROM phebs.service_object WHERE digest>$1 ORDER BY digest LIMIT $2),
 victims AS MATERIALIZED(SELECT digest FROM page o WHERE NOT EXISTS(SELECT FROM phebs.catalog_history h WHERE h.digest=o.digest)
 AND NOT EXISTS(SELECT FROM phebs.catalog_edge WHERE member=o.digest)
 AND NOT EXISTS(SELECT FROM phebs.service_candidate WHERE root=o.digest)
 AND NOT EXISTS(SELECT FROM phebs.service_reference WHERE root=o.digest)
 ORDER BY digest LIMIT $3),
 removed AS (DELETE FROM phebs.service_object USING victims WHERE service_object.digest=victims.digest RETURNING service_object.digest)
 SELECT (SELECT count(*) FROM page),count(*),
 CASE WHEN count(*)=$3 THEN max(digest) ELSE coalesce((SELECT max(digest) FROM page),'') END FROM removed`, after, store.MaxServiceCatalogV3OrphanScan, store.MaxServiceCatalogV3OrphanDelete).Scan(&out.OrphansScanned, &out.OrphansDeleted, &cursor)
		if err != nil {
			return serviceErr(ctx, err)
		}
		out.More = out.OrphansScanned == store.MaxServiceCatalogV3OrphanScan || out.OrphansDeleted == store.MaxServiceCatalogV3OrphanDelete
		if !out.More {
			cursor = ""
		}
		if cursor == after {
			return nil
		}
		_, err = tx.Exec(ctx, `INSERT INTO phebs.lifecycle_cursor AS l(owner,cursor,revision) VALUES($1,$2,1)
 ON CONFLICT(owner) DO UPDATE SET cursor=excluded.cursor,revision=l.revision+1`, key, cursor)
		return serviceErr(ctx, err)
	})
	if err != nil {
		return store.ServiceCatalogV3StartupReport{}, err
	}
	return out, nil
}

// Bound the input to the preimage check even if a long prefix consists
// entirely of live or selected rows. The selector and latest summary are
// reread under the repository lock on every page. The cursor is only a
// progress hint, never authority to discard a version.
func sweepServiceVersions(ctx context.Context, tx pgx.Tx, repo string, rev, pin uint64, limit int) (int, bool, error) {
	var scanned, deleted int
	var key string
	var version uint64
	err := tx.QueryRow(ctx, `WITH page AS MATERIALIZED (
 SELECT service_key,revision FROM phebs.service_state WHERE repo=$1 AND backend='v3'
 AND (service_key,revision)>(coalesce((SELECT service_key FROM phebs.service_drain WHERE repo=$1),''),
 coalesce((SELECT revision FROM phebs.service_drain WHERE repo=$1),0))
 ORDER BY service_key,revision LIMIT 64),
 victims AS MATERIALIZED (
 SELECT service_key,revision FROM page x WHERE x.revision<$2 AND EXISTS(
 SELECT FROM phebs.service_state y WHERE y.repo=$1 AND y.backend='v3' AND y.service_key=x.service_key
 AND y.revision>x.revision AND y.revision<=CASE WHEN x.revision<=$3 THEN $3 ELSE $2 END)
 ORDER BY service_key,revision LIMIT $4),
 removed AS (DELETE FROM phebs.service_state s USING victims v WHERE s.repo=$1 AND s.backend='v3'
 AND s.service_key=v.service_key AND s.revision=v.revision RETURNING s.revision),
 last_row AS (SELECT service_key,revision FROM page ORDER BY service_key DESC,revision DESC LIMIT 1)
 SELECT (SELECT count(*) FROM page),(SELECT count(*) FROM removed),
 coalesce((SELECT service_key FROM last_row),''),coalesce((SELECT revision FROM last_row),0)`, repo, rev, pin, limit).Scan(&scanned, &deleted, &key, &version)
	if err != nil {
		return 0, false, serviceErr(ctx, err)
	}
	// Replay a full delete page. Any remaining eligible versions among the
	// 64 candidates will still be visible before the cursor advances.
	if deleted == limit {
		return deleted, true, nil
	}
	if scanned == 64 {
		return deleted, true, serviceExec(ctx, tx, `INSERT INTO phebs.service_drain VALUES($1,$2,$3)
 ON CONFLICT(repo) DO UPDATE SET service_key=excluded.service_key,revision=excluded.revision`, repo, key, version)
	}
	if err := serviceExec(ctx, tx, "DELETE FROM phebs.service_drain WHERE repo=$1", repo); err != nil {
		return 0, false, err
	}
	tag, err := tx.Exec(ctx, `DELETE FROM phebs.service_summary WHERE repo=$1 AND backend='v3' AND revision IN
 (SELECT revision FROM phebs.service_summary WHERE repo=$1 AND backend='v3' AND revision<$2 AND revision<>$3
 ORDER BY revision LIMIT $4)`, repo, rev, pin, limit-deleted)
	return deleted + int(tag.RowsAffected()), false, serviceErr(ctx, err)
}
