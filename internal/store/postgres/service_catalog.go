package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/bmeddeb/phebs/internal/readaccounting"
	"github.com/bmeddeb/phebs/internal/reponame"
	sc "github.com/bmeddeb/phebs/internal/servicecatalog"
	v3 "github.com/bmeddeb/phebs/internal/servicecatalogv3"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

var _ store.ServiceCatalogV3CandidateStore = (*Store)(nil)
var _ store.ServiceCatalogPublicationStore = (*Store)(nil)
var errService = errors.New("postgresql service catalog operation failed")

const segmented = store.ServiceRuntimeV3
const legacy = store.ServiceRuntimeV2

func serviceErr(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return store.ErrNotFound
	}
	return failure(ctx, errService)
}
func serviceExec(ctx context.Context, tx pgx.Tx, query string, args ...any) error {
	_, err := tx.Exec(ctx, query, args...)
	return serviceErr(ctx, err)
}
func serviceRead[T any](ctx context.Context, s *Store, read func(context.Context, querier) (T, error)) (T, error) {
	var zero T
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	if err := s.Ready(ctx); err != nil {
		return zero, err
	}
	v, err := read(ctx, s.pool)
	if err != nil {
		return zero, err
	}
	if err := s.Ready(ctx); err != nil {
		return zero, err
	}
	return v, nil
}
func serviceObject(ctx context.Context, q querier, digest string) ([]byte, error) {
	var raw []byte
	err := q.QueryRow(ctx, "SELECT payload FROM phebs.service_object WHERE digest=$1 AND NOT EXISTS(SELECT FROM phebs.catalog_history WHERE digest=$1 AND collecting)", digest).Scan(&raw)
	return raw, serviceErr(ctx, err)
}

