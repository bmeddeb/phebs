package postgres

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

const queueSchema = `
CREATE TABLE phebs.job(
 kind text COLLATE "C" NOT NULL CHECK(kind IN ('indexing_job','connection_sync_job',
 'repo_fetch_job','candidate_manifest_job','extraction_job','resolver_catalog_job',
 'caller_leaf_job','typed_index_job')),
 id text COLLATE "C" DEFAULT replace(uuidv7()::text,'-',''),
 target text COLLATE "C" NOT NULL,
 status text NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','claimed','running','failed','done','canceled')),
 attempts integer NOT NULL DEFAULT 0 CHECK(attempts>=0), error text NOT NULL DEFAULT '',
 created_at bigint[] NOT NULL, not_before bigint[], claimed_at bigint[], heartbeat_at bigint[], finished_at bigint[],
 claimed_by text NOT NULL DEFAULT '', lease text NOT NULL DEFAULT '', recovery text NOT NULL DEFAULT '',
 force boolean NOT NULL DEFAULT false,
 PRIMARY KEY(kind,id), CHECK ((status IN ('claimed','running'))=(lease<>''))
);
CREATE UNIQUE INDEX pending_target ON phebs.job(kind,target) WHERE status='pending';
CREATE INDEX ready_job ON phebs.job(kind,created_at,id) WHERE status='pending';
CREATE INDEX active_job ON phebs.job(kind,heartbeat_at,id) WHERE status IN ('claimed','running');
GRANT SELECT,INSERT,UPDATE ON phebs.job TO phebs_runtime`

var errJob = errors.New("postgresql job operation failed")

const jobFields = `j.kind,j.id,j.target,j.status,j.attempts,j.error,j.created_at,j.not_before,
 j.claimed_by,j.claimed_at,j.heartbeat_at,j.finished_at,j.force,j.lease`

func scanJob(row pgx.Row, extra ...any) (*store.Job, error) {
	var j store.Job
	var times [5][]int64
	dest := []any{&j.Kind, &j.ID, &j.Target, &j.Status, &j.Attempts, &j.Error, &times[0], &times[1],
		&j.ClaimedBy, &times[2], &times[3], &times[4], &j.Force, &j.LeaseToken}
	err := row.Scan(append(dest, extra...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, errJob
	}
	j.ID = string(j.Kind) + ":" + j.ID
	var created *time.Time
	for i, val := range []**time.Time{&created, &j.NotBefore, &j.ClaimedAt, &j.HeartbeatAt, &j.FinishedAt} {
		if *val, err = fromInstant(times[i]); err != nil {
			return nil, errJob
		}
	}
	if created == nil {
		return nil, errJob
	}
	j.CreatedAt = *created
	return &j, nil
}

func (s *Store) CreateJob(ctx context.Context, kind store.JobKind, target string) (*store.Job, error) {
	return s.enqueue(ctx, kind, target, false, false)
}

func (s *Store) EnqueuePending(ctx context.Context, kind store.JobKind, target string, force bool) (*store.Job, error) {
	return s.enqueue(ctx, kind, target, force, true)
}

const insertJob = `INSERT INTO phebs.job AS j (kind,target,force,created_at)
 VALUES ($1,$2,$3,$4)`
const mergePending = ` ON CONFLICT(kind,target) WHERE status='pending'
 DO UPDATE SET force=j.force OR excluded.force,not_before=NULL,recovery=''`

func (s *Store) enqueue(ctx context.Context, kind store.JobKind, target string, force, merge bool) (*store.Job, error) {
	var job *store.Job
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		job, err = enqueueTx(ctx, tx, kind, target, force, merge)
		return err
	})
	if err != nil {
		return nil, err
	}
	return job, nil
}

