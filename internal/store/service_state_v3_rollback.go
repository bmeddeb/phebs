package store

import (
	"context"
	"fmt"

	"github.com/bmeddeb/phebs/internal/servicecatalogv3"
	surrealdb "github.com/surrealdb/surrealdb.go"
	"github.com/surrealdb/surrealdb.go/pkg/models"
)

type privateServiceRow struct {
	Current serviceStateRec  `json:"present"`
	Prior   *serviceStateRec `json:"reconcile_prior"`
}

// The publication transaction owns the candidate pointer, schedule and all
// pages. A conflict or cancellation leaves the failed prefix repairable.
// Unlike activation, reconciliation never advances the summary mid-plan.
func (s *Surreal) rollbackServiceReconcile(ctx context.Context, tx *surrealdb.Transaction, plan ServiceStateV3Plan) error {
	repo := plan.Repository
	summaries, err := storeQuery[[]serviceRepositoryStateRec](ctx, s.accounting, tx, "SELECT * FROM $rid", map[string]any{"rid": serviceStateV3RepositoryID(repo)}, storeRead())
	if err != nil {
		return err
	}
	rows := firstDomainRows(summaries)
	if plan.SummaryControlRevision == 0 {
		if len(rows) != 0 {
			return ErrConflict
		}
	} else {
		if len(rows) != 1 {
			return fmt.Errorf("rollback service reconciliation: missing committed summary: %w", ErrInvalidServiceStateV3)
		}
		summary, e := serviceStateV3RepositoryFromRec(rows[0])
		if e != nil || summary.Repository != repo || summary.ControlRevision != plan.SummaryControlRevision || summary.SummaryDigest != plan.SummaryDigest {
			return fmt.Errorf("rollback service reconciliation: different committed summary: %w", ErrInvalidServiceStateV3)
		}
	}
	owner, err := s.serviceStateV3PreimageInventory(ctx, tx, repo, false)
	if err != nil {
		return err
	}
	if owner != nil && (owner.SnapshotRevision > plan.SummaryControlRevision || owner.SnapshotRevision == plan.SummaryControlRevision && owner.SnapshotDigest != plan.SummaryDigest) {
		return fmt.Errorf("rollback service reconciliation: preimage owner: %w", ErrInvalidServiceStateV3)
	}
	// A service can occur once in either the member or removal delta.
	// At most one current write and one preimage delete per changed key.
	const page = MaxServiceStateV3ChunkRows / 2
	remaining := plan.RowsWritten
	if remaining > 2*servicecatalogv3.MaxTotalServices {
		return fmt.Errorf("rollback service reconciliation: invalid write count: %w", ErrInvalidServiceStateV3)
	}
	after := ""
	for {
		results, err := storeQuery[[]privateServiceRow](ctx, s.accounting, tx, `
SELECT $this AS present, reconcile_prior, service_key FROM service_state_v3_current WHERE repository=$repo AND service_key>$after
 AND visible_from>$revision ORDER BY service_key LIMIT $limit`, map[string]any{
			"repo": repo, "revision": plan.SummaryControlRevision, "after": after, "limit": page}, storeRead())
		if err != nil {
			return err
		}
		batch := firstDomainRows(results)
		remaining -= int64(len(batch))
		if len(batch) > page || remaining < 0 {
			return fmt.Errorf("rollback service reconciliation: too many future rows: %w", ErrInvalidServiceStateV3)
		}
		if len(batch) > 0 {
			if err := s.undoServiceRows(ctx, tx, plan, batch, owner); err != nil {
				return err
			}
			after = batch[len(batch)-1].Current.ServiceKey
		}
		if len(batch) < page {
			break
		}
	}
	if remaining != 0 {
		return fmt.Errorf("rollback service reconciliation: incomplete future rows: %w", ErrInvalidServiceStateV3)
	}
	return nil
}

