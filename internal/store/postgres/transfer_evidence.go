package postgres

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

func evidenceWriters(ctx context.Context, tx pgx.Tx, t map[string]*transferTable, changes *TransferRewrites) store.OfflineEvidence {
	return store.OfflineEvidence{
		Runs: transferWriter(ctx, tx, t["evidence_run"], func(r store.OfflineRun) ([]any, error) {
			if r.Status == "staged" && !r.PartitionSealed {
				r.Status = "aborted"
				changes.RunsAborted++
			}
			raw, err := json.Marshal(r.ExtractionRun)
			var seal string
			var sealHash []byte
			if r.PartitionSealed {
				changes.SealedWithoutWitness++
				seal = r.Root
				// Surreal stores the root digest but not the PostgreSQL replay
				// witness. Preserve pinned reads, never authorize a new publication
				// against a pre-transfer seal (no SHA-256 digest has zero length).
				sealHash = []byte{}
			}
			return []any{r.ID, r.Repo, r.Scope().PublicationKey(), r.Commit, r.UnitDigest, r.Domain, r.StartedAt, raw, r.Status, r.PartitionCandidateDigest, nil, r.PartitionPlanDigest, seal, sealHash, false, false, r.Facts, r.Rows, r.Refs, r.Chunks}, err
		}),
		Atoms: transferWriter(ctx, tx, t["evidence_atom"], func(a store.EvidenceAtom) ([]any, error) {
			raw, err := json.Marshal(a)
			return []any{a.ID, raw}, err
		}),
		Occurrences: transferWriter(ctx, tx, t["evidence_occurrence"], func(o store.SnapshotEvidence) ([]any, error) {
			raw, err := json.Marshal(o)
			return []any{o.RunID, o.ID, o.AtomID, raw}, err
		}),
		Assertions: transferWriter(ctx, tx, t["evidence_assertion"], func(a store.Assertion) ([]any, error) {
			raw, err := json.Marshal(a)
			return []any{a.RunID, a.ID, []byte(a.Predicate), []byte(a.Subject), []byte(a.Object), []byte(a.Lineage), a.Tier == "unresolved", len(a.Supporting) + len(a.Contradicting), raw}, err
		}),
		Chunks: transferWriter(ctx, tx, t["evidence_chunk"], func(c store.EvidenceChunkAccounting) ([]any, error) {
			return []any{c.RunID, c.ChunkID, c.ContentDigest, c.FactCount, c.RowDelta, c.ReferenceDelta}, nil
		}),
		Attempts: func(rows []store.ExtractionAttempt) error {
			sealed, err := sealedTransfers(ctx, tx, rows, func(a store.ExtractionAttempt) string { return a.RunID })
			if err != nil {
				return err
			}
			return transferWriter(ctx, tx, t["evidence_attempt"], func(a store.ExtractionAttempt) ([]any, error) {
				if a.Status == "staged" && !sealed[a.RunID] {
					changes.AttemptsAborted++
					a.Status = "aborted"
				}
				scope := store.ExtractionScope{Repository: a.Repo, Commit: a.Commit, Domain: a.Domain, UnitDigest: a.UnitDigest}
				raw, err := json.Marshal(a)
				return []any{scope.PublicationKey(), a.Repo, a.RunID, a.Status, raw}, err
			})(rows)
		},
		Outcomes: transferWriter(ctx, tx, t["evidence_outcome"], func(o store.ExtractionDomainOutcome) ([]any, error) {
			raw, err := json.Marshal(o)
			return []any{o.Scope.Repository, o.Scope.Domain, o.Scope.PublicationKey(), o.CandidateControlFailure, raw}, err
		}),
		Proofs: transferWriter(ctx, tx, t["proof_bundle"], func(b store.ProofBundleRecord) ([]any, error) {
			return []any{b.ID, []byte(b.Content), transferStrings(b.Repositories), transferStrings(b.RunIDs), b.RetainedAt.Unix(), b.RetainedAt.Nanosecond()}, nil
		}),
		Pins: func(rows []store.OfflinePin) error {
			sealed, err := sealedTransfers(ctx, tx, rows, func(p store.OfflinePin) string { return p.RunID })
			if err != nil {
				return err
			}
			return transferWriter(ctx, tx, t["evidence_pin"], func(p store.OfflinePin) ([]any, error) {
				var proof any
				if id, ok := strings.CutPrefix(p.Owner, "proof-bundle:"); ok {
					proof = id
				}
				return []any{p.RunID, p.Owner, ownerKey(p.Owner), sealed[p.RunID] && proof == nil, proof}, nil
			})(rows)
		},
		Intents: transferWriter(ctx, tx, t["typed_index_intent"], func(i store.TypedIndexIntent) ([]any, error) {
			raw, err := json.Marshal(i)
			return []any{i.Repository, raw}, err
		}),
	}
}