// Publication and its downstream jobs must share the same commit.
func enqueueTx(ctx context.Context, tx pgx.Tx, kind store.JobKind, target string, force, merge bool) (*store.Job, error) {
	sql := insertJob
	if merge {
		sql += mergePending
	}
	if err := lockTarget(ctx, tx, kind, target); err != nil {
		return nil, err
	}
	now := queueNow(ctx)
	job, err := scanJob(tx.QueryRow(ctx, sql+" RETURNING "+jobFields, kind, target, force, instant(&now)))
	if err != nil {
		return nil, err
	}
	return job, project(ctx, tx, job)
}

const readyCandidate = `SELECT id FROM phebs.job WHERE kind=$1 AND status='pending'
 AND (not_before IS NULL OR not_before<=$2)
 ORDER BY created_at,id LIMIT 1 FOR UPDATE SKIP LOCKED`

const claimSQL = `WITH candidate AS (` + readyCandidate + `)
 UPDATE phebs.job j SET status='claimed',claimed_at=$2,heartbeat_at=$2,
 claimed_by=$3,lease=replace(gen_random_uuid()::text,'-',''),recovery=''
 FROM candidate WHERE j.kind=$1 AND j.id=candidate.id RETURNING ` + jobFields

func (s *Store) ClaimJob(ctx context.Context, kind store.JobKind, who string) (*store.Job, error) {
	if who == "" {
		return nil, errJob
	}
	var job *store.Job
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		now := queueNow(ctx)
		var err error
		job, err = scanJob(tx.QueryRow(ctx, claimSQL, kind, instant(&now), who))
		return err
	})
	if err != nil {
		return nil, err
	}
	return job, nil
}

// ObsoletePendingSyncs returns one bounded page of pending targets left
// by interrupted reconfiguration. The startup caller cancels before repeating.
func (s *Store) ObsoletePendingSyncs(ctx context.Context, keep []string) ([]string, error) {
	return readRows(ctx, s, errJob, `SELECT target FROM phebs.job WHERE kind=$1 AND status='pending'
 AND NOT (target=ANY(COALESCE($2::text[],'{}'))) LIMIT 128`, pgx.RowTo[string], store.JobSync, keep)
}

func (s *Store) CancelPendingJobs(ctx context.Context, kind store.JobKind, target string) (int, error) {
	n := 0
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		now := queueNow(ctx)
		tag, err := tx.Exec(ctx, `UPDATE phebs.job SET status='canceled',error=$4,
   finished_at=$3,not_before=NULL WHERE kind=$1 AND target=$2 AND status='pending'`, kind, target, instant(&now), store.PendingCancellationReason(kind))
		if err != nil {
			return failure(ctx, errJob)
		}
		n = int(tag.RowsAffected())
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

func jobKey(job store.Job) (string, error) {
	id, ok := strings.CutPrefix(job.ID, string(job.Kind)+":")
	if !ok || id == "" || job.ClaimedBy == "" || job.LeaseToken == "" {
		return "", store.ErrLeaseLost
	}
	return id, nil
}

const leased = `kind=$1 AND id=$2 AND claimed_by=$3 AND lease=$4 AND target=$5`

func (s *Store) SetJobStatus(ctx context.Context, j store.Job, status store.JobStatus, msg string) error {
	id, err := jobKey(j)
	if err != nil {
		return err
	}
	from := store.StatusRunning
	switch status {
	case store.StatusRunning:
		from = store.StatusClaimed
	case store.StatusFailed, store.StatusDone:
	default:
		return errJob
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		now := queueNow(ctx)
		tag, err := tx.Exec(ctx, `UPDATE phebs.job SET status=$6,error=$7,
   finished_at=CASE WHEN $6='running' THEN NULL ELSE $8::bigint[] END,
   lease=CASE WHEN $6='running' THEN lease ELSE '' END
   WHERE `+leased+` AND status=$9`, j.Kind, id, j.ClaimedBy, j.LeaseToken, j.Target, status, msg, instant(&now), from)
		if err != nil {
			return failure(ctx, errJob)
		}
		if tag.RowsAffected() != 1 {
			return store.ErrLeaseLost
		}
		return nil
	})
}
