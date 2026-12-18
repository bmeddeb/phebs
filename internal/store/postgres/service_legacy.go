package postgres

import (
	"context"
	"errors"
	"slices"
	"time"

	sc "github.com/bmeddeb/phebs/internal/servicecatalog"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

var _ store.ServiceStateStore = (*Store)(nil)

func matchesLegacy(p *sc.Publication, v sc.RepositoryState) bool {
	return p.GenerationDigest == v.CatalogGeneration && p.ControlRevision == v.CatalogControlRevision && p.Repository == v.Repository
}
func (s *Store) legacySnapshot(ctx context.Context, repo string) (*sc.Publication, sc.VerifiedPublication, sc.RepositoryState, error) {
	p, err := s.GetServiceCatalog(ctx, repo)
	if err != nil {
		return nil, sc.VerifiedPublication{}, sc.RepositoryState{}, err
	}
	v, err := serviceRead(ctx, s, func(ctx context.Context, q querier) (sc.RepositoryState, error) {
		return serviceSummary(ctx, q, repo, legacy, 0, "")
	})
	if err != nil {
		return nil, sc.VerifiedPublication{}, v, err
	}
	if !matchesLegacy(p, v) {
		return nil, sc.VerifiedPublication{}, v, store.ErrConflict
	}
	verified, err := sc.VerifyPublication(*p, true)
	return p, verified, v, err
}
func (s *Store) GetServiceStateSummary(ctx context.Context, repo string) (*sc.RepositoryState, error) {
	_, _, v, err := s.legacySnapshot(ctx, repo)
	if err != nil {
		return nil, err
	}
	return &v, nil
}
func (s *Store) ConfirmServiceStateSnapshot(ctx context.Context, repo string, v sc.RepositoryState) error {
	current, err := s.GetServiceStateSummary(ctx, repo)
	if err != nil {
		return err
	}
	if current.ControlRevision != v.ControlRevision || current.SummaryDigest != v.SummaryDigest || v.Repository != repo {
		return store.ErrConflict
	}
	return nil
}
func (s *Store) GetServiceStateRead(ctx context.Context, repo, key string) (*store.ServiceStateRead, error) {
	p, verified, v, err := s.legacySnapshot(ctx, repo)
	if err != nil {
		return nil, err
	}
	row, err := s.servicePoint(ctx, repo, key, legacy, v.ControlRevision, v.SummaryDigest)
	if err != nil {
		return nil, err
	}
	entry, err := store.ServiceEntry(row, verified)
	if err != nil {
		return nil, err
	}
	if err := s.ConfirmServiceStateSnapshot(ctx, repo, v); err != nil {
		return nil, err
	}
	return &store.ServiceStateRead{Publication: *p, Summary: v, Entry: entry}, nil
}
func (s *Store) GetServiceState(ctx context.Context, repo, key string) (*sc.ServiceState, error) {
	r, err := s.GetServiceStateRead(ctx, repo, key)
	if err != nil {
		return nil, err
	}
	return &r.Entry.State, nil
}

func (s *Store) ListServiceStates(ctx context.Context, repo string, f store.ServiceStateFilter, after store.ServiceStatePosition, limit int) (*store.ServiceStatePage, error) {
	if f.Validate() != nil || limit < 1 || limit > store.MaxServiceStateReadPage || (after.ServiceKey == "") != (after.Incarnation == 0) {
		return nil, sc.ErrInvalidServiceState
	}
	p, verified, v, err := s.legacySnapshot(ctx, repo)
	if err != nil {
		return nil, err
	}
	if after.ServiceKey != "" {
		a, err := s.servicePoint(ctx, repo, after.ServiceKey, legacy, v.ControlRevision, v.SummaryDigest)
		if err != nil || a.Incarnation != after.Incarnation {
			return nil, store.ErrConflict
		}
	}
	rows, err := readRows(ctx, s, errService, serviceRows+"AND service_key>$5"+serviceOrder+" LIMIT $6", scanService(repo, legacy), repo, legacy, v.ControlRevision, v.SummaryDigest, after.ServiceKey, store.ServiceStateScanLimit+1)
	if err != nil {
		return nil, err
	}
	out := &store.ServiceStatePage{Publication: *p, Summary: v, Entries: []store.ServiceStateEntry{}}
	for i, row := range rows {
		entry, err := store.ServiceEntry(row, verified)
		if err != nil {
			return nil, err
		}
		if (f.Status == "" || row.Status == f.Status) && (f.Disposition == "" || row.Disposition == f.Disposition) && (f.IncludeRemoved || !row.Removed) {
			out.Entries = append(out.Entries, entry)
		}
		if i+1 == store.ServiceStateScanLimit || len(out.Entries) == limit {
			if i+1 < len(rows) {
				out.Continuation = &store.ServiceStatePosition{ServiceKey: row.ServiceKey, Incarnation: row.Incarnation}
			}
			break
		}
	}
	if err := s.ConfirmServiceStateSnapshot(ctx, repo, v); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) GetAcceptedServiceStateSnapshot(ctx context.Context, repo string, limit int) (*store.AcceptedServiceStateSnapshot, error) {
	if limit < 1 || limit > sc.MaxServices {
		return nil, store.ErrResultLimit
	}
	p, verified, v, err := s.legacySnapshot(ctx, repo)
	if err != nil {
		return nil, err
	}
	rows, err := readRows(ctx, s, errService, "SELECT service_key,payload FROM ("+serviceRows+serviceOrder+`) v
 WHERE convert_from(payload,'UTF8')::json->>'Disposition'=$5 ORDER BY service_key LIMIT $6`, scanService(repo, legacy), repo, legacy, v.ControlRevision, v.SummaryDigest, sc.DispositionAccepted, limit+1)
	if err != nil {
		return nil, err
	}
	if len(rows) > limit {
		return nil, store.ErrResultLimit
	}
	for _, row := range rows {
		if _, err := store.ServiceEntry(row, verified); err != nil {
			return nil, err
		}
	}
	if err := s.ConfirmServiceStateSnapshot(ctx, repo, v); err != nil {
		return nil, err
	}
	return &store.AcceptedServiceStateSnapshot{Publication: *p, Summary: v, States: rows}, nil
}

func commitLegacy(ctx context.Context, tx pgx.Tx, v sc.RepositoryState, updates []sc.ServiceState) error {
	if err := sc.ValidateRepositoryState(v, true); err != nil {
		return err
	}
	sel, err := getSelector(ctx, tx, v.Repository)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	var pin uint64
	if sel.Backend == legacy {
		pin = sel.StateControlRevision
	}
	for batch := range slices.Chunk(updates, store.MaxServiceStateV3ChunkRows) {
		if err := insertServiceRows(ctx, tx, v.Repository, legacy, v.ControlRevision, batch); err != nil {
			return err
		}
		// Each changed key has at most one unpinned predecessor. A
		// selector handoff releases old pins even for untouched keys.
		keys := make([]string, len(batch))
		for i, row := range batch {
			keys[i] = row.ServiceKey
		}
		if err := serviceExec(ctx, tx, `DELETE FROM phebs.service_state WHERE repo=$1 AND backend='v2'
 AND service_key=ANY($2) AND revision>$3 AND revision<$4`, v.Repository, keys, pin, v.ControlRevision); err != nil {
			return err
		}
	}
	if err := serviceExec(ctx, tx, "DELETE FROM phebs.service_summary WHERE repo=$1 AND backend='v2' AND revision<>$2", v.Repository, pin); err != nil {
		return err
	}
	return putSummary(ctx, tx, legacy, v)
}

func (s *Store) ReconcileServiceStates(ctx context.Context, p sc.Publication) error {
	if err := sc.ValidatePublication(p, true); err != nil {
		return err
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		repo := p.Repository
		r, err := lockPublicationRepo(ctx, tx, repo)
		if err != nil || r.Deleting {
			return store.ErrConflict
		}
		current, err := legacyCatalog(ctx, tx, repo, "")
		if err != nil || current.GenerationDigest != p.GenerationDigest || current.ControlRevision != p.ControlRevision {
			return store.ErrConflict
		}
		v, err := serviceSummary(ctx, tx, repo, legacy, 0, "")
		var prior *sc.RepositoryState
		if err == nil {
			if matchesLegacy(current, v) {
				return nil
			}
			prior = &v
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		projections, err := sc.ProjectServices(*current)
		if err != nil {
			return err
		}
		keys := make([]string, len(projections))
		for i, projection := range projections {
			keys[i] = projection.Service.Key
		}
		// Include only live keys plus tombstones that might be reincarnated.
		rows, err := txServiceRows(ctx, tx, repo, legacy, "SELECT service_key,payload FROM ("+priorStates+serviceOrder+`) v
 WHERE service_key=ANY($4) OR NOT (convert_from(payload,'UTF8')::json->>'Removed')::boolean LIMIT $5`, v.ControlRevision, keys, 2*sc.MaxServices+1)
		if err != nil {
			return err
		}
		if len(rows) > 2*sc.MaxServices {
			return store.ErrResultLimit
		}
		existing := make(map[string]sc.ServiceState, len(rows))
		for _, row := range rows {
			existing[row.ServiceKey] = row
		}
		updates, summary, err := store.ReconcileServiceRows(*current, projections, existing, prior, time.Now().UTC().Truncate(time.Second))
		if err != nil {
			return err
		}
		return commitLegacy(ctx, tx, summary, updates)
	})
}

func validLegacySearch(p sc.Publication, catalog, source, search string) bool {
	got, err := sc.SourceGenerationDigest(p)
	return err == nil && got == source && catalog == p.GenerationDigest && store.ValidCallerGenerationDigest(search)
}
func (s *Store) ServiceGenerationActivationNeeded(ctx context.Context, repo, catalog, source, search string) (bool, error) {
	p, _, v, err := s.legacySnapshot(ctx, repo)
	if err != nil {
		return false, err
	}
	if !validLegacySearch(*p, catalog, source, search) {
		return false, store.ErrConflict
	}
	rows, err := readRows(ctx, s, errService, "SELECT service_key,payload FROM ("+serviceRows+serviceOrder+`) v
 WHERE convert_from(payload,'UTF8')::json->>'Disposition'=$5 AND
 (convert_from(payload,'UTF8')::json->>'Status'<>$6 OR convert_from(payload,'UTF8')::json->>'ActiveSearchGeneration'<>$7) LIMIT 1`,
		scanService(repo, legacy), repo, legacy, v.ControlRevision, v.SummaryDigest, sc.DispositionAccepted, sc.StatusCurrent, search)
	if err != nil {
		return false, err
	}
	return len(rows) > 0, s.ConfirmServiceStateSnapshot(ctx, repo, v)
}
func (s *Store) ActivateService(ctx context.Context, a sc.ServiceActivation) error {
	_, err := s.activateLegacy(ctx, a.Repository, "", "", "", &a)
	return err
}
func (s *Store) ActivateServiceGeneration(ctx context.Context, repo, catalog, source, search string) (int, error) {
	return s.activateLegacy(ctx, repo, catalog, source, search, nil)
}
func (s *Store) activateLegacy(ctx context.Context, repo, catalog, source, search string, a *sc.ServiceActivation) (int, error) {
	n := 0
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		r, err := lockPublicationRepo(ctx, tx, repo)
		if err != nil || r.Deleting {
			return store.ErrConflict
		}
		p, err := legacyCatalog(ctx, tx, repo, "")
		if err != nil {
			return err
		}
		v, err := serviceSummary(ctx, tx, repo, legacy, 0, "")
		if err != nil || !matchesLegacy(p, v) {
			return store.ErrConflict
		}
		if a == nil && !validLegacySearch(*p, catalog, source, search) {
			return store.ErrConflict
		}
		verified, err := sc.VerifyPublication(*p, true)
		if err != nil {
			return err
		}
		var rows []sc.ServiceState
		if a != nil {
			rows, err = txServiceRows(ctx, tx, repo, legacy, priorStates+"AND service_key=$4"+serviceOrder, v.ControlRevision, a.ServiceKey)
			if err != nil {
				return err
			}
			if len(rows) != 1 || rows[0].Incarnation != a.Incarnation || rows[0].DesiredGeneration != a.DesiredGeneration {
				return store.ErrConflict
			}
		} else {
			rows, err = txServiceRows(ctx, tx, repo, legacy, "SELECT service_key,payload FROM ("+priorStates+serviceOrder+`) v WHERE convert_from(payload,'UTF8')::json->>'Disposition'=$4 LIMIT $5`, v.ControlRevision, sc.DispositionAccepted, sc.MaxServices+1)
			if err != nil {
				return err
			}
			if len(rows) > sc.MaxServices {
				return store.ErrResultLimit
			}
			projections, err := verified.ProjectServices()
			if err != nil {
				return err
			}
			accepted := 0
			for _, projection := range projections {
				if !projection.Removed && projection.Service.Disposition == sc.DispositionAccepted {
					accepted++
				}
			}
			if len(rows) != accepted {
				return store.ErrConflict
			}
		}
		now := time.Now().UTC().Truncate(time.Second)
		var updates []sc.ServiceState
		for _, row := range rows {
			if _, err := store.ServiceEntry(row, verified); err != nil {
				return err
			}
			if row.Removed || row.Disposition != sc.DispositionAccepted {
				return store.ErrConflict
			}
			if row.Status == sc.StatusCurrent && (a != nil || row.ActiveSearchGeneration == search) {
				continue
			}
			if a != nil && (row.ControlRevision != a.StateControlRevision || v.ControlRevision != a.RepositoryControlRevision) {
				return store.ErrConflict
			}
			switch row.Status {
			case sc.StatusStale:
				v.StaleCount--
				v.CurrentCount++
			case sc.StatusUnavailable:
				v.UnavailableCount--
				v.CurrentCount++
			case sc.StatusCurrent:
			default:
				return store.ErrConflict
			}
			row.ActiveDesiredGeneration, row.ActiveSourceGeneration, row.ActiveCatalogGeneration = row.DesiredGeneration, row.DesiredSourceGeneration, row.DesiredCatalogGeneration
			row.ActiveSearchGeneration, row.Status, row.ChangedAt = search, sc.StatusCurrent, now
			row.ControlRevision++
			if err := sc.SetServiceStateDigest(&row); err != nil {
				return err
			}
			if err := sc.ValidateServiceState(row, true); err != nil {
				return err
			}
			updates = append(updates, row)
		}
		if len(updates) == 0 {
			return nil
		}
		v.ControlRevision++
		v.UpdatedAt = now
		if err := sc.SetRepositoryStateDigest(&v); err != nil {
			return err
		}
		n = len(updates)
		return commitLegacy(ctx, tx, v, updates)
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}
