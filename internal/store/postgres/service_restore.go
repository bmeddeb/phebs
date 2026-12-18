package postgres

import (
	"context"
	"errors"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

// RestoreSelectedServiceStateV3ForRestore runs offline before workers start.
// A selected summary pins the last valid version of each key. Later versions
// and unselected prefixes are rebuildable from the candidate catalog.
func (s *Store) RestoreSelectedServiceStateV3ForRestore(ctx context.Context) error {
	if err := s.validateSelectedServices(ctx); err != nil {
		return err
	}
	repos, err := readRows(ctx, s, errService, `SELECT repo FROM phebs.service_candidate WHERE backend='v3'
 UNION SELECT repo FROM phebs.service_summary WHERE backend='v3'
 UNION SELECT repo FROM phebs.service_plan ORDER BY repo LIMIT $1`, pgx.RowTo[string], store.MaxServiceRuntimeSelectors+1)
	if err != nil {
		return err
	}
	if len(repos) > store.MaxServiceRuntimeSelectors {
		return store.ErrResultLimit
	}
	for _, repo := range repos {
		if err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := lockPublicationRepo(ctx, tx, repo); err != nil {
				return err
			}
			sel, err := getSelector(ctx, tx, repo)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			var cutoff uint64
			if sel.Backend == segmented {
				cutoff = sel.StateControlRevision
			}
			if err := serviceExec(ctx, tx, "SELECT 1 FROM phebs.generation_repo WHERE repository=$1 FOR UPDATE", repo); err != nil {
				return err
			}
			if err := serviceExec(ctx, tx, retireGeneration+"repository=$1 AND stage IN ($2,$3)", repo, store.ServiceStateV3ReconcileStage, store.ServiceStateV3ActivateStage); err != nil {
				return err
			}
			if err := discardServiceRevisions(ctx, tx, "phebs.service_state", repo, cutoff); err != nil {
				return err
			}
			if err := discardServiceRevisions(ctx, tx, "phebs.service_summary", repo, cutoff); err != nil {
				return err
			}
			return serviceExec(ctx, tx, "DELETE FROM phebs.service_plan WHERE repo=$1", repo)
		}); err != nil {
			return err
		}
	}
	return nil
}

func discardServiceRevisions(ctx context.Context, tx pgx.Tx, table, repo string, cutoff uint64) error {
	for {
		tag, err := tx.Exec(ctx, "DELETE FROM "+table+" WHERE ctid IN (SELECT ctid FROM "+table+" WHERE repo=$1 AND backend='v3' AND revision>$2 LIMIT $3)", repo, cutoff, store.MaxServiceStateV3ChunkRows)
		if err != nil {
			return serviceErr(ctx, err)
		}
		if tag.RowsAffected() < store.MaxServiceStateV3ChunkRows {
			return nil
		}
	}
}
