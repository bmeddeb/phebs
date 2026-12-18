package postgres

import (
	"context"
	"errors"
	"strings"

	"github.com/bmeddeb/phebs/internal/readaccounting"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/typedindex"
	"github.com/jackc/pgx/v5"
)

func (s *Store) AcquireTypedIndexGrowth(ctx context.Context, c store.GenerationChunk, spec store.TypedIndexGrowthSpec) (store.TypedIndexGrowth, error) {
	return s.acquireGrowth(ctx, c, spec, nil)
}
func (s *Store) acquireGrowth(ctx context.Context, c store.GenerationChunk, spec store.TypedIndexGrowthSpec, expected *store.TypedIndexDisposition) (store.TypedIndexGrowth, error) {
	var g store.TypedIndexGrowth
	err := s.mutateTyped(ctx, c, func(ctx context.Context, tx pgx.Tx, b typedBinding, a *store.TypedIndexAttemptRecord) error {
		if expected != nil {
			now, err := typedDisposition(ctx, tx, c, b)
			if err != nil {
				return err
			}
			if !expected.MatchesFresh(now) {
				return typedindex.Stale
			}
		}
		if a.Growth != nil {
			if a.Growth.Spec != spec {
				return typedindex.Stale
			}
			g = *a.Growth
			return nil
		}
		if a.Stage != store.TypedPreflight || a.Custody != nil {
			return typedindex.Unprepared
		}
		// PostgreSQL keys chunks by identity. The portable chunk ID field only accepts alphanumerics.
		g = store.TypedIndexGrowth{PlanningDigest: b.RootDigest, AttemptDigest: b.AttemptDigest, ChunkID: strings.TrimPrefix(c.Identity, "sha256:"), ChunkIdentity: c.Identity, LeaseDigest: a.Lease, State: "held", Spec: spec}
		a.Growth = &g
		return nil
	})
	if err != nil {
		return store.TypedIndexGrowth{}, err
	}
	return g, nil
}

type typedHolder struct {
	Repo, Root, ID string
	Body           []byte
}

func (s *Store) holder(ctx context.Context) (typedHolder, store.TypedIndexAttemptRecord, error) {
	var r typedHolder
	var a store.TypedIndexAttemptRecord
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return r, a, err
	}
	rows, err := readRows(ctx, s, errRepository, `SELECT repo,root,id,body FROM phebs.typed_index_attempt WHERE held LIMIT 2`, pgx.RowToStructByPos[typedHolder])
	if err != nil {
		return r, a, err
	}
	if len(rows) == 0 {
		return r, a, store.ErrNotFound
	}
	if len(rows) != 1 {
		return r, a, typedindex.Invalid
	}
	r = rows[0]
	a, err = store.DecodeTypedAttempt(r.Root, r.ID, string(r.Body))
	if err != nil || a.Growth == nil || a.Growth.State != "held" || a.Growth.ChunkID != strings.TrimPrefix(a.ChunkIdentity, "sha256:") {
		return r, a, typedindex.Invalid
	}
	return r, a, nil
}

func (s *Store) GetTypedIndexGrowth(ctx context.Context) (store.TypedIndexGrowth, error) {
	_, a, err := s.holder(ctx)
	if err != nil {
		return store.TypedIndexGrowth{}, err
	}
	return *a.Growth, nil
}

func (s *Store) InspectTypedIndexGrowthRelease(ctx context.Context, id string) (store.TypedIndexGrowthRelease, error) {
	return s.growthRelease(ctx, id, nil)
}

func (s *Store) ReleaseTypedIndexGrowth(ctx context.Context, expected store.TypedIndexGrowthRelease) error {
	_, err := s.growthRelease(ctx, expected.AttemptDigest(), &expected)
	return err
}

// Re-observe under the scheduler locks even for obsolete or deleted roots.
// Settlement is necessary, but the controller must also join native writers.
func (s *Store) growthRelease(ctx context.Context, id string, expected *store.TypedIndexGrowthRelease) (store.TypedIndexGrowthRelease, error) {
	var out store.TypedIndexGrowthRelease
	r, a, err := s.holder(ctx)
	if err != nil {
		return out, err
	}
	if r.ID != id {
		return out, typedindex.Stale
	}
	err = s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		charge := func() error { return readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1) }
		if err := charge(); err != nil {
			return err
		}
		if err := lockGenerationRepo(ctx, tx, r.Repo); err != nil {
			return err
		}
		var current bool
		var maxAttempts int
		var receipt string
		if err := charge(); err != nil {
			return err
		}
		chunk, err := scanChunk(tx.QueryRow(ctx, lockedChunk, a.ChunkIdentity, r.Repo), &current, &maxAttempts, &receipt)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err := charge(); err != nil {
			return err
		}
		var one int
		err = tx.QueryRow(ctx, `SELECT 1 FROM phebs.typed_index_attempt WHERE id=$1 AND body=$2 AND held FOR UPDATE`, id, r.Body).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return typedindex.Stale
		}
		if err != nil {
			return failure(ctx, errRepository)
		}
		out, err = store.ObserveTypedGrowthRelease(r.Repo, r.Root, id, string(r.Body), chunk)
		if err != nil || expected == nil {
			return err
		}
		if !expected.Matches(out) {
			return typedindex.Stale
		}
		a.Growth.State = "released"
		return saveAttempt(ctx, tx, r.Repo, id, r.Body, a)
	})
	if err != nil {
		return store.TypedIndexGrowthRelease{}, err
	}
	return out, nil
}

func (s *Store) InspectTypedIndexDisposition(ctx context.Context, c store.GenerationChunk) (store.TypedIndexDisposition, error) {
	var out store.TypedIndexDisposition
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		b, err := lockTypedLease(ctx, tx, c)
		if err != nil {
			return err
		}
		b.AttemptDigest = store.TypedAttemptDigest(c)
		out, err = typedDisposition(ctx, tx, c, b)
		return err
	})
	if err != nil {
		return store.TypedIndexDisposition{}, err
	}
	return out, nil
}

func typedDisposition(ctx context.Context, tx pgx.Tx, c store.GenerationChunk, b typedBinding) (store.TypedIndexDisposition, error) {
	var empty store.TypedIndexDisposition
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return empty, err
	}
	rows, err := tx.Query(ctx, `SELECT id,body,held FROM phebs.typed_index_attempt
 WHERE repo=$1 AND root=$2 ORDER BY id LIMIT $3 FOR UPDATE`, c.Repository, c.Generation, store.MaxTypedIndexAttemptsPerRoot+1)
	if err != nil {
		return empty, failure(ctx, errRepository)
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.TypedIndexControl, error) {
		var id string
		var raw []byte
		var held bool
		err := row.Scan(&id, &raw, &held)
		return attemptControl(c.Repository, c.Generation, id, raw, held), err
	})
	if err != nil {
		return empty, failure(ctx, errRepository)
	}
	history, err := store.ObserveTypedHistory(ctx, c, b.TypedIndexWork, records)
	if err != nil {
		return empty, err
	}
	current, _, err := lockedCurrent(ctx, tx, c.Repository, b.AttemptDigest)
	if err != nil {
		return empty, err
	}
	return history.WithCurrent(current, b.TypedIndexWork)
}

func (s *Store) AcquireFreshTypedIndexGrowth(ctx context.Context, c store.GenerationChunk, spec store.TypedIndexGrowthSpec, d store.TypedIndexDisposition) (store.TypedIndexGrowth, error) {
	return s.acquireGrowth(ctx, c, spec, &d)
}
