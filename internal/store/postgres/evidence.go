package postgres

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

var (
	_           store.EvidenceStore                 = (*Store)(nil)
	_           store.PartitionedEvidenceStore      = (*Store)(nil)
	_           store.EvidenceChunkAccountingStore  = (*Store)(nil)
	_           store.PartitionedExtractionRunStore = (*Store)(nil)
	_           store.CandidateControlOutcomeStore  = (*Store)(nil)
	errEvidence                                     = errors.New("postgresql evidence operation failed")
)

func evidenceError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return store.ErrNotFound
	}
	return failure(ctx, errEvidence)
}

func evidenceExec(ctx context.Context, tx pgx.Tx, sql string, args ...any) error {
	_, err := tx.Exec(ctx, sql, args...)
	return evidenceError(ctx, err)
}

func (s *Store) BeginExtractionRun(ctx context.Context, scope store.ExtractionScope, extractor string) (*store.ExtractionRun, error) {
	return s.beginEvidence(ctx, scope, extractor, store.ExtractionRun{})
}

func (s *Store) BeginPartitionedExtractionRun(ctx context.Context, scope store.ExtractionScope, extractor, plan, candidate, schema string, limits store.PartitionedExtractionRunLimits) (*store.ExtractionRun, error) {
	return s.beginEvidence(ctx, scope, extractor, store.ExtractionRun{
		PartitionActive: true, PartitionPlanDigest: plan, PartitionCandidateDigest: candidate,
		PartitionPlanSchema: schema, PartitionFactLimit: limits.Facts, PartitionRowLimit: limits.Rows, PartitionReferenceLimit: limits.References,
	})
}

func (s *Store) beginEvidence(ctx context.Context, scope store.ExtractionScope, extractor string, r store.ExtractionRun) (*store.ExtractionRun, error) {
	r.Repo, r.Commit, r.UnitDigest, r.Domain, r.Extractor = scope.Repository, scope.Commit, scope.UnitDigest, scope.Domain, extractor
	if err := r.ValidateStaging(); err != nil {
		return nil, err
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, errEvidence
	}
	r.ID, r.StartedAt, r.Status = hex.EncodeToString(id[:]), time.Now().UTC(), "staged"
	meta, err := json.Marshal(r)
	if err != nil {
		return nil, errEvidence
	}
	attempt, err := json.Marshal(store.ExtractionAttempt{RunID: r.ID, Repo: r.Repo, Commit: r.Commit, Domain: r.Domain, UnitDigest: r.UnitDigest, Extractor: r.Extractor, StartedAt: r.StartedAt, Status: r.Status})
	if err != nil {
		return nil, errEvidence
	}
	key := scope.PublicationKey()
	err = s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		// A run may be prepared before a repo is indexed. Only publication
		// grants visibility. Capture candidate control identity when present.
		if err := evidenceExec(ctx, tx, "SELECT name FROM phebs.repo WHERE name=$1 FOR NO KEY UPDATE", r.Repo); err != nil {
			return err
		}
		// A displaced active partition no longer owns the attempt, so
		// release its staging protection. Sealed history remains replayable.
		if err := evidenceExec(ctx, tx, `UPDATE phebs.evidence_run SET active=false,status='aborted'
 WHERE active AND id=(SELECT run_id FROM phebs.evidence_attempt WHERE scope=$1)`, key); err != nil {
			return err
		}
		if err := evidenceExec(ctx, tx, `INSERT INTO phebs.evidence_run
   (id,repo,scope,head,unit,domain,started,metadata,candidate,plan,active,binding)
   VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,(SELECT payload FROM phebs.candidate_manifest WHERE repo=$2))`,
			r.ID, r.Repo, key, r.Commit, r.UnitDigest, r.Domain, r.StartedAt, meta, r.PartitionCandidateDigest, r.PartitionPlanDigest, r.PartitionActive); err != nil {
			return err
		}
		return evidenceExec(ctx, tx, `INSERT INTO phebs.evidence_attempt(scope,repo,run_id,status,payload)
   VALUES ($1,$2,$3,'staged',$4) ON CONFLICT(scope) DO UPDATE SET run_id=excluded.run_id,status='staged',payload=excluded.payload`, key, r.Repo, r.ID, attempt)
	})
	if err != nil {
		return nil, err
	}
	return &r, nil
}

type evidenceTotals struct{ facts, rows, refs, chunks int64 }
type stagedRun struct {
	store.ExtractionRun
	totals   evidenceTotals
	binding  []byte
	seal     string
	sealHash []byte
	refused  bool
}

