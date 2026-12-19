package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

var _ store.Store = (*Store)(nil)

// Serialize writers which can create a pending row, even if none exists.
// Claim only locks an existing row and never waits on this key.
func lockTarget(ctx context.Context, tx pgx.Tx, kind store.JobKind, target string) error {
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(81,hashtext($1))", string(kind)+":"+target)
	if err != nil {
		return failure(ctx, errJob)
	}
	return nil
}

func (s *Store) HeartbeatJob(ctx context.Context, j store.Job) error {
	id, err := jobKey(j)
	if err != nil {
		return err
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		now := queueNow(ctx)
		tag, err := tx.Exec(ctx, "UPDATE phebs.job SET heartbeat_at=$6 WHERE "+leased+" AND status='running'", j.Kind, id, j.ClaimedBy, j.LeaseToken, j.Target, instant(&now))
		if err != nil {
			return failure(ctx, errJob)
		}
		if tag.RowsAffected() != 1 {
			return store.ErrLeaseLost
		}
		return nil
	})
}

func lockLease(ctx context.Context, tx pgx.Tx, j store.Job, running bool) (*store.Job, error) {
	id, err := jobKey(j)
	if err != nil {
		return nil, err
	}
	current, err := scanJob(tx.QueryRow(ctx, "SELECT "+jobFields+" FROM phebs.job j WHERE "+leased+
		" AND (status='running' OR (status='claimed' AND NOT $6)) FOR UPDATE", j.Kind, id, j.ClaimedBy, j.LeaseToken, j.Target, running))
	if errors.Is(err, store.ErrNotFound) {
		return nil, store.ErrLeaseLost
	}
	return current, err
}

// Always take the target key before an active row, then lock its successor.
func (s *Store) transition(ctx context.Context, j store.Job, running bool, fn func(context.Context, pgx.Tx, *store.Job) error) error {
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockTarget(ctx, tx, j.Kind, j.Target); err != nil {
			return err
		}
		current, err := lockLease(ctx, tx, j, running)
		if err != nil {
			return err
		}
		return fn(ctx, tx, current)
	})
}

func successorTx(ctx context.Context, tx pgx.Tx, current *store.Job, force bool) (*store.Job, error) {
	now := queueNow(ctx)
	next, err := scanJob(tx.QueryRow(ctx, `INSERT INTO phebs.job AS j(kind,target,force,created_at,recovery)
   VALUES($1,$2,$3,$4,$5) ON CONFLICT(kind,target) WHERE status='pending'
   DO UPDATE SET force=j.force OR excluded.force RETURNING `+jobFields,
		current.Kind, current.Target, force, instant(&now), current.LeaseToken))
	if err != nil {
		return nil, err
	}
	return next, project(ctx, tx, next)
}

func (s *Store) EnsureJobSuccessor(ctx context.Context, j store.Job, force bool) (*store.Job, error) {
	var next *store.Job
	err := s.transition(ctx, j, true, func(ctx context.Context, tx pgx.Tx, current *store.Job) error {
		var err error
		next, err = successorTx(ctx, tx, current, force)
		return err
	})
	if err != nil {
		return nil, store.WithSuccessorRetry(err)
	}
	return next, nil
}

func (s *Store) FailJobWithSuccessor(ctx context.Context, j store.Job, msg string) error {
	return s.transition(ctx, j, true, func(ctx context.Context, tx pgx.Tx, current *store.Job) error {
		now := queueNow(ctx)
		attempts := j.Attempts + 1
		tag, err := tx.Exec(ctx, `UPDATE phebs.job SET status='failed',attempts=$4,error=$5,finished_at=$6,not_before=NULL
   WHERE kind=$1 AND target=$2 AND status='pending' AND recovery=$3`, j.Kind, j.Target, j.LeaseToken, attempts, msg, instant(&now))
		if err != nil {
			return failure(ctx, errJob)
		}
		state := store.StatusFailed
		if tag.RowsAffected() == 1 {
			state = store.StatusCanceled
			attempts = current.Attempts
			msg = "attempts exhausted by pending successor: " + msg
		}
		return finish(ctx, tx, current, state, msg, attempts)
	})
}

func finish(ctx context.Context, tx pgx.Tx, j *store.Job, state store.JobStatus, msg string, attempts int) error {
	id, err := jobKey(*j)
	if err != nil {
		return err
	}
	now := queueNow(ctx)
	_, err = tx.Exec(ctx, `UPDATE phebs.job SET status=$3,error=$4,attempts=$5,finished_at=$6,lease='',not_before=NULL
   WHERE kind=$1 AND id=$2`, j.Kind, id, state, msg, attempts, instant(&now))
	if err != nil {
		return failure(ctx, errJob)
	}
	return nil
}

