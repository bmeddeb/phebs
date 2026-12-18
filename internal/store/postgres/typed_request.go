package postgres

import (
	"context"
	"errors"
	"strings"

	"github.com/bmeddeb/phebs/internal/readaccounting"
	"github.com/bmeddeb/phebs/internal/reponame"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/typedindex"
	"github.com/jackc/pgx/v5"
)

// Retain old roots and attempts across deletion for custody and quota checks.
// Only the current pointer follows the repository incarnation.
const typedRequestSchema = `
CREATE TABLE phebs.typed_index_request (
 repo text COLLATE "C" NOT NULL, root text NOT NULL,
 source_epoch bigint NOT NULL CHECK(source_epoch>0),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 8192),
 job_id text NOT NULL, PRIMARY KEY(repo,root)
);
CREATE TABLE phebs.typed_index_attempt (
 repo text COLLATE "C" NOT NULL, root text NOT NULL, id text NOT NULL,
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 4096),
 PRIMARY KEY(repo,root,id),
 FOREIGN KEY(repo,root) REFERENCES phebs.typed_index_request(repo,root)
);
CREATE TABLE phebs.typed_index_state (
 repo text COLLATE "C" PRIMARY KEY REFERENCES phebs.repo(name) ON DELETE CASCADE,
 root text NOT NULL, attempt text NOT NULL,
 FOREIGN KEY(repo,root,attempt) REFERENCES phebs.typed_index_attempt(repo,root,id)
);
GRANT SELECT,INSERT ON phebs.typed_index_request TO phebs_runtime;
GRANT SELECT,INSERT,UPDATE ON phebs.typed_index_attempt,phebs.typed_index_state TO phebs_runtime;
`

type typedRoot struct {
	Root  string
	Epoch int64
	Body  []byte
}

func (r typedRoot) admit(ctx context.Context, a typedAuthority) (typedindex.Admission, error) {
	if a.intent.Canceled || a.intent.RestoreRequired || a.intent.Desired == "" {
		return typedindex.Admission{}, typedindex.Canceled
	}
	if r.Root != a.intent.Desired || r.Epoch != a.epoch {
		return typedindex.Admission{}, typedindex.Stale
	}
	if _, err := store.DecodeTypedPlanningRequest(a.source.Repository, r.Root, string(r.Body), r.Epoch); err != nil {
		return typedindex.Admission{}, err
	}
	admission, _, err := a.intent.AdmitPlanningRequest(ctx, a.source, a.profile, r.Body)
	if err != nil {
		return typedindex.Admission{}, err
	}
	if admission.Digest() != r.Root {
		return typedindex.Admission{}, typedindex.Stale
	}
	return admission, nil
}

// The caller holds the repo lock across the bounded census and insert. A
// replay at capacity succeeds only if the exact request is still desired.
func admitTypedRoot(ctx context.Context, tx pgx.Tx, a typedAuthority, root, canonical string) (bool, error) {
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return false, err
	}
	repo := a.source.Repository
	rows, err := tx.Query(ctx, `SELECT root,source_epoch,body FROM phebs.typed_index_request WHERE repo=$1 LIMIT $2`, repo, store.MaxTypedIndexRootsPerRepository+1)
	if err != nil {
		return false, failure(ctx, errRepository)
	}
	roots, err := pgx.CollectRows(rows, pgx.RowToStructByPos[typedRoot])
	if err != nil {
		return false, failure(ctx, errRepository)
	}
	if len(roots) > store.MaxTypedIndexRootsPerRepository {
		return false, typedindex.Capacity
	}
	exists := false
	for _, r := range roots {
		if _, err := store.DecodeTypedPlanningRequest(repo, r.Root, string(r.Body), r.Epoch); err != nil {
			return false, err
		}
		if r.Root == root {
			if r.Epoch != a.epoch || string(r.Body) != canonical {
				return false, typedindex.Invalid
			}
			exists = true
		}
	}
	if exists {
		if a.intent.Canceled {
			return false, typedindex.Canceled
		}
		if a.intent.Desired != root {
			return false, typedindex.Stale
		}
		return false, nil
	}
	if len(roots) == store.MaxTypedIndexRootsPerRepository {
		return false, typedindex.Capacity
	}
	return true, nil
}