// The run lock serializes receipt lookup, reference union and counters
// with abort and publication. Publishers lock the parent repository first.
func lockEvidence(ctx context.Context, tx pgx.Tx, id string) (stagedRun, error) {
	var r stagedRun
	var raw []byte
	var status string
	var active bool
	err := tx.QueryRow(ctx, `SELECT metadata,status,active,binding,seal,seal_hash,refused,facts,rows_count,refs,chunks
 FROM phebs.evidence_run WHERE id=$1 FOR UPDATE`, id).Scan(&raw, &status, &active, &r.binding, &r.seal, &r.sealHash, &r.refused, &r.totals.facts, &r.totals.rows, &r.totals.refs, &r.totals.chunks)
	if err != nil {
		return r, evidenceError(ctx, err)
	}
	if json.Unmarshal(raw, &r.ExtractionRun) != nil || r.ID != id {
		return r, errEvidence
	}
	if status != "staged" {
		return r, store.ErrConflict
	}
	r.PartitionActive = active
	r.PartitionSealed = r.seal != ""
	return r, nil
}

func (s *Store) AbortExtractionRun(ctx context.Context, id string) error {
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		r, err := lockEvidence(ctx, tx, id)
		if err != nil {
			return err
		}
		if r.PartitionSealed {
			return store.ErrConflict
		}
		if err := evidenceExec(ctx, tx, "UPDATE phebs.evidence_run SET status='aborted',active=false WHERE id=$1", id); err != nil {
			return err
		}
		return evidenceExec(ctx, tx, "UPDATE phebs.evidence_attempt SET status='aborted' WHERE run_id=$1", id)
	})
}

func (s *Store) AddEvidence(ctx context.Context, runID string, atoms []store.EvidenceAtom, assoc []store.SnapshotEvidence, claims []store.Assertion) error {
	return s.stageEvidence(ctx, runID, "", -1, atoms, assoc, claims)
}

func (s *Store) AddEvidenceChunk(ctx context.Context, runID, id string, facts int, atoms []store.EvidenceAtom, assoc []store.SnapshotEvidence, claims []store.Assertion) error {
	if id == "" {
		return store.ErrConflict
	}
	return s.stageEvidence(ctx, runID, id, facts, atoms, assoc, claims)
}

const receiptSQL = `SELECT run_id,id,digest,facts,rows_count,refs FROM phebs.evidence_chunk WHERE run_id=$1 AND id=$2`

func (s *Store) GetEvidenceChunkAccounting(ctx context.Context, runID, id string) (store.EvidenceChunkAccounting, error) {
	rows, err := readRows(ctx, s, errEvidence, receiptSQL, pgx.RowToStructByPos[store.EvidenceChunkAccounting], runID, id)
	if err != nil {
		return store.EvidenceChunkAccounting{}, err
	}
	if len(rows) == 0 {
		return store.EvidenceChunkAccounting{}, store.ErrNotFound
	}
	if !rows[0].Valid(runID, id) {
		return store.EvidenceChunkAccounting{}, errEvidence
	}
	return rows[0], nil
}

func (s *Store) stageEvidence(ctx context.Context, runID, id string, facts int, atoms []store.EvidenceAtom, assoc []store.SnapshotEvidence, claims []store.Assertion) error {
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		r, err := lockEvidence(ctx, tx, runID)
		if err != nil {
			return err
		}
		if r.PartitionSealed || (r.PartitionPlanDigest != "" && !r.PartitionActive) {
			return store.ErrConflict
		}
		chunk, err := r.PrepareChunk(id, facts, atoms, assoc, claims)
		if err != nil {
			return err
		}
		a := &chunk.Accounting
		var old store.EvidenceChunkAccounting
		err = tx.QueryRow(ctx, receiptSQL, runID, a.ChunkID).Scan(&old.RunID, &old.ChunkID, &old.ContentDigest, &old.FactCount, &old.RowDelta, &old.ReferenceDelta)
		if err == nil {
			if old.ContentDigest != a.ContentDigest || old.FactCount != a.FactCount {
				return store.ErrConflict
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return evidenceError(ctx, err)
		}
		limits := r.EvidenceLimits()
		if r.totals.facts+a.FactCount > limits.Facts {
			return store.ErrConflict
		}
		if err := stageOccurrences(ctx, tx, &chunk); err != nil {
			return err
		}
		if err := stageAssertions(ctx, tx, &chunk); err != nil {
			return err
		}
		if r.totals.rows+a.RowDelta > limits.Rows || r.totals.refs+a.ReferenceDelta > limits.References {
			return store.ErrConflict
		}
		if err := evidenceExec(ctx, tx, `INSERT INTO phebs.evidence_chunk(run_id,id,digest,facts,rows_count,refs) VALUES($1,$2,$3,$4,$5,$6)`,
			runID, a.ChunkID, a.ContentDigest, a.FactCount, a.RowDelta, a.ReferenceDelta); err != nil {
			return err
		}
		return evidenceExec(ctx, tx, `UPDATE phebs.evidence_run SET facts=facts+$2,rows_count=rows_count+$3,refs=refs+$4,chunks=chunks+1 WHERE id=$1`,
			runID, a.FactCount, a.RowDelta, a.ReferenceDelta)
	})
}

