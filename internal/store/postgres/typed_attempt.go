package postgres

import (
	"context"
	"errors"

	"github.com/bmeddeb/phebs/internal/readaccounting"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/typedindex"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The generation token lock serializes claim, settlement and stale reaping.
// A worker name is reusable. Match the persisted lease and chunk as well.
func lockTypedLease(ctx context.Context, tx pgx.Tx, c store.GenerationChunk) (typedBinding, error) {
	var empty typedBinding
	if !validClaim(c) || c.Stage != store.TypedIndexScheduleStage || c.ResourceClass != store.GenerationResourceTypedIndex || c.Offset != 0 || c.Length != 1 {
		return empty, typedindex.Stale
	}
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return empty, err
	}
	if err := lockGenerationRepo(ctx, tx, c.Repository); err != nil {
		return empty, err
	}
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return empty, err
	}
	var current bool
	var maxAttempts int
	var receipt string
	actual, err := scanChunk(tx.QueryRow(ctx, lockedChunk, c.ID, c.Repository), &current, &maxAttempts, &receipt)
	if errors.Is(err, store.ErrNotFound) {
		return empty, typedindex.Stale
	}
	if err != nil {
		return empty, err
	}
	spec := store.TypedIndexScheduleSpec(c.Repository, c.Generation)
	digest, err := store.GenerationScheduleDigest(spec)
	if err != nil || !current || !validClaim(*actual) || c.ScheduleDigest != digest || actual.ScheduleDigest != digest || actual.Generation != c.Generation ||
		actual.Stage != c.Stage || actual.ResourceClass != c.ResourceClass || actual.Offset != c.Offset || actual.Length != c.Length ||
		actual.Attempt != c.Attempt || actual.ClaimedBy != c.ClaimedBy || actual.LeaseToken != c.LeaseToken || maxAttempts != spec.MaxAttempts {
		return empty, typedindex.Stale
	}
	parent, err := lockedTypedRoot(ctx, tx, c.Repository)
	if err != nil {
		return empty, err
	}
	if parent.RootDigest != c.Generation {
		return empty, typedindex.Stale
	}
	return parent, nil
}

// BeginTypedIndex persists preflight only. It grants no workspace custody
// or permission to start a native process.
func (s *Store) BeginTypedIndex(ctx context.Context, c store.GenerationChunk) (store.TypedIndexWork, error) {
	var work store.TypedIndexWork
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		parent, err := lockTypedLease(ctx, tx, c)
		if err != nil {
			return err
		}
		id := store.TypedAttemptDigest(c)
		work = parent.TypedIndexWork
		work.AttemptDigest = id
		if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
			return err
		}
		var active string
		err = tx.QueryRow(ctx, "SELECT attempt FROM phebs.typed_index_state WHERE repo=$1", c.Repository).Scan(&active)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return failure(ctx, errRepository)
		}
		if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id,body FROM phebs.typed_index_attempt WHERE repo=$1 AND root=$2 LIMIT $3`, c.Repository, c.Generation, store.MaxTypedIndexAttemptsPerRoot+1)
		if err != nil {
			return failure(ctx, errRepository)
		}
		type entry struct {
			ID   string
			Body []byte
		}
		records, err := pgx.CollectRows(rows, pgx.RowToStructByPos[entry])
		if err != nil {
			return failure(ctx, errRepository)
		}
		if len(records) > store.MaxTypedIndexAttemptsPerRoot {
			return typedindex.Capacity
		}
		initial := store.NewTypedPreflight(c, work.Admission.Digest())
		work.Stage, work.States = initial.Stage, initial.States
		replay := false
		for _, record := range records {
			attempt, err := store.DecodeTypedAttempt(c.Generation, record.ID, string(record.Body))
			if err != nil {
				return err
			}
			if record.ID == id {
				if active != id || !ownsAttempt(attempt, initial, work) {
					return typedindex.Stale
				}
				work.Stage, work.States, work.Growth, work.Custody = attempt.Stage, attempt.States, attempt.Growth, attempt.Custody
				replay = true
			}
		}
		if replay {
			return nil
		}
		if active == id {
			return typedindex.Invalid
		}
		if len(records) == store.MaxTypedIndexAttemptsPerRoot {
			return typedindex.Capacity
		}
		work.Resume = c.Attempt > 0 || active != ""
		body, err := initial.Encode()
		if err != nil {
			return err
		}
		if err := readaccounting.Charge(ctx, readaccounting.StoreWriteAttempt, 1); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO phebs.typed_index_attempt(repo,root,id,body) VALUES($1,$2,$3,$4)`, c.Repository, c.Generation, id, []byte(body)); err != nil {
			return failure(ctx, errRepository)
		}
		if err := readaccounting.Charge(ctx, readaccounting.StoreWriteAttempt, 1); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO phebs.typed_index_state(repo,root,attempt) VALUES($1,$2,$3)
 ON CONFLICT(repo) DO UPDATE SET root=excluded.root,attempt=excluded.attempt`, c.Repository, c.Generation, id); err != nil {
			return failure(ctx, errRepository)
		}
		return nil
	})
	if err != nil {
		return store.TypedIndexWork{}, err
	}
	return work, nil
}

func ownsAttempt(a, initial store.TypedIndexAttemptRecord, work store.TypedIndexWork) bool {
	if !a.MatchesPlan(work) {
		return false
	}
	return a.Root == initial.Root && a.Request == initial.Request && a.Lease == initial.Lease && a.ChunkIdentity == initial.ChunkIdentity && a.Reason == "" && (a.Growth == nil || a.Growth.State == "held")
}

type typedMutation func(context.Context, pgx.Tx, typedBinding, *store.TypedIndexAttemptRecord) error

// Keep the lease, authority and active attempt locked through all writes,
// including the plan/intent and current/owner transitions.
func (s *Store) mutateTyped(ctx context.Context, c store.GenerationChunk, change typedMutation) error {
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		b, err := lockTypedLease(ctx, tx, c)
		if err != nil {
			return err
		}
		b.AttemptDigest = store.TypedAttemptDigest(c)
		if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
			return err
		}
		var raw []byte
		err = tx.QueryRow(ctx, `SELECT a.body FROM phebs.typed_index_attempt a JOIN phebs.typed_index_state s
 ON (a.repo,a.root,a.id)=(s.repo,s.root,s.attempt) WHERE a.repo=$1 AND a.root=$2 AND a.id=$3 FOR UPDATE OF a,s`, c.Repository, c.Generation, b.AttemptDigest).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return typedindex.Stale
		}
		if err != nil {
			return failure(ctx, errRepository)
		}
		a, err := store.DecodeTypedAttempt(c.Generation, b.AttemptDigest, string(raw))
		if err != nil {
			return err
		}
		if !ownsAttempt(a, store.NewTypedPreflight(c, b.Admission.Digest()), b.TypedIndexWork) {
			return typedindex.Stale
		}
		b.Stage, b.States, b.Growth, b.Custody = a.Stage, a.States, a.Growth, a.Custody
		if err := change(ctx, tx, b, &a); err != nil {
			return err
		}
		return saveAttempt(ctx, tx, c.Repository, b.AttemptDigest, raw, a)
	})
}

func saveAttempt(ctx context.Context, tx pgx.Tx, repo, id string, raw []byte, a store.TypedIndexAttemptRecord) error {
	body, err := a.Encode()
	if err != nil {
		return err
	}
	if body == string(raw) {
		return nil
	}
	if err := readaccounting.Charge(ctx, readaccounting.StoreWriteAttempt, 1); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE phebs.typed_index_attempt SET body=$5,held=$6
 WHERE repo=$1 AND root=$2 AND id=$3 AND body=$4`, repo, a.Root, id, raw, []byte(body), a.Growth != nil && a.Growth.State == "held")
	if err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "23505" && pg.ConstraintName == "typed_single_holder" {
			return typedindex.Capacity
		}
		return failure(ctx, errRepository)
	}
	if tag.RowsAffected() != 1 {
		return typedindex.Stale
	}
	return nil
}

