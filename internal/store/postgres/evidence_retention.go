package postgres

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

func (s *Store) PinRun(ctx context.Context, id, kind string) error {
	return s.pinEvidence(ctx, id, strings.TrimSpace(kind), false)
}

func (s *Store) PinPartitionedExtractionRun(ctx context.Context, id, owner string) error {
	return s.pinEvidence(ctx, id, owner, true)
}

func ownerKey(owner string) []byte {
	key := sha256.Sum256([]byte(owner))
	return key[:]
}

func (s *Store) pinEvidence(ctx context.Context, id, owner string, partitioned bool) error {
	if !validEvidenceID(id) || !validEvidenceID(owner) || strings.TrimSpace(owner) != owner {
		return errEvidence
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var status, seal string
		if err := tx.QueryRow(ctx, "SELECT status,seal FROM phebs.evidence_run WHERE id=$1 FOR UPDATE", id).Scan(&status, &seal); err != nil {
			return evidenceError(ctx, err)
		}
		if partitioned {
			var rooted bool
			err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM phebs.evidence_root WHERE run_id=$1 OR prior=$1)
 OR EXISTS(SELECT FROM phebs.evidence_pin WHERE run_id=$1 AND owner=$2)`, id, owner).Scan(&rooted)
			if err != nil {
				return evidenceError(ctx, err)
			}
			if seal == "" || !rooted {
				return store.ErrConflict
			}
		} else if status != "published" && status != "superseded" {
			return store.ErrConflict
		}
		return evidenceExec(ctx, tx, "INSERT INTO phebs.evidence_pin(run_id,owner,owner_key,partitioned) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING", id, owner, ownerKey(owner), partitioned)
	})
}

// Lock the run before deleting its pin, just as pinEvidence and pinProof
// lock before insertion. The trigger may otherwise update runs in heap
// order. Delete only keys selected and locked in this statement.
const lockPartitionedPins = `WITH locked AS MATERIALIZED (
 SELECT p.run_id,p.owner_key FROM phebs.evidence_pin p
 JOIN phebs.evidence_run r ON r.id=p.run_id WHERE p.partitioned AND `

const deleteLockedPins = `
 ORDER BY r.id,p.owner_key FOR UPDATE OF r
) DELETE FROM phebs.evidence_pin p USING locked l
 WHERE p.run_id=l.run_id AND p.owner_key=l.owner_key`

func (s *Store) UnpinPartitionedExtractionRun(ctx context.Context, id, owner string) error {
	if !validEvidenceID(id) || !validEvidenceID(owner) {
		return errEvidence
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return evidenceExec(ctx, tx, lockPartitionedPins+"p.run_id=$1 AND p.owner=$2"+deleteLockedPins, id, owner)
	})
}

func (s *Store) UnpinPartitionedExtractionOwner(ctx context.Context, owner string) error {
	if !validEvidenceID(owner) {
		return errEvidence
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return evidenceExec(ctx, tx, lockPartitionedPins+"p.owner=$1"+deleteLockedPins, owner)
	})
}

func (s *Store) ReconcilePartitionedExtractionOwners(ctx context.Context, owners []string) error {
	if len(owners) > 262144 {
		return errEvidence
	}
	for _, owner := range owners {
		if !validEvidenceID(owner) || !strings.HasPrefix(owner, "relationship:sha256:") || strings.TrimSpace(owner) != owner {
			return errEvidence
		}
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return evidenceExec(ctx, tx, lockPartitionedPins+`p.owner LIKE 'relationship:%' AND p.owner<>ALL(coalesce($1::text[],'{}'))`+deleteLockedPins, owners)
	})
}

// A pin acquired while the collector waited for the run lock must be
// observed in a fresh snapshot before any destructive transition.
func protectedEvidence(ctx context.Context, tx pgx.Tx, id string) (bool, error) {
	var keep bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM phebs.evidence_pin WHERE run_id=$1)
 OR EXISTS(SELECT FROM phebs.evidence_root WHERE run_id=$1 OR prior=$1)`, id).Scan(&keep)
	return keep, evidenceError(ctx, err)
}

