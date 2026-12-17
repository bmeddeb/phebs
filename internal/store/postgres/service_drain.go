package postgres

import (
	"context"
	"errors"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

// The newest version at each of the two readable revisions must survive.
// A private reconciliation prefix is above rev and cannot release a row.
// Resume at the last key (inclusive) in case it has several obsolete rows.
func pruneServiceVersions(ctx context.Context, tx pgx.Tx, repo, backend string, rev, pinned uint64, start string, limit int) (int, string, error) {
	var n int
	var last string
	err := tx.QueryRow(ctx, `WITH old AS (
 SELECT x.ctid FROM phebs.service_state x
 WHERE x.repo=$1 AND x.backend=$2 AND x.revision<$3 AND x.service_key>=$5
 AND EXISTS (SELECT FROM phebs.service_state y WHERE y.repo=x.repo AND y.backend=x.backend
 AND y.service_key=x.service_key AND y.revision>x.revision
 AND y.revision<=CASE WHEN x.revision<=$4 THEN $4 ELSE $3 END)
 ORDER BY x.service_key LIMIT $6
 ), removed AS (
 DELETE FROM phebs.service_state s USING old WHERE s.ctid=old.ctid RETURNING s.service_key
 ) SELECT count(*),coalesce(max(service_key),'') FROM removed`, repo, backend, rev, pinned, start, limit).Scan(&n, &last)
	if err != nil {
		return 0, "", serviceErr(ctx, err)
	}
	if n < limit {
		tag, err := tx.Exec(ctx, `DELETE FROM phebs.service_summary WHERE ctid IN (
 SELECT ctid FROM phebs.service_summary WHERE repo=$1 AND backend=$2 AND revision<$3 AND revision<>$4 LIMIT $5)`, repo, backend, rev, pinned, limit-n)
		if err != nil {
			return 0, "", serviceErr(ctx, err)
		}
		n += int(tag.RowsAffected())
	}
	return n, last, nil
}

// A selector switch releases its old pin atomically. The repository lock
// excludes writers, so only the latest committed version is needed here.
func releaseServicePin(ctx context.Context, tx pgx.Tx, old store.ServiceRuntimeSelector) error {
	if old.Backend == "" {
		return nil
	}
	summary, err := serviceSummary(ctx, tx, old.Repository, old.Backend, 0, "")
	if err != nil {
		return err
	}
	rev := summary.ControlRevision
	if rev == old.StateControlRevision {
		return nil
	}
	limit := store.MaxServiceStateV3ChunkRows
	if old.Backend == segmented {
		limit = store.MaxServiceCatalogV3OrphanDelete
	}
	start := ""
	for {
		n, last, err := pruneServiceVersions(ctx, tx, old.Repository, old.Backend, rev, rev, start, limit)
		if err != nil || n < limit {
			return err
		}
		start = last
	}
}

// Each automatic turn releases the repository lock and rechecks the current
// and selected versions before deleting another bounded batch.
func (s *Store) cleanupServiceVersions(ctx context.Context, repo string) error {
	var start string
	for {
		r, err := s.drainServiceVersions(ctx, repo, nil, &start)
		if err != nil || r.Done {
			return err
		}
	}
}

func (s *Store) drainServiceVersions(ctx context.Context, repo string, expected *store.ServiceRuntimeSelector, cursor *string) (store.ServiceStateV3PreimageDrain, error) {
	var result store.ServiceStateV3PreimageDrain
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := lockPublicationRepo(ctx, tx, repo); err != nil {
			return err
		}
		sel, err := getSelector(ctx, tx, repo)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if expected != nil && (*expected != sel || sel.Backend != segmented) {
			return store.ErrConflict
		}
		summary, err := serviceSummary(ctx, tx, repo, segmented, 0, "")
		if errors.Is(err, store.ErrNotFound) {
			result.Done = true
			return nil
		}
		if err != nil {
			return err
		}
		rev := summary.ControlRevision
		pinned := rev
		if sel.Backend == segmented {
			pinned = sel.StateControlRevision
		}
		if expected != nil && pinned != rev {
			return store.ErrConflict
		}
		const limit = store.MaxServiceCatalogV3OrphanDelete
		start := ""
		if cursor != nil {
			start = *cursor
		}
		n, last, err := pruneServiceVersions(ctx, tx, repo, segmented, rev, pinned, start, limit)
		if err != nil {
			return err
		}
		if cursor != nil {
			*cursor = last
		}
		result.Deleted = n
		result.Done = result.Deleted < limit
		return nil
	})
	if err != nil {
		return store.ServiceStateV3PreimageDrain{}, err
	}
	return result, nil
}

func (s *Store) DrainServiceStateV3PreimageBacklog(ctx context.Context, repo string) (int, error) {
	r, err := s.drainServiceVersions(ctx, repo, nil, nil)
	return r.Deleted, err
}
func (s *Store) DrainServiceStateV3PreimageHandoff(ctx context.Context, sel store.ServiceRuntimeSelector) (store.ServiceStateV3PreimageDrain, error) {
	return s.drainServiceVersions(ctx, sel.Repository, &sel, nil)
}