func (s *Store) EnqueueTypedIndex(ctx context.Context, repo string, raw []byte) (store.TypedIndexStatus, error) {
	if len(raw) > typedindex.MaxRequestBytes {
		return store.TypedIndexStatus{}, typedindex.Invalid
	}
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		a, err := lockTypedAuthority(ctx, tx, repo)
		if err != nil {
			return err
		}
		admission, canonical, err := a.intent.AdmitPlanningRequest(ctx, a.source, a.profile, raw)
		if err != nil {
			return err
		}
		root := admission.Digest()
		fresh, err := admitTypedRoot(ctx, tx, a, root, canonical)
		if err != nil || !fresh {
			return err
		}
		body, err := a.intent.EncodeDesired(root)
		if err != nil {
			return err
		}
		if err := readaccounting.Charge(ctx, readaccounting.StoreWriteAttempt, 1); err != nil {
			return err
		}
		// The coordinator follows the current desire. Coalesce replacements
		// without clearing the pending job's retry delay or recovery marker.
		if err := lockTarget(ctx, tx, store.JobTypedIndex, repo); err != nil {
			return err
		}
		job, err := successorTx(ctx, tx, &store.Job{Kind: store.JobTypedIndex, Target: repo}, false)
		if err != nil {
			return err
		}
		if err := readaccounting.Charge(ctx, readaccounting.StoreWriteAttempt, 1); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO phebs.typed_index_request(repo,root,source_epoch,body,job_id)
 VALUES($1,$2,$3,$4,$5)`, repo, root, a.epoch, []byte(canonical), strings.TrimPrefix(job.ID, string(store.JobTypedIndex)+":"))
		if err != nil {
			return failure(ctx, errRepository)
		}
		return saveTypedIntent(ctx, tx, repo, body)
	})
	if err != nil {
		return store.TypedIndexStatus{}, err
	}
	return s.GetTypedIndexStatus(ctx, repo)
}

const typedRootSQL = `SELECT root,source_epoch,body FROM phebs.typed_index_request WHERE repo=$1 AND root=$2`

func (s *Store) TypedIndexSchedule(ctx context.Context, repo string) (store.GenerationScheduleSpec, error) {
	r, err := s.readTypedRepo(ctx, repo, true)
	if err != nil {
		return store.GenerationScheduleSpec{}, err
	}
	source, err := r.source(repo)
	if err != nil {
		return store.GenerationScheduleSpec{}, err
	}
	if r.Body == nil {
		return store.GenerationScheduleSpec{}, typedindex.Canceled
	}
	intent, profile, err := store.DecodeTypedIndexIntent(ctx, repo, string(r.Body))
	if err != nil {
		return store.GenerationScheduleSpec{}, err
	}
	if intent.Canceled || intent.RestoreRequired || intent.Desired == "" {
		return store.GenerationScheduleSpec{}, typedindex.Canceled
	}
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return store.GenerationScheduleSpec{}, err
	}
	roots, err := readRows(ctx, s, errRepository, typedRootSQL, pgx.RowToStructByPos[typedRoot], repo, intent.Desired)
	if err != nil {
		return store.GenerationScheduleSpec{}, err
	}
	if len(roots) != 1 {
		return store.GenerationScheduleSpec{}, typedindex.Invalid
	}
	if _, err := roots[0].admit(ctx, typedAuthority{source: source, epoch: r.Epoch, intent: intent, profile: profile}); err != nil {
		return store.GenerationScheduleSpec{}, err
	}
	return store.TypedIndexScheduleSpec(repo, intent.Desired), nil
}

// Lock in the scheduler's order (generation_repo, then repo) before calling.
// Re-admit the persisted request under the source and operator epoch locks.
func lockedTypedRoot(ctx context.Context, tx pgx.Tx, repo string) (typedindex.Admission, error) {
	a, err := lockTypedAuthority(ctx, tx, repo)
	if err != nil {
		return typedindex.Admission{}, err
	}
	if a.intent.Canceled || a.intent.RestoreRequired || a.intent.Desired == "" {
		return typedindex.Admission{}, typedindex.Canceled
	}
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return typedindex.Admission{}, err
	}
	var r typedRoot
	err = tx.QueryRow(ctx, typedRootSQL, repo, a.intent.Desired).Scan(&r.Root, &r.Epoch, &r.Body)
	if errors.Is(err, pgx.ErrNoRows) {
		return typedindex.Admission{}, typedindex.Invalid
	}
	if err != nil {
		return typedindex.Admission{}, failure(ctx, errRepository)
	}
	return r.admit(ctx, a)
}

func (s *Store) GetTypedIndexStatus(ctx context.Context, repo string) (store.TypedIndexStatus, error) {
	var out store.TypedIndexStatus
	if reponame.Validate(repo) != nil || len(repo) > 512 {
		return out, typedindex.Invalid
	}
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return out, err
	}
	type statusRow struct {
		Incarnation, Head string
		Epoch             int64
		Intent            []byte
		Root, Attempt     string
		Body              []byte
	}
	rows, err := readRows(ctx, s, errRepository, `SELECT r.incarnation,r.head,r.source_epoch,i.body,
 COALESCE(s.root,''),COALESCE(s.attempt,''),a.body FROM phebs.repo r
 LEFT JOIN phebs.typed_index_intent i ON i.repo=r.name
 LEFT JOIN phebs.typed_index_state s ON s.repo=r.name
 LEFT JOIN phebs.typed_index_attempt a ON (a.repo,a.root,a.id)=(s.repo,s.root,s.attempt)
 WHERE r.name=$1 AND NOT r.deleting`, pgx.RowToStructByPos[statusRow], repo)
	if err != nil {
		return out, err
	}
	if len(rows) != 1 {
		return out, store.ErrNotFound
	}
	r := rows[0]
	if _, err := store.TypedSourceForRepo(repo, r.Incarnation, r.Head, r.Epoch); err != nil {
		return out, err
	}
	if r.Intent != nil {
		intent, _, err := store.DecodeTypedIndexIntent(ctx, repo, string(r.Intent))
		if err != nil {
			return out, err
		}
		out.Desired, out.Canceled, out.RestoreRequired = intent.Desired, intent.Canceled, intent.RestoreRequired
	}
	if r.Attempt != "" {
		a, err := store.DecodeTypedAttempt(r.Root, r.Attempt, string(r.Body))
		if err != nil {
			return out, err
		}
		if a.Request == out.Desired {
			out.Stage, out.States, out.Reason = a.Stage, a.States, a.Reason
		}
	}
	return out, nil
}
