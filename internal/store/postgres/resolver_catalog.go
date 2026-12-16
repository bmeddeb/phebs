package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/bmeddeb/phebs/internal/analysisunit"
	"github.com/bmeddeb/phebs/internal/readaccounting"
	"github.com/bmeddeb/phebs/internal/reponame"
	"github.com/bmeddeb/phebs/internal/resolvercatalogid"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

func (s *Store) GetResolverCatalogPublication(ctx context.Context, repo string) (*store.ResolverCatalogPublication, error) {
	return catalogs.get(ctx, s, repo)
}

func (s *Store) ListResolverCatalogPublications(ctx context.Context) ([]store.ResolverCatalogPublication, error) {
	return catalogs.list(ctx, s, "")
}

func (s *Store) ClearAllResolverCatalogPublications(ctx context.Context) error {
	return catalogs.clearAll(ctx, s)
}

// Only evidence publication supplies declaration authority. Never copy
// declarations out of a proposed catalog to authorize that same catalog.
const declarationSet = `ARRAY(SELECT payload FROM phebs.resolver_declaration
 WHERE repo=$1 AND domain=ANY($2::text[]) ORDER BY domain)`

func domains(p store.ResolverCatalogPublication) []string {
	out := make([]string, len(p.Declarations))
	for i, d := range p.Declarations {
		out[i] = d.Domain
	}
	return out
}

func declarationsMatch(p store.ResolverCatalogPublication, rows [][]byte) bool {
	if len(rows) != len(p.Declarations) {
		return false
	}
	for i, d := range p.Declarations {
		raw, err := json.Marshal(d)
		if err != nil || !bytes.Equal(raw, rows[i]) {
			return false
		}
	}
	return true
}

func sameGeneration(a, b store.ResolverCatalogPublication) bool {
	return a.Repository == b.Repository && a.HeadCommit == b.HeadCommit && a.UnitDigest == b.UnitDigest &&
		a.CandidateManifestDigest == b.CandidateManifestDigest && a.SourceLanePolicy == b.SourceLanePolicy &&
		a.DeclarationSetDigest == b.DeclarationSetDigest && slices.Equal(a.Declarations, b.Declarations) &&
		a.ResolverPackSetDigest == b.ResolverPackSetDigest && slices.Equal(a.ResolverPacks, b.ResolverPacks) &&
		a.CatalogPolicyDigest == b.CatalogPolicyDigest && a.GenerationDigest == b.GenerationDigest
}

func sameCatalog(a, b store.ResolverCatalogPublication) bool {
	return sameGeneration(a, b) && a.ManifestDigest == b.ManifestDigest && a.AuthorityDigest == b.AuthorityDigest &&
		a.ManifestPath == b.ManifestPath && a.WriterSchema == b.WriterSchema
}

func (s *Store) PublishResolverCatalog(ctx context.Context, p store.ResolverCatalogPublication) error {
	p.WriterSchema = resolvercatalogid.WriterSchema
	if err := p.Validate(false); err != nil {
		return err
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := checkPublicationRepo(ctx, tx, p.Repository, p.HeadCommit, p.UnitDigest); err != nil {
			return err
		}
		candidate, err := candidates.lookup(ctx, tx, p.Repository)
		if err != nil {
			return err
		}
		if candidate == nil || candidate.HeadCommit != p.HeadCommit || candidate.UnitDigest != p.UnitDigest || candidate.ManifestDigest != p.CandidateManifestDigest {
			return store.ErrConflict
		}
		if len(p.Declarations) > 0 {
			var rows [][]byte
			if err := tx.QueryRow(ctx, "SELECT "+declarationSet, p.Repository, domains(p)).Scan(&rows); err != nil {
				return failure(ctx, errPublication)
			}
			if !declarationsMatch(p, rows) {
				return store.ErrConflict
			}
		}
		old, err := catalogs.lookup(ctx, tx, p.Repository)
		if err != nil {
			return err
		}
		var revision uint64
		if old != nil {
			revision = old.ControlRevision
		}
		same := old != nil && sameGeneration(*old, p)
		if same {
			if !sameCatalog(*old, p) || (p.ControlRevision != 0 && p.ControlRevision != revision) {
				return store.ErrConflict
			}
		} else {
			if revision == ^uint64(0) || (p.ControlRevision != 0 && p.ControlRevision != revision+1) {
				return store.ErrConflict
			}
			if old != nil {
				if _, err := catalogs.remove(ctx, tx, p.Repository); err != nil {
					return err
				}
			}
			p.ControlRevision = revision + 1
			p.PublishedAt = time.Now().UTC()
			if err := catalogs.insert(ctx, tx, p); err != nil {
				return err
			}
		}
		_, err = enqueueTx(ctx, tx, store.JobCallerLeaf, p.Repository, !same, true)
		return err
	})
}

