package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

var _ store.ServiceCatalogV3RelationshipReferenceStore = (*Store)(nil)

func serviceReference(ctx context.Context, q querier, want store.ServiceCatalogV3RelationshipReference) error {
	var raw []byte
	if err := q.QueryRow(ctx, `SELECT payload FROM phebs.service_reference WHERE generation=$1 AND repo=$2 AND root=$3`, want.RelationshipGenerationDigest, want.Repository, want.CatalogRootDigest).Scan(&raw); err != nil {
		return serviceErr(ctx, err)
	}
	var got store.ServiceCatalogV3RelationshipReference
	if !decodeCaller(raw, &got) || got != want {
		return store.ErrConflict
	}
	return nil
}

func pinService(ctx context.Context, tx pgx.Tx, r store.ServiceCatalogV3RelationshipReference, current bool) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if _, err := serviceRoot(ctx, tx, r.Repository, r.CatalogRootDigest); err != nil {
		return err
	}
	if current {
		p, err := servicePointer(ctx, tx, r.Repository)
		if err != nil || p.RootDigest != r.CatalogRootDigest || p.ControlRevision != r.CatalogControlRevision {
			return store.ErrConflict
		}
		v, err := serviceSummary(ctx, tx, r.Repository, segmented, 0, "")
		if err != nil || v.CatalogGeneration != p.RootDigest || v.CatalogControlRevision != p.ControlRevision || v.ControlRevision != r.StateControlRevision || v.SummaryDigest != r.StateSummaryDigest {
			return store.ErrConflict
		}
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return errService
	}
	if err := serviceExec(ctx, tx, `INSERT INTO phebs.service_reference VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, r.RelationshipGenerationDigest, r.Repository, r.CatalogRootDigest, raw); err != nil {
		return err
	}
	return serviceReference(ctx, tx, r)
}

func (s *Store) writeReference(ctx context.Context, r store.ServiceCatalogV3RelationshipReference, current bool) error {
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		repo, err := lockPublicationRepo(ctx, tx, r.Repository)
		if err != nil || repo.Deleting {
			return store.ErrConflict
		}
		return pinService(ctx, tx, r, current)
	})
}

func (s *Store) PinServiceCatalogV3RelationshipReference(ctx context.Context, r store.ServiceCatalogV3RelationshipReference) error {
	return s.writeReference(ctx, r, true)
}
func (s *Store) RecoverServiceCatalogV3RelationshipReference(ctx context.Context, r store.ServiceCatalogV3RelationshipReference) error {
	return s.writeReference(ctx, r, false)
}
func (s *Store) UnpinServiceCatalogV3RelationshipReference(ctx context.Context, r store.ServiceCatalogV3RelationshipReference) error {
	if err := r.Validate(); err != nil {
		return err
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := lockPublicationRepo(ctx, tx, r.Repository); err != nil {
			return err
		}
		if err := serviceReference(ctx, tx, r); errors.Is(err, store.ErrNotFound) {
			return nil
		} else if err != nil {
			return err
		}
		sel, err := getSelector(ctx, tx, r.Repository)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if sel.RelationshipGenerationDigest == r.RelationshipGenerationDigest {
			return store.ErrConflict
		}
		return serviceExec(ctx, tx, "DELETE FROM phebs.service_reference WHERE generation=$1", r.RelationshipGenerationDigest)
	})
}

// Recovery runs under exclusive filesystem publication custody. Add all
// verified pins before dropping any obsolete ones, preserving selected roots.
func (s *Store) ReconcileServiceCatalogV3RelationshipReferences(ctx context.Context, refs []store.ServiceCatalogV3RelationshipReference) error {
	if len(refs) > store.MaxServiceCatalogV3RelationshipReferences {
		return store.ErrResultLimit
	}
	keep := make([]string, 0, len(refs))
	for _, r := range refs {
		if err := s.RecoverServiceCatalogV3RelationshipReference(ctx, r); err != nil {
			return err
		}
		keep = append(keep, r.RelationshipGenerationDigest)
	}
	for {
		var n int64
		err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `DELETE FROM phebs.service_reference WHERE generation IN (
 SELECT generation FROM phebs.service_reference r WHERE NOT (generation=ANY($1))
 AND NOT EXISTS(SELECT FROM phebs.service_selector s WHERE s.repo=r.repo
 AND convert_from(s.payload,'UTF8')::json->>'RelationshipGenerationDigest'=r.generation)
 ORDER BY generation LIMIT $2)`, keep, store.MaxServiceCatalogV3OrphanDelete)
			n = tag.RowsAffected()
			return serviceErr(ctx, err)
		})
		if err != nil || n < store.MaxServiceCatalogV3OrphanDelete {
			return err
		}
	}
}

func (s *Store) PinRelationshipPublicationV3(ctx context.Context, repo, gen, rel, root string, rev, state uint64, summary string) error {
	return s.PinServiceCatalogV3RelationshipReference(ctx, store.ServiceCatalogV3RelationshipReference{
		Repository: repo, RelationshipGenerationDigest: gen, RelationshipRootDigest: rel, CatalogRootDigest: root, CatalogControlRevision: rev, StateControlRevision: state, StateSummaryDigest: summary})
}

func (s *Store) RecoverRelationshipPublicationV3(ctx context.Context, repo, gen, rel, root string, rev, state uint64, summary string) error {
	return s.RecoverServiceCatalogV3RelationshipReference(ctx, store.ServiceCatalogV3RelationshipReference{
		Repository: repo, RelationshipGenerationDigest: gen, RelationshipRootDigest: rel, CatalogRootDigest: root, CatalogControlRevision: rev, StateControlRevision: state, StateSummaryDigest: summary})
}

func (s *Store) UnpinRelationshipPublicationV3(ctx context.Context, repo, gen, rel, root string, rev, state uint64, summary string) error {
	return s.UnpinServiceCatalogV3RelationshipReference(ctx, store.ServiceCatalogV3RelationshipReference{
		Repository: repo, RelationshipGenerationDigest: gen, RelationshipRootDigest: rel, CatalogRootDigest: root, CatalogControlRevision: rev, StateControlRevision: state, StateSummaryDigest: summary})
}
