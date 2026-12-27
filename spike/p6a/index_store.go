package p6a

import (
	"context"
	"errors"
	"os"
	"slices"
	"time"

	"github.com/bmeddeb/phebs/internal/analysisunit"
	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/servicecatalog"
	"github.com/bmeddeb/phebs/internal/servicecatalogingest"
	"github.com/bmeddeb/phebs/internal/store"
)

// indexSnapshot adapts the single-repository subset used by Index and Search.
// Only the builder mutates it. Nothing here can publish a job, use database
// credentials, or make this generation visible to clients of the coordinator.
type indexSnapshot struct {
	store.Store
	repo         store.Repo
	searchDigest string
	catalog      servicecatalog.Publication
	summary      servicecatalog.RepositoryState
	services     map[string]store.ServiceStateEntry
}

func (s *indexSnapshot) GetRepo(_ context.Context, name string) (*store.Repo, error) {
	if s.repo.Name != name {
		return nil, store.ErrNotFound
	}
	r := s.repo
	r.IndexedRevisions = slices.Clone(r.IndexedRevisions)
	return &r, nil
}

func (s *indexSnapshot) ListRepos(ctx context.Context) ([]store.Repo, error) {
	r, err := s.GetRepo(ctx, s.repo.Name)
	if err != nil {
		return nil, err
	}
	return []store.Repo{*r}, nil
}

func (s *indexSnapshot) SetRepoIndexedState(_ context.Context, name, head string, revs []store.IndexedRevision, unit *analysisunit.State, at time.Time) error {
	if name != s.repo.Name || unit != nil || s.repo.IndexedAt != nil {
		return store.ErrConflict
	}
	s.repo.IndexedCommitHash, s.repo.IndexedRevisions, s.repo.IndexedAt = head, slices.Clone(revs), &at
	return nil
}

func (*indexSnapshot) ClearRepoIndexState(context.Context, string) error {
	// A failed build discards the entire attempt directory.
	return store.ErrConflict
}

func (*indexSnapshot) EnqueuePending(context.Context, store.JobKind, string, bool) (*store.Job, error) {
	// Only the coordinator can request a new grant for repair.
	return nil, store.ErrConflict
}

// FixtureCatalog defines one service and its explicit unowned complement.
func FixtureCatalog(key, primary string, unowned ...string) ([]byte, error) {
	c := servicecatalog.Catalog{
		Schema:    servicecatalog.Schema,
		Authority: servicecatalog.Authority{Kind: servicecatalog.AuthorityOperator, ID: "p6a", Version: "v1"},
		Services: []servicecatalog.Service{{
			Key: key, DisplayName: key, Disposition: servicecatalog.DispositionAccepted, Origin: servicecatalog.OriginBase,
		}},
		Memberships: []servicecatalog.Membership{{
			ServiceKey: key, Path: primary, Role: servicecatalog.RolePrimary, Origin: servicecatalog.OriginBase,
		}},
		Unowned: []servicecatalog.UnownedPlacement{},
	}
	for _, path := range unowned {
		c.Unowned = append(c.Unowned, servicecatalog.UnownedPlacement{Path: path, Origin: servicecatalog.OriginBase})
	}
	return servicecatalog.Canonical(c)
}

func (s *indexSnapshot) ingest(ctx context.Context, dir, path string, content []byte) error {
	if len(content) == 0 {
		return nil
	}
	catalog, err := servicecatalog.Decode(content)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, content, 0600); err != nil {
		return err
	}
	r := servicecatalogingest.Reconciler{
		Store: s, DataDir: dir,
		Selections: map[string]config.ServiceCatalog{s.repo.Name: {
			Kind: servicecatalog.AuthorityOperator, ID: catalog.Authority.ID, Version: catalog.Authority.Version, Path: path,
		}},
	}
	outcome, err := r.ReconcileRepository(ctx, s.repo.Name)
	if err != nil {
		return err
	}
	if outcome != servicecatalogingest.OutcomePublished {
		return errors.New("catalog was not published")
	}
	return nil
}

func (s *indexSnapshot) PublishServiceCatalog(_ context.Context, c servicecatalog.Publication) error {
	if c.Repository != s.repo.Name || c.SourceCommit != s.repo.IndexedCommitHash || s.catalog.GenerationDigest != "" {
		return store.ErrConflict
	}
	c.ControlRevision, c.PublishedAt = 1, time.Now().UTC()
	if err := servicecatalog.ValidatePublication(c, true); err != nil {
		return err
	}
	s.catalog = c
	return nil
}

func (s *indexSnapshot) GetServiceCatalog(_ context.Context, repo string) (*servicecatalog.Publication, error) {
	if s.repo.Name != repo || s.catalog.GenerationDigest == "" {
		return nil, store.ErrNotFound
	}
	c := s.catalog
	return &c, nil
}

func (*indexSnapshot) GetServiceCatalogGeneration(context.Context, string, string) (*servicecatalog.Publication, error) {
	// A snapshot has exactly one current generation and cannot serve stale scopes.
	return nil, store.ErrNotFound
}

func (s *indexSnapshot) ReconcileServiceStates(_ context.Context, c servicecatalog.Publication) error {
	v, err := servicecatalog.VerifyPublication(c, true)
	if err != nil {
		return err
	}
	projections, err := v.ProjectServices()
	if err != nil {
		return err
	}
	rows, summary, err := store.ReconcileServiceRows(c, projections, nil, nil, c.PublishedAt)
	if err != nil {
		return err
	}
	s.services = make(map[string]store.ServiceStateEntry, len(rows))
	for _, row := range rows {
		if row.Disposition != servicecatalog.DispositionAccepted {
			continue
		}
		row.ActiveDesiredGeneration = row.DesiredGeneration
		row.ActiveSourceGeneration = row.DesiredSourceGeneration
		row.ActiveCatalogGeneration = row.DesiredCatalogGeneration
		row.ActiveSearchGeneration, row.Status = s.searchDigest, servicecatalog.StatusCurrent
		if err := servicecatalog.SetServiceStateDigest(&row); err != nil {
			return err
		}
		entry, err := store.ServiceEntry(row, v)
		if err != nil {
			return err
		}
		s.services[row.ServiceKey] = entry
		summary.UnavailableCount--
		summary.CurrentCount++
	}
	if err := servicecatalog.SetRepositoryStateDigest(&summary); err != nil {
		return err
	}
	s.summary = summary
	return servicecatalog.ValidateRepositoryState(summary, true)
}

func (s *indexSnapshot) GetServiceStateRead(_ context.Context, repo, key string) (*store.ServiceStateRead, error) {
	entry, ok := s.services[key]
	if !ok || repo != s.repo.Name {
		return nil, store.ErrNotFound
	}
	return &store.ServiceStateRead{Publication: s.catalog, Summary: s.summary, Entry: entry}, nil
}

func (s *indexSnapshot) ConfirmServiceStateSnapshot(_ context.Context, repo string, expected servicecatalog.RepositoryState) error {
	if repo != s.repo.Name || expected.SummaryDigest != s.summary.SummaryDigest || expected.ControlRevision != s.summary.ControlRevision {
		return store.ErrConflict
	}
	return nil
}