// A single statement observes the repo, both pointers and the bounded
// declaration set from one snapshot, without taking a writer lock.
func (s *Store) ResolverCatalogPublicationCurrent(ctx context.Context, p store.ResolverCatalogPublication) (bool, error) {
	if err := p.Validate(true); err != nil {
		return false, err
	}
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return false, err
	}
	type snapshot struct {
		Unit, Candidate, Catalog []byte
		Declarations             [][]byte
	}
	rows, err := readRows(ctx, s, errPublication, `SELECT r.analysis_unit,c.payload,a.payload,`+declarationSet+`
 FROM phebs.repo r JOIN phebs.candidate_manifest c ON c.repo=r.name
 JOIN phebs.resolver_catalog a ON a.repo=r.name
 WHERE r.name=$1 AND NOT r.deleting AND r.head=$3`, pgx.RowToStructByPos[snapshot], p.Repository, domains(p), p.HeadCommit)
	if err != nil || len(rows) == 0 {
		return false, err
	}
	r := rows[0]
	var unit analysisunit.State
	if r.Unit != nil && (json.Unmarshal(r.Unit, &unit) != nil || unit.Validate(p.Repository) != nil) {
		return false, errRepository
	}
	candidate, err := candidates.decode(p.Repository, r.Candidate)
	if err != nil {
		return false, err
	}
	catalog, err := catalogs.decode(p.Repository, r.Catalog)
	if err != nil {
		return false, err
	}
	return unit.Digest == p.UnitDigest && candidate.HeadCommit == p.HeadCommit && candidate.UnitDigest == p.UnitDigest &&
		candidate.ManifestDigest == p.CandidateManifestDigest && sameCatalog(*catalog, p) && catalog.ControlRevision == p.ControlRevision && declarationsMatch(p, r.Declarations), nil
}

func (s *Store) ClearResolverCatalogPublication(ctx context.Context, repo string) error {
	if err := reponame.Validate(repo); err != nil {
		return err
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := lockPublicationRepo(ctx, tx, repo); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			return err
		}
		_, err := catalogs.remove(ctx, tx, repo)
		return err
	})
}

// RepairResolverCatalogPublication retires only the exact observation from
// the filesystem scan. A newer publication wins even after a clear/recreate.
func (s *Store) RepairResolverCatalogPublication(ctx context.Context, p store.ResolverCatalogPublication) (bool, error) {
	if err := p.Validate(true); err != nil {
		return false, err
	}
	var removed bool
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := lockPublicationRepo(ctx, tx, p.Repository); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			return err
		}
		current, err := catalogs.lookup(ctx, tx, p.Repository)
		if err != nil || current == nil {
			return err
		}
		if !sameCatalog(*current, p) || current.ControlRevision != p.ControlRevision || !current.PublishedAt.Equal(p.PublishedAt) {
			return nil
		}
		if _, err := enqueueTx(ctx, tx, store.JobResolverCatalog, p.Repository, true, true); err != nil {
			return err
		}
		removed, err = catalogs.remove(ctx, tx, p.Repository)
		return err
	})
	return removed && err == nil, err
}