func sealedTransfers[T any](ctx context.Context, tx pgx.Tx, batch []T, id func(T) string) (map[string]bool, error) {
	ids := make([]string, len(batch))
	for i, row := range batch {
		ids[i] = id(row)
	}
	rows, err := tx.Query(ctx, "SELECT id FROM phebs.evidence_run WHERE id=ANY($1) AND seal<>''", ids)
	if err != nil {
		return nil, errTransfer
	}
	defer rows.Close()
	sealed := make(map[string]bool)
	for rows.Next() {
		var run string
		if rows.Scan(&run) != nil {
			return nil, errTransfer
		}
		sealed[run] = true
	}
	if rows.Err() != nil {
		return nil, errTransfer
	}
	return sealed, nil
}

// Use set comparisons once offline. Avoid scanning history per proof or
// taking any run locks on a live store.
func reconcileEvidence(ctx context.Context, tx pgx.Tx) error {
	var valid bool
	err := tx.QueryRow(ctx, `WITH ledger AS (
 SELECT run_id,count(*) chunks,sum(facts) facts,sum(rows_count) n,sum(refs) refs FROM phebs.evidence_chunk GROUP BY run_id
 ), occurrences AS (SELECT run_id,count(*) n FROM phebs.evidence_occurrence GROUP BY run_id),
 claims AS (SELECT run_id,count(*) n,sum(refs) refs FROM phebs.evidence_assertion GROUP BY run_id),
 pins AS (SELECT run_id,count(*) n FROM phebs.evidence_pin GROUP BY run_id)
 SELECT NOT EXISTS(SELECT FROM phebs.evidence_run r
 LEFT JOIN ledger l ON r.id=l.run_id LEFT JOIN occurrences o ON r.id=o.run_id
 LEFT JOIN claims a ON r.id=a.run_id LEFT JOIN pins p ON r.id=p.run_id
 WHERE r.pins<>coalesce(p.n,0) OR r.active OR (r.status<>'deleting' AND
 (r.facts<>coalesce(l.facts,0) OR r.chunks<>coalesce(l.chunks,0) OR r.rows_count<>coalesce(l.n,0)
 OR r.rows_count<>coalesce(o.n,0)+coalesce(a.n,0) OR r.refs<>coalesce(l.refs,0) OR r.refs<>coalesce(a.refs,0))))
 AND NOT EXISTS(SELECT FROM phebs.proof_bundle b CROSS JOIN LATERAL unnest(b.run_ids) u(id)
 WHERE NOT EXISTS(SELECT FROM phebs.evidence_pin p WHERE p.run_id=u.id AND p.proof_id=b.id))
 AND NOT EXISTS(SELECT FROM phebs.evidence_pin p JOIN phebs.evidence_run r ON p.run_id=r.id
 LEFT JOIN phebs.proof_bundle b ON b.id=p.proof_id
 WHERE (p.proof_id IS NOT NULL AND NOT (p.run_id=ANY(b.run_ids)))
 OR (r.status NOT IN ('published','superseded') AND r.seal=''))`).Scan(&valid)
	if err != nil || !valid {
		return failure(ctx, errEvidence)
	}
	return nil
}