const evidenceVictim = `SELECT id,status FROM phebs.evidence_run r WHERE id=(
 SELECT id FROM (
 (SELECT id,started,status='deleting' AS draining FROM phebs.evidence_run
 WHERE pins=0 AND status IN ('deleting','aborted','superseded')
 ORDER BY (status='deleting') DESC,started,id LIMIT 1)
 UNION ALL
 (SELECT id,started,false FROM phebs.evidence_run
 WHERE pins=0 AND status='staged' AND NOT active AND seal='' AND started<$1
 ORDER BY started,id LIMIT 1)
 ) head ORDER BY draining DESC,started,id LIMIT 1)
 AND pins=0 AND (status IN ('deleting','aborted','superseded') OR (status='staged' AND NOT active AND seal='' AND started<$1))
 FOR UPDATE`

func (s *Store) SweepEvidence(ctx context.Context, now time.Time, stale time.Duration) (store.EvidenceSweepProgress, error) {
	var progress store.EvidenceSweepProgress
	if stale < 0 {
		return progress, errEvidence
	}
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var id, status string
		err := tx.QueryRow(ctx, evidenceVictim, now.Add(-stale)).Scan(&id, &status)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return evidenceError(ctx, err)
		}
		if keep, err := protectedEvidence(ctx, tx, id); keep || err != nil {
			return err
		}
		if status != "deleting" {
			if err := evidenceExec(ctx, tx, "UPDATE phebs.evidence_run SET status='deleting' WHERE id=$1", id); err != nil {
				return err
			}
			progress.RunsMarkedDeleting = 1
			return evidenceExec(ctx, tx, "UPDATE phebs.evidence_attempt SET status='aborted' WHERE run_id=$1 AND status='staged'", id)
		}
		return sweepEvidenceRows(ctx, tx, id, &progress)
	})
	if err != nil {
		return store.EvidenceSweepProgress{}, err
	}
	return progress, nil
}

// Lock the same atom keys in the same order as staging. Check references
// in a separate statement so the snapshot includes any waiting publisher.
const lockOrphans = `SELECT count(*) FROM (SELECT id FROM phebs.evidence_atom WHERE id=ANY($1) ORDER BY id FOR UPDATE) locked`

func sweepEvidenceRows(ctx context.Context, tx pgx.Tx, id string, p *store.EvidenceSweepProgress) error {
	rows, err := tx.Query(ctx, `DELETE FROM phebs.evidence_occurrence WHERE run_id=$1 AND id IN
 (SELECT id FROM phebs.evidence_occurrence WHERE run_id=$1 ORDER BY id LIMIT $2) RETURNING atom`, id, store.EvidenceSweepBatch/2)
	if err != nil {
		return evidenceError(ctx, err)
	}
	atoms, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return evidenceError(ctx, err)
	}
	if len(atoms) > 0 {
		p.AssociationRowsDeleted = len(atoms)
		if err := evidenceExec(ctx, tx, lockOrphans, atoms); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM phebs.evidence_atom a WHERE id=ANY($1)
 AND NOT EXISTS(SELECT FROM phebs.evidence_occurrence WHERE atom=a.id)`, atoms)
		p.AtomRowsDeleted = int(tag.RowsAffected())
		return evidenceError(ctx, err)
	}
	for _, batch := range []struct {
		table string
		count *int
	}{{"phebs.evidence_assertion", &p.AssertionRowsDeleted}, {"phebs.evidence_chunk", &p.ChunkRowsDeleted}} {
		tag, err := tx.Exec(ctx, "DELETE FROM "+batch.table+" WHERE run_id=$1 AND id IN (SELECT id FROM "+batch.table+" WHERE run_id=$1 ORDER BY id LIMIT $2)", id, store.EvidenceSweepBatch)
		if err != nil {
			return evidenceError(ctx, err)
		}
		*batch.count = int(tag.RowsAffected())
		if *batch.count > 0 {
			return nil
		}
	}
	p.RunsDeleted = 1
	return evidenceExec(ctx, tx, "DELETE FROM phebs.evidence_run WHERE id=$1", id)
}
