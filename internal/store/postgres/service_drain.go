package postgres

import (
	"context"
	"errors"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

// Only a newer, committed version of the same key can release a row.
// Preserve both the selected version and any private reconciliation prefix.
func (s *Store) drainServiceVersions(ctx context.Context, repo string, expected *store.ServiceRuntimeSelector) (store.ServiceStateV3PreimageDrain, error) {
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
		tag, err := tx.Exec(ctx, `DELETE FROM phebs.service_state WHERE ctid IN (
 SELECT x.ctid FROM phebs.service_state x WHERE repo=$1 AND backend='v3' AND revision<$2
 AND EXISTS (SELECT FROM phebs.service_state y WHERE y.repo=x.repo AND y.backend=x.backend
 AND y.service_key=x.service_key AND y.revision>x.revision
 AND y.revision<=CASE WHEN x.revision<=$3 THEN $3 ELSE $2 END)
 LIMIT $4)`, repo, rev, pinned, limit)
		if err != nil {
			return serviceErr(ctx, err)
		}
		result.Deleted = int(tag.RowsAffected())
		if result.Deleted < limit {
			tag, err = tx.Exec(ctx, `DELETE FROM phebs.service_summary WHERE ctid IN (
 SELECT ctid FROM phebs.service_summary WHERE repo=$1 AND backend='v3' AND revision<$2 AND revision<>$3 LIMIT $4)`, repo, rev, pinned, limit-result.Deleted)
			if err != nil {
				return serviceErr(ctx, err)
			}
			result.Deleted += int(tag.RowsAffected())
		}
		result.Done = result.Deleted < limit
		return nil
	})
	if err != nil {
		return store.ServiceStateV3PreimageDrain{}, err
	}
	return result, nil
}

func (s *Store) DrainServiceStateV3PreimageBacklog(ctx context.Context, repo string) (int, error) {
	r, err := s.drainServiceVersions(ctx, repo, nil)
	return r.Deleted, err
}
func (s *Store) DrainServiceStateV3PreimageHandoff(ctx context.Context, sel store.ServiceRuntimeSelector) (store.ServiceStateV3PreimageDrain, error) {
	return s.drainServiceVersions(ctx, sel.Repository, &sel)
}
