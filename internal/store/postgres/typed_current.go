package postgres

import (
	"context"
	"errors"
	"math"

	"github.com/bmeddeb/phebs/internal/readaccounting"
	"github.com/bmeddeb/phebs/internal/reponame"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/typedindex"
	"github.com/jackc/pgx/v5"
)

const typedOwnerJoin = ` JOIN phebs.typed_index_request r ON (r.repo,r.root)=(a.repo,a.root)
 LEFT JOIN phebs.typed_index_plan p ON (p.repo,p.root)=(r.repo,r.root) `
const typedCurrentSQL = `SELECT ` + typedPlanFields + `,a.id,a.body,c.body FROM phebs.typed_index_current c
 JOIN phebs.typed_index_attempt a ON (a.repo,a.root,a.id)=(c.repo,c.root,c.attempt)` + typedOwnerJoin + `WHERE c.repo=$1`

type currentRow struct {
	typedPlanRow
	ID             string
	Owner, Current []byte
}

func (r currentRow) observe(ctx context.Context, repo, id string) (store.TypedIndexReplacement, typedindex.PublicationPointer, error) {
	var proof store.TypedIndexAttemptInspection
	if r.ID != "" {
		var err error
		proof, err = store.TypedPlanRecord(r.typedPlanRow).Inspect(ctx, repo, r.ID, string(r.Owner))
		if err != nil {
			return store.TypedIndexReplacement{}, typedindex.PublicationPointer{}, err
		}
	}
	return store.ObserveTypedCurrent(repo, id, string(r.Current), string(r.Owner), proof)
}

func lockedCurrent(ctx context.Context, tx pgx.Tx, repo, id string) (store.TypedIndexReplacement, typedindex.PublicationPointer, error) {
	var r currentRow
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return store.TypedIndexReplacement{}, typedindex.PublicationPointer{}, err
	}
	err := tx.QueryRow(ctx, typedCurrentSQL+" FOR UPDATE OF c,a", repo).Scan(&r.Root, &r.Epoch, &r.Body, &r.Plan, &r.Successor, &r.Execution, &r.ID, &r.Owner, &r.Current)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return store.TypedIndexReplacement{}, typedindex.PublicationPointer{}, failure(ctx, errRepository)
	}
	return r.observe(ctx, repo, id)
}

func (s *Store) ReadExpectedTypedIndexCurrent(ctx context.Context, c store.GenerationChunk) (store.TypedIndexReplacement, error) {
	var out store.TypedIndexReplacement
	err := s.mutateTyped(ctx, c, func(ctx context.Context, tx pgx.Tx, b typedBinding, _ *store.TypedIndexAttemptRecord) error {
		var err error
		out, _, err = lockedCurrent(ctx, tx, c.Repository, b.AttemptDigest)
		return err
	})
	if err != nil {
		return store.TypedIndexReplacement{}, err
	}
	return out, nil
}

func (s *Store) PublishTypedIndexReplacement(ctx context.Context, c store.GenerationChunk, expected store.TypedIndexReplacement, bundle typedindex.Bundle) (typedindex.PublicationPointer, error) {
	return s.publishTyped(ctx, c, typedindex.PublicationPointer{}, bundle, &expected)
}

func (s *Store) PublishTypedIndex(ctx context.Context, c store.GenerationChunk, expected typedindex.PublicationPointer, bundle typedindex.Bundle) (typedindex.PublicationPointer, error) {
	return s.publishTyped(ctx, c, expected, bundle, nil)
}