func stageOccurrences(ctx context.Context, tx pgx.Tx, c *store.PreparedEvidenceChunk) error {
	// Stagers share this lock. Only the short orphan-atom deletion step
	// takes it exclusively, so a conflicting atom cannot disappear before
	// the occurrence foreign key is installed.
	if err := evidenceExec(ctx, tx, "SELECT pg_advisory_xact_lock_shared(72844080)"); err != nil {
		return err
	}
	// Lock shared atoms in a consistent order across concurrent runs.
	sort.Slice(c.Atoms, func(i, j int) bool { return c.Atoms[i].ID < c.Atoms[j].ID })
	ids := make([]string, len(c.Atoms))
	data := make([][]byte, len(c.Atoms))
	for i, a := range c.Atoms {
		raw, err := json.Marshal(a)
		if err != nil {
			return errEvidence
		}
		ids[i], data[i] = a.ID, raw
	}
	if err := evidenceExec(ctx, tx, `INSERT INTO phebs.evidence_atom(id,payload)
 SELECT * FROM unnest($1::text[],$2::bytea[]) ON CONFLICT DO NOTHING`, ids, data); err != nil {
		return err
	}
	n := len(c.Occurrences)
	keys, atoms, values := make([]string, n), make([]string, n), make([][]byte, n)
	for i, o := range c.Occurrences {
		raw, err := json.Marshal(o)
		if err != nil {
			return errEvidence
		}
		keys[i], atoms[i], values[i] = o.ID, o.AtomID, raw
	}
	tag, err := tx.Exec(ctx, `INSERT INTO phebs.evidence_occurrence(run_id,id,atom,payload)
 SELECT $1,* FROM unnest($2::text[],$3::text[],$4::bytea[]) ON CONFLICT DO NOTHING`, c.Accounting.RunID, keys, atoms, values)
	c.Accounting.RowDelta = tag.RowsAffected()
	return evidenceError(ctx, err)
}

func stageAssertions(ctx context.Context, tx pgx.Tx, c *store.PreparedEvidenceChunk) error {
	n := len(c.Assertions)
	if n == 0 {
		return nil
	}
	ids := make([]string, n)
	for i, a := range c.Assertions {
		ids[i] = a.ID
	}
	rows, err := tx.Query(ctx, `SELECT payload FROM phebs.evidence_assertion WHERE run_id=$1 AND id=ANY($2)`, c.Accounting.RunID, ids)
	if err != nil {
		return evidenceError(ctx, err)
	}
	prior, err := pgx.CollectRows(rows, decodeEvidence[store.Assertion])
	if err != nil {
		return errEvidence
	}
	old := make(map[string]store.Assertion, len(prior))
	for _, a := range prior {
		old[a.ID] = a
	}
	predicates, subjects, objects, lineages := make([][]byte, n), make([][]byte, n), make([][]byte, n), make([][]byte, n)
	unresolved, refs, data := make([]bool, n), make([]int32, n), make([][]byte, n)
	for i, a := range c.Assertions {
		if prev, ok := old[a.ID]; ok {
			if err := a.MergeEvidence(prev); err != nil {
				return err
			}
			c.Accounting.ReferenceDelta -= int64(len(prev.Supporting) + len(prev.Contradicting))
		} else {
			c.Accounting.RowDelta++
		}
		edges := len(a.Supporting) + len(a.Contradicting)
		c.Accounting.ReferenceDelta += int64(edges)
		predicates[i], subjects[i], objects[i], lineages[i] = []byte(a.Predicate), []byte(a.Subject), []byte(a.Object), []byte(a.Lineage)
		unresolved[i], refs[i] = a.Tier == "unresolved", int32(edges)
		raw, err := json.Marshal(a)
		if err != nil {
			return errEvidence
		}
		data[i] = raw
	}
	return evidenceExec(ctx, tx, `INSERT INTO phebs.evidence_assertion(run_id,id,predicate,subject,object_value,lineage,unresolved,refs,payload)
 SELECT $1,* FROM unnest($2::text[],$3::bytea[],$4::bytea[],$5::bytea[],$6::bytea[],$7::boolean[],$8::integer[],$9::bytea[])
 ON CONFLICT(run_id,id) DO UPDATE SET refs=excluded.refs,payload=excluded.payload`,
		c.Accounting.RunID, ids, predicates, subjects, objects, lineages, unresolved, refs, data)
}

func decodeEvidence[T any](row pgx.CollectableRow) (T, error) {
	var raw []byte
	var value T
	if err := row.Scan(&raw); err != nil {
		return value, err
	}
	return value, json.Unmarshal(raw, &value)
}

func evidenceOne[T any](ctx context.Context, s *Store, query string, args ...any) (*T, error) {
	rows, err := readRows(ctx, s, errEvidence, query, decodeEvidence[T], args...)
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, store.ErrNotFound
	}
	return &rows[0], nil
}