func putServiceObject(ctx context.Context, tx pgx.Tx, digest string, raw []byte) error {
	tag, err := tx.Exec(ctx, "INSERT INTO phebs.service_object(digest,payload) VALUES($1,$2) ON CONFLICT DO NOTHING", digest, raw)
	if err != nil {
		return serviceErr(ctx, err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	// An immutable root can be halfway through collection. Only the
	// publisher may compare its bytes here. Readers and pins still go
	// through serviceObject until every member and edge commits.
	var existing []byte
	if err := tx.QueryRow(ctx, "SELECT payload FROM phebs.service_object WHERE digest=$1", digest).Scan(&existing); err != nil {
		return serviceErr(ctx, err)
	}
	if !bytes.Equal(existing, raw) {
		return store.ErrConflict
	}
	return nil
}

// An authority version names one immutable logical catalog across commits.
func bindAuthority(ctx context.Context, tx pgx.Tx, repo, backend string, a sc.Authority, o *sc.OperatorOverride, logical string) error {
	digest, err := authorityID(repo, backend, a, o)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, "INSERT INTO phebs.service_authority VALUES($1,$2) ON CONFLICT DO NOTHING", digest, logical)
	if err != nil {
		return serviceErr(ctx, err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	var prior string
	if err := tx.QueryRow(ctx, "SELECT logical_digest FROM phebs.service_authority WHERE identity=$1", digest).Scan(&prior); err != nil {
		return serviceErr(ctx, err)
	}
	if prior != logical {
		return store.ErrConflict
	}
	return nil
}

func setServiceCandidate(ctx context.Context, tx pgx.Tx, repo, backend, digest string) error {
	return serviceExec(ctx, tx, `INSERT INTO phebs.service_candidate AS p VALUES($1,$2,$3,1,statement_timestamp())
 ON CONFLICT(repo,backend) DO UPDATE SET root=excluded.root,revision=p.revision+1,published=excluded.published
 WHERE p.root<>excluded.root`, repo, backend, digest)
}

func (s *Store) PublishServiceCatalogV3Candidate(ctx context.Context, g v3.Generation) error {
	return s.publishServiceCatalogV3(ctx, g, nil)
}

// PublishServiceCatalogV3Holding restores the selected V2 catalog after a crash,
// even when indexing has advanced beyond its commit.
func (s *Store) PublishServiceCatalogV3Holding(ctx context.Context, sel store.ServiceRuntimeSelector, g v3.Generation) error {
	if sel.Validate() != nil || sel.Backend != legacy || sel.Repository != g.Root.Binding.Repository || g.Root.MappedV2Digest == "" {
		return store.ErrInvalidServiceRuntimeSelector
	}
	return s.publishServiceCatalogV3(ctx, g, &sel)
}

func checkHolding(ctx context.Context, tx pgx.Tx, sel store.ServiceRuntimeSelector, root v3.Root) error {
	current, err := getSelector(ctx, tx, sel.Repository)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if current != sel {
		return store.ErrConflict
	}
	if err := validateServiceTarget(ctx, tx, sel.Repository, legacy, serviceTarget(sel), true); err != nil {
		return err
	}
	p, err := legacyCatalog(ctx, tx, sel.Repository, sel.CatalogGenerationDigest)
	if err != nil {
		return err
	}
	catalog, err := sc.Decode(p.Canonical)
	if err != nil {
		return store.ErrConflict
	}
	expected, err := v3.FromV2(*p, catalog)
	if err != nil || expected.Root.Digest != root.Digest {
		return store.ErrConflict
	}
	return nil
}

func (s *Store) publishServiceCatalogV3(ctx context.Context, g v3.Generation, holding *store.ServiceRuntimeSelector) error {
	if err := v3.ValidateGeneration(g); err != nil {
		return err
	}
	r := g.Root
	b := r.Binding
	if b.Source.Kind != sc.SourceCommitted && b.Source.Kind != sc.SourceOperator {
		return store.ErrInvalidServiceCatalogV3Candidate
	}
	raw, err := v3.EncodeRoot(r)
	if err != nil {
		return err
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		repo, err := lockPublicationRepo(ctx, tx, b.Repository)
		if errors.Is(err, store.ErrNotFound) {
			return store.ErrConflict
		}
		if err != nil {
			return err
		}
		if repo.Deleting || holding == nil && repo.IndexedCommitHash != b.Source.Commit {
			return store.ErrConflict
		}
		if holding != nil {
			if err := checkHolding(ctx, tx, *holding, r); err != nil {
				return err
			}
		}
		old, err := servicePointer(ctx, tx, b.Repository)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if old.RootDigest != "" && old.RootDigest != r.Digest {
			if err := retireServiceActivation(ctx, tx, b.Repository); err != nil {
				return err
			}
		}
		if err := bindAuthority(ctx, tx, b.Repository, segmented, b.Authority, b.Override, r.LogicalDigest); err != nil {
			return err
		}
		for _, m := range g.Members {
			if err := putServiceObject(ctx, tx, callerDigest(m.Content), m.Content); err != nil {
				return err
			}
		}
		if err := putServiceObject(ctx, tx, r.Digest, raw); err != nil {
			return err
		}
		if err := recordV3(ctx, tx, r); err != nil {
			return err
		}
		return setServiceCandidate(ctx, tx, b.Repository, segmented, r.Digest)
	})
}

func servicePointer(ctx context.Context, q querier, repo string) (store.ServiceCatalogV3Pointer, error) {
	p := store.ServiceCatalogV3Pointer{Repository: repo}
	err := q.QueryRow(ctx, "SELECT root,revision,published FROM phebs.service_candidate WHERE repo=$1 AND backend='v3'", repo).Scan(&p.RootDigest, &p.ControlRevision, &p.PublishedAt)
	p.PublishedAt = p.PublishedAt.UTC()
	return p, serviceErr(ctx, err)
}
func (s *Store) GetServiceCatalogV3CandidatePointer(ctx context.Context, repo string) (store.ServiceCatalogV3Pointer, error) {
	if err := reponame.Validate(repo); err != nil {
		return store.ServiceCatalogV3Pointer{}, err
	}
	return serviceRead(ctx, s, func(ctx context.Context, q querier) (store.ServiceCatalogV3Pointer, error) {
		return servicePointer(ctx, q, repo)
	})
}
func serviceRoot(ctx context.Context, q querier, repo, digest string) (v3.Root, error) {
	raw, err := serviceObject(ctx, q, digest)
	if err != nil {
		return v3.Root{}, err
	}
	root, err := v3.DecodeRoot(raw)
	if err != nil || root.Digest != digest || root.Binding.Repository != repo {
		return v3.Root{}, store.ErrInvalidServiceCatalogV3Candidate
	}
	return root, nil
}
func (s *Store) ReadServiceCatalogV3Root(ctx context.Context, repo, digest string) (v3.Root, error) {
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return v3.Root{}, err
	}
	return serviceRead(ctx, s, func(ctx context.Context, q querier) (v3.Root, error) { return serviceRoot(ctx, q, repo, digest) })
}
func (s *Store) ReadServiceCatalogV3Member(ctx context.Context, d v3.MemberDescriptor) ([]byte, error) {
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return nil, err
	}
	return serviceRead(ctx, s, func(ctx context.Context, q querier) ([]byte, error) {
		raw, err := serviceObject(ctx, q, d.Digest)
		if err != nil {
			return nil, err
		}
		if len(raw) != d.ContentBytes || callerDigest(raw) != d.Digest {
			return nil, store.ErrInvalidServiceCatalogV3Candidate
		}
		return raw, nil
	})
}
func (s *Store) GetServiceCatalogV3CandidateRoot(ctx context.Context, repo string) (*store.ServiceCatalogV3CandidateRoot, error) {
	p, err := s.GetServiceCatalogV3CandidatePointer(ctx, repo)
	if err != nil {
		return nil, err
	}
	r, err := s.ReadServiceCatalogV3Root(ctx, repo, p.RootDigest)
	if err != nil {
		return nil, err
	}
	return &store.ServiceCatalogV3CandidateRoot{Root: r, ControlRevision: p.ControlRevision, PublishedAt: p.PublishedAt}, nil
}
func (s *Store) GetServiceCatalogV3Candidate(ctx context.Context, repo string) (*store.ServiceCatalogV3Candidate, error) {
	p, err := s.GetServiceCatalogV3CandidateRoot(ctx, repo)
	if err != nil {
		return nil, err
	}
	g := v3.Generation{Root: p.Root}
	for _, ds := range [][]v3.MemberDescriptor{p.Root.ServiceMembers, p.Root.PlacementMembers} {
		for _, d := range ds {
			raw, err := s.ReadServiceCatalogV3Member(ctx, d)
			if err != nil {
				return nil, err
			}
			g.Members = append(g.Members, v3.EncodedMember{Kind: d.Kind, Ordinal: d.Ordinal, Content: raw})
		}
	}
	if err := v3.ValidateGeneration(g); err != nil {
		return nil, err
	}
	return &store.ServiceCatalogV3Candidate{Generation: g, ControlRevision: p.ControlRevision, PublishedAt: p.PublishedAt}, nil
}