func (s *Store) publishTyped(ctx context.Context, c store.GenerationChunk, expected typedindex.PublicationPointer, bundle typedindex.Bundle, replacement *store.TypedIndexReplacement) (typedindex.PublicationPointer, error) {
	var next typedindex.PublicationPointer
	err := s.mutateTyped(ctx, c, func(ctx context.Context, tx pgx.Tx, b typedBinding, a *store.TypedIndexAttemptRecord) error {
		if b.Admission.Purpose() != typedindex.Publish {
			return typedindex.Invalid
		}
		if a.Stage != store.TypedPublication {
			return typedindex.Stale
		}
		observed, current, err := lockedCurrent(ctx, tx, c.Repository, b.AttemptDigest)
		if err != nil {
			return err
		}
		if replacement != nil {
			if !replacement.Matches(observed) {
				return typedindex.Stale
			}
			expected = current
		}
		if expected.Epoch >= math.MaxInt64 {
			return typedindex.Stale
		}
		next, err = typedindex.NextPublication(ctx, current, expected, b.Admission, bundle)
		if err != nil {
			return err
		}
		body, err := a.EncodeCurrent(b.AttemptDigest, next)
		if err != nil {
			return err
		}
		if err := readaccounting.Charge(ctx, readaccounting.StoreWriteAttempt, 1); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO phebs.typed_index_current(repo,root,attempt,body) VALUES($1,$2,$3,$4)
 ON CONFLICT(repo) DO UPDATE SET root=excluded.root,attempt=excluded.attempt,body=excluded.body`, c.Repository, c.Generation, b.AttemptDigest, []byte(body))
		if err != nil {
			return failure(ctx, errRepository)
		}
		a.Stage, a.States[4] = store.TypedComplete, "complete"
		return nil
	})
	if err != nil {
		return expected, err
	}
	return next, nil
}

func (s *Store) ReadTypedIndexIntent(ctx context.Context, repo string) (store.TypedIndexIntent, error) {
	// A selected repository must stay on the typed path even while its
	// source is unavailable. Only an absent intent allows legacy routing.
	if reponame.Validate(repo) != nil || len(repo) > 512 {
		return store.TypedIndexIntent{}, typedindex.Invalid
	}
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return store.TypedIndexIntent{}, err
	}
	rows, err := readRows(ctx, s, errRepository, "SELECT body FROM phebs.typed_index_intent WHERE repo=$1", pgx.RowTo[[]byte], repo)
	if err != nil {
		return store.TypedIndexIntent{}, err
	}
	if len(rows) == 0 {
		return store.TypedIndexIntent{}, store.ErrNotFound
	}
	intent, _, err := store.DecodeTypedIndexIntent(ctx, repo, string(rows[0]))
	return intent, err
}

// Select authority and the completed owner in one MVCC snapshot. A pending
// replacement may own the active lease while the last publication still serves.
func (s *Store) ReadTypedIndexCurrentCustody(ctx context.Context, repo string) (store.TypedIndexCurrentCustody, error) {
	var out store.TypedIndexCurrentCustody
	if reponame.Validate(repo) != nil || len(repo) > 512 {
		return out, typedindex.Invalid
	}
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return out, err
	}
	type snapshot struct {
		currentRow
		live typedRepo
	}
	rows, err := readRows(ctx, s, errRepository, `SELECT selected.*,l.incarnation,l.head,l.source_epoch,i.body FROM (`+typedCurrentSQL+`) selected
 JOIN phebs.repo l ON l.name=$1 AND NOT l.deleting JOIN phebs.typed_index_intent i ON i.repo=l.name`, func(row pgx.CollectableRow) (snapshot, error) {
		var r snapshot
		err := row.Scan(&r.Root, &r.Epoch, &r.Body, &r.Plan, &r.Successor, &r.Execution, &r.ID, &r.Owner, &r.Current, &r.live.Incarnation, &r.live.Head, &r.live.Epoch, &r.live.Body)
		return r, err
	}, repo)
	if err != nil {
		return out, err
	}
	if len(rows) == 0 {
		return out, store.ErrNotFound
	}
	r := rows[0]
	intent, profile, err := store.DecodeTypedIndexIntent(ctx, repo, string(r.live.Body))
	if err != nil {
		return out, err
	}
	if intent.RestoreRequired {
		return out, store.ErrNotFound
	}
	source, err := r.live.source(repo)
	if err != nil {
		return out, err
	}
	_, pointer, err := r.observe(ctx, repo, "")
	if err != nil {
		return out, err
	}
	b, err := r.bind(ctx, typedAuthority{source: source, epoch: r.live.Epoch, intent: intent, profile: profile})
	if err != nil {
		return out, err
	}
	a, err := store.DecodeTypedAttempt(r.Root, r.ID, string(r.Owner))
	if err != nil || a.Custody == nil || a.Request != b.Admission.Digest() {
		return out, typedindex.Invalid
	}
	return store.TypedIndexCurrentCustody{Parent: b.Parent, Admission: b.Admission, Pointer: pointer, PlanningDigest: r.Root, AttemptDigest: r.ID, ChunkIdentity: a.ChunkIdentity, LeaseDigest: a.Lease, Custody: *a.Custody}, nil
}

func (s *Store) ResolveTypedIndexCurrentCustody(ctx context.Context, repo string) (store.TypedIndexCurrentCustody, error) {
	return s.ReadTypedIndexCurrentCustody(ctx, repo)
}
func (s *Store) ResolveTypedIndexCurrent(ctx context.Context, repo string) (typedindex.PublicationPointer, error) {
	r, err := s.ReadTypedIndexCurrentCustody(ctx, repo)
	return r.Pointer, err
}

func (s *Store) InspectTypedIndexAttempt(ctx context.Context, id string) (store.TypedIndexAttemptInspection, error) {
	var out store.TypedIndexAttemptInspection
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return out, err
	}
	type record struct {
		typedPlanRow
		Repo  string
		Owner []byte
	}
	rows, err := readRows(ctx, s, errRepository, `SELECT `+typedPlanFields+`,a.repo,a.body FROM phebs.typed_index_attempt a`+typedOwnerJoin+`WHERE a.id=$1`, func(row pgx.CollectableRow) (record, error) {
		var r record
		err := row.Scan(&r.Root, &r.Epoch, &r.Body, &r.Plan, &r.Successor, &r.Execution, &r.Repo, &r.Owner)
		return r, err
	}, id)
	if err != nil {
		return out, err
	}
	if len(rows) == 0 {
		return out, store.ErrNotFound
	}
	r := rows[0]
	return store.TypedPlanRecord(r.typedPlanRow).Inspect(ctx, r.Repo, id, string(r.Owner))
}