func (s *Store) FailTypedIndex(ctx context.Context, c store.GenerationChunk, reason typedindex.Refusal) error {
	return s.mutateTyped(ctx, c, func(_ context.Context, _ pgx.Tx, _ typedBinding, a *store.TypedIndexAttemptRecord) error {
		next, err := a.Failed(reason)
		*a = next
		return err
	})
}

func (s *Store) AdvanceTypedIndex(ctx context.Context, c store.GenerationChunk, stage store.TypedIndexStage) error {
	return s.mutateTyped(ctx, c, func(_ context.Context, _ pgx.Tx, b typedBinding, a *store.TypedIndexAttemptRecord) error {
		next, err := a.Advanced(b.TypedIndexWork, stage)
		*a = next
		return err
	})
}

func (s *Store) SaveTypedIndexCustody(ctx context.Context, c store.GenerationChunk, expected string, next store.TypedIndexCustody) error {
	return s.mutateTyped(ctx, c, func(_ context.Context, _ pgx.Tx, b typedBinding, a *store.TypedIndexAttemptRecord) error {
		updated, err := a.WithCustody(b.TypedIndexWork, expected, next)
		*a = updated
		return err
	})
}

func (s *Store) CompleteTypedIndexCheck(ctx context.Context, c store.GenerationChunk, bundle typedindex.Bundle) (typedindex.CheckedSummary, error) {
	var summary typedindex.CheckedSummary
	err := s.mutateTyped(ctx, c, func(ctx context.Context, _ pgx.Tx, b typedBinding, a *store.TypedIndexAttemptRecord) error {
		proof, err := typedindex.CheckBundle(ctx, b.Admission, bundle)
		if err != nil {
			return err
		}
		summary = proof
		if a.Stage == store.TypedChecked && a.Check != nil && *a.Check == proof {
			return nil
		}
		if a.Stage != store.TypedValidation || a.Custody == nil || a.Custody.Revision != 2 {
			return typedindex.Stale
		}
		a.Stage, a.Check = store.TypedChecked, &proof
		a.States = [5]string{"complete", "complete", "complete", "complete", "not_requested"}
		return nil
	})
	if err != nil {
		return typedindex.CheckedSummary{}, err
	}
	return summary, nil
}
