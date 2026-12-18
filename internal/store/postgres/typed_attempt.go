package postgres

import (
	"context"
	"errors"

	"github.com/bmeddeb/phebs/internal/readaccounting"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/typedindex"
	"github.com/jackc/pgx/v5"
)

// The generation token lock serializes claim, settlement and stale reaping.
// A worker name is reusable. Match the persisted lease and chunk as well.
func lockTypedLease(ctx context.Context, tx pgx.Tx, c store.GenerationChunk) (typedindex.Admission, error) {
	var empty typedindex.Admission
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
	if parent.Digest() != c.Generation {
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
		work = store.TypedIndexWork{RootDigest: c.Generation, AttemptDigest: id, Admission: parent, Parent: parent}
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
		initial := store.NewTypedPreflight(c, parent.Digest())
		work.Stage, work.States = initial.Stage, initial.States
		replay := false
		for _, record := range records {
			attempt, err := store.DecodeTypedAttempt(c.Generation, record.ID, string(record.Body))
			if err != nil {
				return err
			}
			if record.ID == id {
				if active != id || attempt != initial {
					return typedindex.Stale
				}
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

func (s *Store) FailTypedIndex(ctx context.Context, c store.GenerationChunk, reason typedindex.Refusal) error {
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		parent, err := lockTypedLease(ctx, tx, c)
		if err != nil {
			return err
		}
		id := store.TypedAttemptDigest(c)
		before := store.NewTypedPreflight(c, parent.Digest())
		after, err := before.Failed(reason)
		if err != nil {
			return err
		}
		oldBody, err := before.Encode()
		if err != nil {
			return err
		}
		body, err := after.Encode()
		if err != nil {
			return err
		}
		if err := readaccounting.Charge(ctx, readaccounting.StoreWriteAttempt, 1); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE phebs.typed_index_attempt a SET body=$5 FROM phebs.typed_index_state s
 WHERE (a.repo,a.root,a.id)=(s.repo,s.root,s.attempt) AND a.repo=$1 AND a.root=$2 AND a.id=$3 AND a.body=$4`,
			c.Repository, c.Generation, id, []byte(oldBody), []byte(body))
		if err != nil {
			return failure(ctx, errRepository)
		}
		if tag.RowsAffected() != 1 {
			return typedindex.Stale
		}
		return nil
	})
}
