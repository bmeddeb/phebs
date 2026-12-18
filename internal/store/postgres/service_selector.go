package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/bmeddeb/phebs/internal/readaccounting"
	sc "github.com/bmeddeb/phebs/internal/servicecatalog"
	v3 "github.com/bmeddeb/phebs/internal/servicecatalogv3"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

var _ store.ServiceRuntimeSelectorReader = (*Store)(nil)
var _ store.ServiceRuntimeSelectorWriter = (*Store)(nil)
var _ store.ServiceRuntimeSelectorRetirer = (*Store)(nil)

func scanSelector(row pgx.Row) (store.ServiceRuntimeSelector, error) {
	var repo, backend string
	var revision uint64
	var raw []byte
	var sel store.ServiceRuntimeSelector
	if err := row.Scan(&repo, &backend, &revision, &raw); err != nil {
		return sel, err
	}
	if !decodeCaller(raw, &sel) || sel.Repository != repo || sel.Backend != backend || sel.StateControlRevision != revision || sel.Validate() != nil {
		return store.ServiceRuntimeSelector{}, store.ErrInvalidServiceRuntimeSelector
	}
	return sel, nil
}

const selectorQuery = "SELECT repo,backend,revision,payload FROM phebs.service_selector"

func getSelector(ctx context.Context, q querier, repo string) (store.ServiceRuntimeSelector, error) {
	s, err := scanSelector(q.QueryRow(ctx, selectorQuery+" WHERE repo=$1", repo))
	if errors.Is(err, store.ErrInvalidServiceRuntimeSelector) {
		return s, err
	}
	return s, serviceErr(ctx, err)
}
func (s *Store) GetServiceRuntimeSelector(ctx context.Context, repo string) (store.ServiceRuntimeSelector, error) {
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return store.ServiceRuntimeSelector{}, err
	}
	return serviceRead(ctx, s, func(ctx context.Context, q querier) (store.ServiceRuntimeSelector, error) {
		return getSelector(ctx, q, repo)
	})
}
func (s *Store) ConfirmServiceRuntimeSelector(ctx context.Context, sel store.ServiceRuntimeSelector) error {
	current, err := s.GetServiceRuntimeSelector(ctx, sel.Repository)
	if err != nil {
		return err
	}
	if current != sel {
		return store.ErrConflict
	}
	return nil
}
func (s *Store) ListServiceRuntimeSelectors(ctx context.Context) ([]store.ServiceRuntimeSelector, error) {
	rows, err := readRows(ctx, s, errService, selectorQuery+" ORDER BY repo LIMIT $1", func(row pgx.CollectableRow) (store.ServiceRuntimeSelector, error) { return scanSelector(row) }, store.MaxServiceRuntimeSelectors+1)
	if len(rows) > store.MaxServiceRuntimeSelectors {
		return nil, store.ErrResultLimit
	}
	return rows, err
}
func (s *Store) RetireServiceRuntimeSelectorForRepositoryDeletion(ctx context.Context, repo string) error {
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		r, err := lockPublicationRepo(ctx, tx, repo)
		if err != nil || !r.Deleting {
			return store.ErrConflict
		}
		return serviceExec(ctx, tx, "DELETE FROM phebs.service_selector WHERE repo=$1", repo)
	})
}
func serviceTarget(sel store.ServiceRuntimeSelector) store.ServiceRuntimeTarget {
	return store.ServiceRuntimeTarget{CatalogRootDigest: sel.CatalogRootDigest, CatalogGenerationDigest: sel.CatalogGenerationDigest, CatalogControlRevision: sel.CatalogControlRevision,
		StateControlRevision: sel.StateControlRevision, StateSummaryDigest: sel.StateSummaryDigest, SearchGenerationDigest: sel.SearchGenerationDigest,
		RelationshipGenerationDigest: sel.RelationshipGenerationDigest, RelationshipRootDigest: sel.RelationshipRootDigest}
}