// Restore exactly the preceding committed row. A selected preimage may
// belong to an older snapshot than that row. Never consume it in that case.
func (s *Surreal) undoServiceRows(ctx context.Context, tx *surrealdb.Transaction, plan ServiceStateV3Plan, batch []privateServiceRow, owner *serviceRepositoryStateRec) error {
	repo := plan.Repository
	keys := make([]string, 0, len(batch))
	for _, pair := range batch {
		row := pair.Current
		if pair.Prior == nil && row.ControlRevision > 1 {
			keys = append(keys, row.ServiceKey)
		}
	}
	images := make(map[string]serviceStateRec, len(keys))
	if len(keys) > 0 {
		if owner == nil {
			return fmt.Errorf("rollback service reconciliation: missing prior snapshot: %w", ErrInvalidServiceStateV3)
		}
		results, err := storeQuery[[]serviceStateRec](ctx, s.accounting, tx, `
SELECT * FROM service_state_v3_preimage WHERE repository=$repo AND snapshot_revision=$revision
 AND service_key IN $keys LIMIT $limit`, map[string]any{"repo": repo, "revision": owner.SnapshotRevision, "keys": keys, "limit": len(keys) + 1}, storeRead())
		if err != nil {
			return err
		}
		for _, row := range firstDomainRows(results) {
			if _, err := decodeServiceStateV3Preimage(repo, row.ServiceKey, owner.SnapshotRevision, owner.SnapshotDigest, row); err != nil {
				return err
			}
			images[row.ServiceKey] = row
		}
		if len(images) != len(keys) {
			return fmt.Errorf("rollback service reconciliation: missing preimage: %w", ErrInvalidServiceStateV3)
		}
	}
	deletes := []models.RecordID{}
	restores := []map[string]any{}
	for _, pair := range batch {
		row := pair.Current
		rid := serviceStateV3ID(repo, row.ServiceKey)
		id, _ := rid.ID.(string)
		if _, err := serviceStateV3FromRec(row); err != nil || row.Repository != repo || row.VisibleFrom != plan.SummaryControlRevision+1 ||
			!validServiceCatalogV3RecordID(row.RecID, "service_state_v3_current", id) {
			return fmt.Errorf("rollback service reconciliation: invalid private row: %w", ErrInvalidServiceStateV3)
		}
		if row.ControlRevision == 1 && pair.Prior == nil {
			deletes = append(deletes, rid)
			continue
		}
		prior := pair.Prior
		if prior == nil {
			image, ok := images[row.ServiceKey]
			if !ok {
				return fmt.Errorf("rollback service reconciliation: missing prior row: %w", ErrInvalidServiceStateV3)
			}
			prior = &image
			deletes = append(deletes, *image.RecID)
		}
		state, err := serviceStateV3FromRec(*prior)
		if err != nil || prior.Repository != repo || prior.ServiceKey != row.ServiceKey || prior.ControlRevision+1 != row.ControlRevision ||
			prior.VisibleFrom == 0 || prior.VisibleFrom > plan.SummaryControlRevision {
			return fmt.Errorf("rollback service reconciliation: invalid preceding revision: %w", ErrInvalidServiceStateV3)
		}
		content := serviceStateContent(*state)
		content["visible_from"] = prior.VisibleFrom
		restores = append(restores, map[string]any{"rid": rid, "content": content})
	}
	written, err := storeQuery[any](ctx, s.accounting, tx, `
FOR $rid IN $deletes { DELETE $rid RETURN NONE; };
FOR $row IN $restores { UPDATE $row.rid CONTENT $row.content RETURN NONE; };`,
		map[string]any{"deletes": deletes, "restores": restores}, storeWrite(uint64(len(deletes)+len(restores))))
	if err != nil {
		return err
	}
	for _, r := range *written {
		if r.Error != nil {
			return fmt.Errorf("rollback service reconciliation: write rejected: %w", ErrInvalidServiceStateV3)
		}
	}
	return nil
}
