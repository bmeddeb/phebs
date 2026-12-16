package postgres

import (
	"context"
	"encoding/json"

	sc "github.com/bmeddeb/phebs/internal/servicecatalog"
	v3 "github.com/bmeddeb/phebs/internal/servicecatalogv3"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

var _ store.ServiceStateV3ReadSource = (*Store)(nil)

const latestServiceRevision = `(SELECT max(revision) FROM phebs.service_summary WHERE repo=$1 AND backend=$2)`

// A version can only be read as the latest committed summary or the
// revision pinned by the runtime selector. Older deltas may be draining.
const serviceVersion = `SELECT revision,digest,payload FROM phebs.service_summary
 WHERE repo=$1 AND backend=$2 AND (revision=` + latestServiceRevision + ` OR
 revision=(SELECT revision FROM phebs.service_selector WHERE repo=$1 AND backend=$2))
 AND ($3::bigint=0 OR (revision=$3 AND digest=$4)) ORDER BY revision DESC LIMIT 1`

func serviceSummary(ctx context.Context, q querier, repo, backend string, rev uint64, digest string) (sc.RepositoryState, error) {
	var summary sc.RepositoryState
	var raw []byte
	var stored uint64
	var hash string
	err := q.QueryRow(ctx, serviceVersion, repo, backend, rev, digest).Scan(&stored, &hash, &raw)
	if err != nil {
		return summary, serviceErr(ctx, err)
	}
	validate := v3.ValidateRepositoryState
	if backend == legacy {
		validate = sc.ValidateRepositoryState
	}
	if !decodeCaller(raw, &summary) || summary.Repository != repo || summary.ControlRevision != stored || summary.SummaryDigest != hash || validate(summary, true) != nil {
		return sc.RepositoryState{}, store.ErrInvalidServiceStateV3
	}
	return summary, nil
}

func putSummary(ctx context.Context, tx pgx.Tx, backend string, summary sc.RepositoryState) error {
	raw, err := json.Marshal(summary)
	if err != nil {
		return errService
	}
	return serviceExec(ctx, tx, "INSERT INTO phebs.service_summary VALUES($1,$2,$3,$4,$5)", summary.Repository, backend, summary.ControlRevision, summary.SummaryDigest, raw)
}

func (s *Store) GetServiceStateV3SummaryPoint(ctx context.Context, repo string) (sc.RepositoryState, error) {
	return serviceRead(ctx, s, func(ctx context.Context, q querier) (sc.RepositoryState, error) {
		return serviceSummary(ctx, q, repo, segmented, 0, "")
	})
}
func (s *Store) GetServiceStateV3SummarySnapshot(ctx context.Context, repo string, revision uint64, digest string) (sc.RepositoryState, error) {
	if revision == 0 || digest == "" {
		return sc.RepositoryState{}, store.ErrInvalidServiceStateV3
	}
	return serviceRead(ctx, s, func(ctx context.Context, q querier) (sc.RepositoryState, error) {
		return serviceSummary(ctx, q, repo, segmented, revision, digest)
	})
}
func (s *Store) GetServiceStateV3Summary(ctx context.Context, repo string) (*sc.RepositoryState, error) {
	summary, err := s.GetServiceStateV3SummaryPoint(ctx, repo)
	if err != nil {
		return nil, err
	}
	p, err := s.GetServiceCatalogV3CandidatePointer(ctx, repo)
	if err != nil {
		return nil, err
	}
	if summary.CatalogControlRevision != p.ControlRevision || summary.CatalogGeneration != p.RootDigest {
		return nil, store.ErrConflict
	}
	return &summary, nil
}

func scanService(repo, backend string) pgx.RowToFunc[sc.ServiceState] {
	return func(row pgx.CollectableRow) (sc.ServiceState, error) {
		var key string
		var raw []byte
		var state sc.ServiceState
		if err := row.Scan(&key, &raw); err != nil {
			return state, err
		}
		validate := v3.ValidateServiceState
		if backend == legacy {
			validate = sc.ValidateServiceState
		}
		if !decodeCaller(raw, &state) || state.Repository != repo || state.ServiceKey != key || validate(state, true) != nil {
			return sc.ServiceState{}, store.ErrInvalidServiceStateV3
		}
		return state, nil
	}
}

const serviceRows = `SELECT DISTINCT ON (service_key) service_key,payload FROM phebs.service_state
 WHERE repo=$1 AND backend=$2 AND revision<=(SELECT revision FROM (` + serviceVersion + `) AS snapshot) `
const serviceOrder = " ORDER BY service_key,revision DESC"

func (s *Store) servicePoint(ctx context.Context, repo, key, backend string, rev uint64, digest string) (sc.ServiceState, error) {
	if key == "" {
		return sc.ServiceState{}, store.ErrInvalidServiceStateV3
	}
	rows, err := readRows(ctx, s, errService, serviceRows+"AND service_key=$5"+serviceOrder+" LIMIT 1", scanService(repo, backend), repo, backend, rev, digest, key)
	if err != nil {
		return sc.ServiceState{}, err
	}
	if len(rows) == 0 {
		return sc.ServiceState{}, store.ErrNotFound
	}
	return rows[0], nil
}
func (s *Store) GetServiceStateV3Point(ctx context.Context, repo, key string) (sc.ServiceState, error) {
	return s.servicePoint(ctx, repo, key, segmented, 0, "")
}
func (s *Store) GetServiceStateV3PointSnapshot(ctx context.Context, repo, key string, rev uint64, digest string) (sc.ServiceState, error) {
	if rev == 0 || digest == "" {
		return sc.ServiceState{}, store.ErrInvalidServiceStateV3
	}
	return s.servicePoint(ctx, repo, key, segmented, rev, digest)
}
func (s *Store) servicePage(ctx context.Context, repo, after string, limit int, rev uint64, digest string) ([]sc.ServiceState, error) {
	if limit < 1 || limit > store.ServiceStateScanLimit+1 {
		return nil, store.ErrInvalidServiceStateV3
	}
	return readRows(ctx, s, errService, serviceRows+"AND service_key>$5"+serviceOrder+" LIMIT $6", scanService(repo, segmented), repo, segmented, rev, digest, after, limit)
}
func (s *Store) ListServiceStateV3Rows(ctx context.Context, repo, after string, limit int) ([]sc.ServiceState, error) {
	return s.servicePage(ctx, repo, after, limit, 0, "")
}
func (s *Store) ListServiceStateV3RowsSnapshot(ctx context.Context, repo, after string, limit int, rev uint64, digest string) ([]sc.ServiceState, error) {
	if rev == 0 || digest == "" {
		return nil, store.ErrInvalidServiceStateV3
	}
	return s.servicePage(ctx, repo, after, limit, rev, digest)
}
func (s *Store) ListAcceptedServiceStateV3Rows(ctx context.Context, repo string, limit int) ([]sc.ServiceState, error) {
	if limit < 1 || limit > v3.MaxTotalServices+1 {
		return nil, store.ErrInvalidServiceStateV3
	}
	return readRows(ctx, s, errService, "SELECT service_key,payload FROM ("+serviceRows+serviceOrder+`) AS v
 WHERE convert_from(payload,'UTF8')::json->>'Disposition'=$5 ORDER BY service_key LIMIT $6`, scanService(repo, segmented), repo, segmented, 0, "", sc.DispositionAccepted, limit)
}
func (s *Store) ConfirmServiceStateV3Snapshot(ctx context.Context, p store.ServiceCatalogV3Pointer, summary sc.RepositoryState) error {
	got, err := s.GetServiceStateV3Summary(ctx, p.Repository)
	if err != nil {
		return err
	}
	if got.ControlRevision != summary.ControlRevision || got.SummaryDigest != summary.SummaryDigest || got.CatalogGeneration != p.RootDigest || got.CatalogControlRevision != p.ControlRevision {
		return store.ErrConflict
	}
	return nil
}
