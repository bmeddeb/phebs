package store

import (
	"context"
	"fmt"
	"time"
)

// DrainServiceStateV3PreimageBacklog performs one ordinary repository-local
// cleanup turn. The caller holds exclusive lifecycle mutation custody before
// controller serialization, excluding every selector and state writer through
// commit. Selected readers retain their final summary and selector fences.
// Each turn deletes at most MaxServiceCatalogV3OrphanDelete stale preimage
// records using the lifecycle owner's ownership and selected-snapshot checks.
func (s *Surreal) DrainServiceStateV3PreimageBacklog(ctx context.Context, repository string) (int, error) {
	if err := validateCandidateRepository(repository); err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	tx, err := storeBegin(ctx, s.accounting, s.db)
	if err != nil {
		return 0, fmt.Errorf("preimage backlog: begin: %w", err)
	}
	defer func() {
		cancelCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = storeCancel(cancelCtx, s.accounting, tx)
	}()
	prior, err := s.serviceStateV3PreimageInventory(ctx, tx, repository, false)
	if err != nil || prior == nil {
		return 0, err
	}
	owners, err := storeQuery[[]serviceCatalogV3LifecycleRec](ctx, s.accounting, tx,
		"SELECT * FROM $rid LIMIT 1", map[string]any{
			"rid": serviceCatalogV3LifecycleID(prior.CatalogGeneration),
		}, storeRead())
	if err != nil {
		return 0, fmt.Errorf("preimage backlog: owner: %w", err)
	}
	rows := firstDomainRows(owners)
	if len(rows) != 1 || rows[0].Repository != repository || rows[0].RootDigest != prior.CatalogGeneration {
		return 0, ErrInvalidServiceCatalogV3Lifecycle
	}
	deleted, err := s.drainServiceStateV3PreimagesTx(ctx, tx, rows[0], MaxServiceCatalogV3OrphanDelete, false)
	if err != nil || deleted == 0 {
		return 0, err
	}
	if err := storeCommit(ctx, s.accounting, tx); err != nil {
		return 0, fmt.Errorf("preimage backlog: commit: %w", err)
	}
	return deleted, nil
}