// A new selector must point at the latest candidate and summary. A restart
// may instead find a selected snapshot behind an unfinished successor.
func validateServiceTarget(ctx context.Context, q querier, repo, backend string, t store.ServiceRuntimeTarget, current bool) error {
	rev, digest := t.StateControlRevision, t.StateSummaryDigest
	if current {
		rev, digest = 0, ""
	}
	summary, err := serviceSummary(ctx, q, repo, backend, rev, digest)
	if err != nil || summary.ControlRevision != t.StateControlRevision || summary.SummaryDigest != t.StateSummaryDigest || summary.CatalogControlRevision != t.CatalogControlRevision {
		return store.ErrConflict
	}
	if backend == segmented {
		if current {
			p, err := servicePointer(ctx, q, repo)
			if err != nil || p.RootDigest != t.CatalogRootDigest || p.ControlRevision != t.CatalogControlRevision {
				return store.ErrConflict
			}
		}
		root, err := serviceRoot(ctx, q, repo, t.CatalogRootDigest)
		if err != nil {
			return err
		}
		source, err := v3.SourceGenerationDigest(root)
		if err != nil || summary.CatalogGeneration != root.Digest || summary.CatalogServiceCount != root.Services || summary.ActiveCatalogGeneration != root.Digest || summary.ActiveSourceGeneration != source || summary.ActiveSearchGeneration != t.SearchGenerationDigest || summary.StaleCount != 0 {
			return store.ErrConflict
		}
		ref := store.ServiceCatalogV3RelationshipReference{Repository: repo, RelationshipGenerationDigest: t.RelationshipGenerationDigest, RelationshipRootDigest: t.RelationshipRootDigest, CatalogRootDigest: t.CatalogRootDigest, CatalogControlRevision: t.CatalogControlRevision, StateControlRevision: t.StateControlRevision, StateSummaryDigest: t.StateSummaryDigest}
		if err := serviceReference(ctx, q, ref); err != nil {
			return store.ErrConflict
		}
	} else {
		p, err := legacyCatalog(ctx, q, repo, "")
		if err != nil || p.GenerationDigest != t.CatalogGenerationDigest || summary.CatalogGeneration != p.GenerationDigest || p.ControlRevision != t.CatalogControlRevision {
			return store.ErrConflict
		}
	}
	var live, removed, bad int
	err = q.QueryRow(ctx, `SELECT count(*) FILTER(WHERE NOT removed),count(*) FILTER(WHERE removed),
 count(*) FILTER(WHERE NOT removed AND data->>'Disposition'=$4 AND
 (data->>'Status'<>$5 OR ($2='v2' AND data->>'ActiveSearchGeneration'<>$6)))
 FROM (SELECT data,(data->>'Removed')::boolean AS removed FROM
 (SELECT convert_from(payload,'UTF8')::json AS data FROM (`+priorStates+serviceOrder+`) v) x) y`, repo, backend, summary.ControlRevision, sc.DispositionAccepted, sc.StatusCurrent, t.SearchGenerationDigest).Scan(&live, &removed, &bad)
	if err != nil {
		return serviceErr(ctx, err)
	}
	if live != summary.LiveServiceCount || removed != summary.TombstoneCount || bad != 0 {
		return store.ErrConflict
	}
	return nil
}
func (s *Store) ValidateServiceRuntimeDatabaseTarget(ctx context.Context, repo, backend string, t store.ServiceRuntimeTarget) error {
	if err := t.Validate(backend); err != nil {
		return err
	}
	_, err := serviceRead(ctx, s, func(ctx context.Context, q querier) (bool, error) {
		return true, validateServiceTarget(ctx, q, repo, backend, t, false)
	})
	return err
}

func (s *Store) SelectServiceRuntimeV3(ctx context.Context, r store.ServiceRuntimeSelectionRequest) (store.ServiceRuntimeSelector, error) {
	return s.selectRuntime(ctx, r, segmented)
}
func (s *Store) SelectServiceRuntimeV2(ctx context.Context, r store.ServiceRuntimeSelectionRequest) (store.ServiceRuntimeSelector, error) {
	return s.selectRuntime(ctx, r, legacy)
}
func (s *Store) selectRuntime(ctx context.Context, r store.ServiceRuntimeSelectionRequest, backend string) (store.ServiceRuntimeSelector, error) {
	t := r.Target
	next := store.ServiceRuntimeSelector{Schema: store.ServiceRuntimeSelectorSchema, Repository: r.Repository, Backend: backend,
		CatalogGenerationDigest: t.CatalogGenerationDigest, CatalogRootDigest: t.CatalogRootDigest, CatalogControlRevision: t.CatalogControlRevision,
		StateControlRevision: t.StateControlRevision, StateSummaryDigest: t.StateSummaryDigest, SearchGenerationDigest: t.SearchGenerationDigest,
		RelationshipGenerationDigest: t.RelationshipGenerationDigest, RelationshipRootDigest: t.RelationshipRootDigest,
		ControlRevision: r.ExpectedControlRevision + 1, ChangedAt: time.Now().UTC().Truncate(time.Second)}
	if err := next.Seal(); err != nil {
		return store.ServiceRuntimeSelector{}, err
	}
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		repo, err := lockPublicationRepo(ctx, tx, r.Repository)
		if err != nil || repo.Deleting {
			return store.ErrConflict
		}
		old, err := getSelector(ctx, tx, r.Repository)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if old.ControlRevision != r.ExpectedControlRevision || old.Digest != r.ExpectedDigest {
			return store.ErrConflict
		}
		if err := validateServiceTarget(ctx, tx, r.Repository, backend, t, true); err != nil {
			return err
		}
		raw, err := json.Marshal(next)
		if err != nil {
			return errService
		}
		if err := serviceExec(ctx, tx, `INSERT INTO phebs.service_selector VALUES($1,$2,$3,$4)
 ON CONFLICT(repo) DO UPDATE SET backend=excluded.backend,revision=excluded.revision,payload=excluded.payload`, r.Repository, backend, next.StateControlRevision, raw); err != nil {
			return err
		}
		return releaseServicePin(ctx, tx, old)
	})
	if err != nil {
		return store.ServiceRuntimeSelector{}, err
	}
	return next, nil
}

func (s *Store) validateSelectedServices(ctx context.Context) error {
	rows, err := s.ListServiceRuntimeSelectors(ctx)
	if err != nil {
		return err
	}
	for _, sel := range rows {
		if err := s.ValidateServiceRuntimeDatabaseTarget(ctx, sel.Repository, sel.Backend, serviceTarget(sel)); err != nil {
			return err
		}
	}
	return nil
}
