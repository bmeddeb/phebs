package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

var (
	_ store.ProofBundleStore          = (*Store)(nil)
	_ store.ProofBundleRetentionStore = (*Store)(nil)
)

// Keep opaque bytes and nanosecond expiry boundaries independent of JSON
// normalization and PostgreSQL's microsecond timestamp precision.
const proofSchema = `
CREATE TABLE phebs.proof_bundle (
 id text COLLATE "C" PRIMARY KEY CHECK(id ~ '^pb_[0-9a-f]{64}$'),
 content bytea NOT NULL CHECK(octet_length(content) BETWEEN 1 AND 67108864),
 repositories text[] COLLATE "C" NOT NULL CHECK(cardinality(repositories)<=10000),
 run_ids text[] COLLATE "C" NOT NULL CHECK(cardinality(run_ids)<=10000),
 retained_sec bigint NOT NULL, retained_ns integer NOT NULL CHECK(retained_ns BETWEEN 0 AND 999999999)
);
CREATE INDEX proof_expiry ON phebs.proof_bundle(retained_sec,retained_ns,id);
ALTER TABLE phebs.evidence_pin ADD COLUMN proof_id text COLLATE "C"
 REFERENCES phebs.proof_bundle(id) ON DELETE CASCADE,
 ADD CHECK(proof_id IS NULL OR (NOT partitioned AND owner='proof-bundle:'||proof_id));
CREATE INDEX proof_owned_pins ON phebs.evidence_pin(proof_id) WHERE proof_id IS NOT NULL;
GRANT SELECT,INSERT,DELETE,UPDATE(retained_sec,retained_ns) ON phebs.proof_bundle TO phebs_runtime;
`

const putProof = `INSERT INTO phebs.proof_bundle AS b(id,content,repositories,run_ids,retained_sec,retained_ns)
 VALUES($1,$2,coalesce($3::text[],'{}'),coalesce($4::text[],'{}'),$5,$6)
 ON CONFLICT(id) DO UPDATE SET retained_sec=excluded.retained_sec,retained_ns=excluded.retained_ns
 WHERE b.content=excluded.content AND b.repositories=excluded.repositories AND b.run_ids=excluded.run_ids`

// Lock in run-ID order. Both evidence collectors recheck protection after
// taking these locks. A missing or ineligible run rolls back the whole put.
const pinProof = `WITH eligible AS MATERIALIZED (
 SELECT id FROM phebs.evidence_run WHERE id=ANY($1::text[])
 AND (status IN ('published','superseded') OR (status='staged' AND seal<>''))
 ORDER BY id FOR UPDATE
), added AS (
 INSERT INTO phebs.evidence_pin(run_id,owner,owner_key,partitioned,proof_id)
 SELECT id,$2,$3,false,$4 FROM eligible ON CONFLICT DO NOTHING RETURNING run_id
)
SELECT (SELECT count(*) FROM eligible),
 (SELECT count(*) FROM added)+(SELECT count(*) FROM phebs.evidence_pin WHERE proof_id=$4)`

func (s *Store) PutProofBundle(ctx context.Context, b store.ProofBundleRecord) error {
	if err := b.Validate(); err != nil {
		return fmt.Errorf("put proof bundle: %w", err)
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, putProof, b.ID, []byte(b.Content), b.Repositories, b.RunIDs, b.RetainedAt.Unix(), b.RetainedAt.Nanosecond())
		if err != nil {
			return evidenceError(ctx, err)
		}
		if tag.RowsAffected() != 1 {
			return store.ErrConflict
		}
		if len(b.RunIDs) == 0 {
			return nil
		}
		owner := "proof-bundle:" + b.ID
		var eligible, owned int
		if err := tx.QueryRow(ctx, pinProof, b.RunIDs, owner, ownerKey(owner), b.ID).Scan(&eligible, &owned); err != nil {
			return evidenceError(ctx, err)
		}
		if eligible != len(b.RunIDs) || owned != eligible {
			return store.ErrConflict
		}
		return nil
	})
}

// Authorization belongs to the API, which rechecks every stored repository.
func (s *Store) GetProofBundle(ctx context.Context, id string, activeAfter *time.Time) (*store.ProofBundleRecord, error) {
	if !store.ValidProofBundleID(id) {
		return nil, store.ErrNotFound
	}
	var cutoff time.Time
	if activeAfter != nil {
		cutoff = *activeAfter
	}
	rows, err := readRows(ctx, s, errEvidence, `SELECT content,repositories,run_ids,retained_sec,retained_ns FROM phebs.proof_bundle
 WHERE id=$1 AND ($2::boolean OR (retained_sec,retained_ns)>($3,$4))`, func(row pgx.CollectableRow) (store.ProofBundleRecord, error) {
		b := store.ProofBundleRecord{ID: id}
		var sec, ns int64
		var raw []byte
		err := row.Scan(&raw, &b.Repositories, &b.RunIDs, &sec, &ns)
		b.Content = string(raw)
		b.RetainedAt = time.Unix(sec, ns).UTC()
		return b, err
	}, id, activeAfter == nil, cutoff.Unix(), cutoff.Nanosecond())
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, store.ErrNotFound
	}
	if err := rows[0].Validate(); err != nil {
		return nil, fmt.Errorf("get proof bundle: %w", err)
	}
	return &rows[0], nil
}

// The foreign key releases only this bundle's pins. SweepEvidence retains
// sole authority to delete evidence after all other references disappear.
func (s *Store) SweepProofBundles(ctx context.Context, cutoff time.Time) (int, error) {
	if cutoff.IsZero() {
		return 0, errors.New("sweep proof bundles: active-after cutoff is required")
	}
	var deleted int
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		// Match PutProofBundle: lock the bundle, then its runs by ID.
		// Consume every lock before the foreign key cascades to pin_delta.
		var selected int
		err := tx.QueryRow(ctx, `WITH victim AS MATERIALIZED (
 SELECT id,cardinality(run_ids) AS expected FROM phebs.proof_bundle WHERE (retained_sec,retained_ns)<=($1,$2)
 ORDER BY retained_sec,retained_ns,id LIMIT 1 FOR UPDATE
), locked AS MATERIALIZED (
 SELECT r.id FROM victim v JOIN phebs.evidence_pin p ON p.proof_id=v.id
 JOIN phebs.evidence_run r ON r.id=p.run_id ORDER BY r.id FOR UPDATE OF r
), removed AS (
 DELETE FROM phebs.proof_bundle b USING victim v
 WHERE b.id=v.id AND v.expected=(SELECT count(*) FROM locked) RETURNING b.id
) SELECT (SELECT count(*) FROM victim),(SELECT count(*) FROM removed)`, cutoff.Unix(), cutoff.Nanosecond()).Scan(&selected, &deleted)
		if err != nil {
			return evidenceError(ctx, err)
		}
		if selected != deleted {
			return fmt.Errorf("proof pin count mismatch: expiry blocked by inconsistent bundle: %w", store.ErrConflict)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return deleted, nil
}