func (s *Store) PublishServiceCatalog(ctx context.Context, p sc.Publication) error {
	p.ControlRevision, p.PublishedAt = 0, time.Time{}
	if err := sc.ValidatePublication(p, false); err != nil {
		return err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return errService
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		repo, err := lockPublicationRepo(ctx, tx, p.Repository)
		if err != nil || repo.Deleting || repo.IndexedCommitHash != p.SourceCommit {
			return store.ErrConflict
		}
		if p.LegacyAnalysisUnitDigest != "" && (repo.IndexedAnalysisUnit == nil || repo.IndexedAnalysisUnit.Digest != p.LegacyAnalysisUnitDigest) {
			return store.ErrConflict
		}
		if err := bindAuthority(ctx, tx, p.Repository, legacy, p.Authority, p.Override, p.CatalogDigest); err != nil {
			return err
		}
		if err := putServiceObject(ctx, tx, p.GenerationDigest, raw); err != nil {
			return err
		}
		if err := recordCatalog(ctx, tx, p.Repository, legacy, p.GenerationDigest, 0, ""); err != nil {
			return err
		}
		return setServiceCandidate(ctx, tx, p.Repository, legacy, p.GenerationDigest)
	})
}
func legacyCatalog(ctx context.Context, q querier, repo, digest string) (*sc.Publication, error) {
	var p sc.Publication
	var revision uint64
	var at time.Time
	if digest == "" {
		err := q.QueryRow(ctx, "SELECT root,revision,published FROM phebs.service_candidate WHERE repo=$1 AND backend='v2'", repo).Scan(&digest, &revision, &at)
		if err != nil {
			return nil, serviceErr(ctx, err)
		}
	}
	raw, err := serviceObject(ctx, q, digest)
	if err != nil {
		return nil, err
	}
	if !decodeCaller(raw, &p) || p.Repository != repo || p.GenerationDigest != digest {
		return nil, store.ErrConflict
	}
	p.ControlRevision, p.PublishedAt = revision, at.UTC()
	if err := sc.ValidatePublication(p, revision != 0); err != nil {
		return nil, err
	}
	return &p, nil
}
func (s *Store) GetServiceCatalog(ctx context.Context, repo string) (*sc.Publication, error) {
	return serviceRead(ctx, s, func(ctx context.Context, q querier) (*sc.Publication, error) { return legacyCatalog(ctx, q, repo, "") })
}
func (s *Store) GetServiceCatalogGeneration(ctx context.Context, repo, digest string) (*sc.Publication, error) {
	if digest == "" {
		return nil, store.ErrConflict
	}
	return serviceRead(ctx, s, func(ctx context.Context, q querier) (*sc.Publication, error) {
		return legacyCatalog(ctx, q, repo, digest)
	})
}

func authorityID(repo, backend string, a sc.Authority, o *sc.OperatorOverride) (string, error) {
	key, err := json.Marshal([]any{repo, backend, a.Kind, a.ID, a.Version, o})
	if err != nil {
		return "", errService
	}
	return fmt.Sprintf("%x", sha256.Sum256(key)), nil
}