type pendingReturn struct {
	message     string
	retry       bool
	delay       time.Duration
	gate        time.Time
	cutoff      *time.Time
	maxAttempts int
}

func (s *Store) RequeueJob(ctx context.Context, j store.Job, msg string, at time.Time) error {
	return s.returnJob(ctx, j, &pendingReturn{message: msg, retry: true, gate: at})
}
func (s *Store) ReleaseJob(ctx context.Context, j store.Job, msg string) error {
	return s.returnJob(ctx, j, &pendingReturn{message: msg})
}
func (s *Store) DeferJob(ctx context.Context, j store.Job, msg string, delay time.Duration) (time.Time, error) {
	if delay <= 0 {
		return time.Time{}, store.ErrLeaseLost
	}
	p := &pendingReturn{message: msg, delay: delay}
	if err := s.returnJob(ctx, j, p); err != nil {
		return time.Time{}, err
	}
	return p.gate, nil
}

func (s *Store) returnJob(ctx context.Context, j store.Job, p *pendingReturn) error {
	return s.transition(ctx, j, false, func(ctx context.Context, tx pgx.Tx, current *store.Job) error {
		now := queueNow(ctx).UTC()
		if p.cutoff != nil {
			if current.HeartbeatAt == nil || j.HeartbeatAt == nil || !current.HeartbeatAt.Equal(*j.HeartbeatAt) || !current.HeartbeatAt.Before(*p.cutoff) {
				return store.ErrLeaseLost
			}
			if current.Attempts+1 >= p.maxAttempts {
				return finish(ctx, tx, current, store.StatusFailed, "reaped: stale claim, attempts exhausted", current.Attempts)
			}
		}
		attempts := current.Attempts
		if p.retry {
			attempts++
		}
		var gate []int64
		if p.delay > 0 {
			p.gate = now.Add(p.delay)
		}
		if p.retry || p.delay > 0 {
			gate = instant(&p.gate)
		}
		// A fresh successor wins over deferral. Retry transfers the consumed
		// budget and deadline. Release transfers force without charging an attempt.
		tag, err := tx.Exec(ctx, `UPDATE phebs.job SET force=force OR $3,
   error=CASE WHEN $4 THEN error ELSE $5 END,
   attempts=CASE WHEN $6 THEN $7 ELSE attempts END,
   not_before=CASE WHEN $4 THEN not_before ELSE $8 END,
   recovery=CASE WHEN $4 THEN recovery ELSE '' END
   WHERE kind=$1 AND target=$2 AND status='pending'`, j.Kind, j.Target, current.Force, p.delay > 0, p.message, p.retry, attempts, gate)
		if err != nil {
			return failure(ctx, errJob)
		}
		if tag.RowsAffected() == 1 {
			prefix := "superseded by pending successor: "
			if p.delay > 0 {
				prefix = "superseded by pending freshness event: "
			}
			p.gate = time.Time{}
			return finish(ctx, tx, current, store.StatusCanceled, prefix+p.message, current.Attempts)
		}
		id, err := jobKey(j)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE phebs.job SET status='pending',attempts=$3,error=$4,not_before=$5,
   created_at=CASE WHEN $6 THEN $7 ELSE created_at END,
   claimed_at=NULL,claimed_by='',heartbeat_at=NULL,finished_at=NULL,lease='',recovery=''
   WHERE kind=$1 AND id=$2`, j.Kind, id, attempts, p.message, gate, p.delay > 0, instant(&now))
		if err != nil {
			return failure(ctx, errJob)
		}
		return nil
	})
}

func (s *Store) ReapStale(ctx context.Context, kind store.JobKind, staleAfter time.Duration, maxAttempts int) (int, error) {
	cutoff := queueNow(ctx).UTC().Add(-staleAfter)
	read, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	if err := s.Ready(read); err != nil {
		return 0, err
	}
	rows, err := s.pool.Query(read, `SELECT `+jobFields+` FROM phebs.job j
  WHERE kind=$1 AND status IN ('claimed','running') AND heartbeat_at<$2
  ORDER BY heartbeat_at,id LIMIT 256`, kind, instant(&cutoff))
	if err != nil {
		return 0, failure(ctx, errJob)
	}
	jobs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (*store.Job, error) { return scanJob(r) })
	if err != nil {
		return 0, failure(ctx, errJob)
	}
	n := 0
	for _, j := range jobs {
		err = s.returnJob(ctx, *j, &pendingReturn{message: "reaped: stale claim", retry: true, gate: queueNow(ctx), cutoff: &cutoff, maxAttempts: maxAttempts})
		if errors.Is(err, store.ErrLeaseLost) {
			continue
		}
		if err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
