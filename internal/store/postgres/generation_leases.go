package postgres

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bmeddeb/phebs/internal/pipelinerefusal"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const chunkFields = `c.id,c.digest,g.repository,g.stage,g.generation,c.class,c.item_offset,c.length,c.attempt,
 c.priority,c.status,c.not_before,c.claimed_by,c.claimed_at,c.heartbeat_at,c.finished_at,c.error,c.lease`

func scanChunk(row pgx.Row, extra ...any) (*store.GenerationChunk, error) {
	var c store.GenerationChunk
	dest := []any{&c.Identity, &c.ScheduleDigest, &c.Repository, &c.Stage, &c.Generation, &c.ResourceClass, &c.Offset, &c.Length,
		&c.Attempt, &c.Priority, &c.Status, &c.NotBefore, &c.ClaimedBy, &c.ClaimedAt, &c.HeartbeatAt, &c.FinishedAt, &c.Error, &c.LeaseToken}
	err := row.Scan(append(dest, extra...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, errGeneration
	}
	id, err := store.GenerationChunkIdentity(c.ScheduleDigest, c.Offset, c.Attempt)
	if err != nil || id != c.Identity {
		return nil, errGeneration
	}
	c.ID = c.Identity
	return &c, nil
}

// Check the repository token and due work before limiting the result.
// An ineligible prefix can keep its fairness positions indefinitely.
// Only retry successors (priority $2) store an absolute application
// timestamp. Release, reaping and relative deferral reset priority to
// stale and write a database deadline, including on a retried chunk.
// Compare each deadline on its originating clock in both claim checks.
const generationDue = `(c.not_before IS NULL OR c.not_before<=
 CASE WHEN c.priority=$2 THEN $3::timestamptz ELSE statement_timestamp() END)`

// generationDue binds $2 to retry priority and $3 to application time.
const generationCandidate = `SELECT g.digest FROM phebs.generation_schedule g
 JOIN phebs.generation_repo r ON r.repository=g.repository
 WHERE g.class=$1 AND g.status='active' AND g.pending>0 AND r.running<g.tokens AND EXISTS (
 SELECT 1 FROM phebs.generation_chunk c WHERE c.digest=g.digest AND c.status='pending'
 AND (g.stage NOT IN ('service-state-v3-reconcile','service-state-v3-activate') OR c.item_offset=g.succeeded)
 AND ` + generationDue + ` LIMIT 1 OFFSET 0)
 ORDER BY g.last_claimed_at NULLS FIRST,g.created_at,g.repository,g.stage LIMIT 1 FOR UPDATE OF r SKIP LOCKED`

// Use the same $2 and $3 bindings as generationCandidate for the locked recheck.
const claimGeneration = `WITH candidate AS (
 SELECT c.id FROM phebs.generation_chunk c JOIN phebs.generation_schedule g ON g.digest=c.digest
 WHERE c.digest=$1 AND c.status='pending'
 AND (g.stage NOT IN ('service-state-v3-reconcile','service-state-v3-activate') OR c.item_offset=g.succeeded)
 AND ` + generationDue + `
 ORDER BY priority,item_offset,attempt LIMIT 1 FOR UPDATE OF c)
 UPDATE phebs.generation_chunk c SET status='running',lease=replace(gen_random_uuid()::text,'-',''),
 claimed_by=$4,claimed_at=statement_timestamp(),heartbeat_at=statement_timestamp(),not_before=NULL
 FROM candidate x,phebs.generation_schedule g,phebs.generation_repo r
 WHERE c.id=x.id AND g.digest=$1 AND g.status='active' AND g.pending>0
 AND r.repository=g.repository AND r.running<g.tokens RETURNING ` + chunkFields

const claimProgress = `WITH changed AS (UPDATE phebs.generation_schedule SET pending=pending-1,running=running+1,
 last_claimed_at=statement_timestamp(),updated_at=statement_timestamp() WHERE digest=$1 AND repository=$2
 RETURNING repository)
 UPDATE phebs.generation_repo r SET running=r.running+1 FROM changed WHERE r.repository=changed.repository`

func (s *Store) ClaimGenerationChunk(ctx context.Context, class store.GenerationResourceClass, worker string) (*store.GenerationChunk, error) {
	if !class.Valid() || worker == "" || len(worker) > store.MaxGenerationWorkerBytes || strings.TrimSpace(worker) != worker || !utf8.ValidString(worker) {
		return nil, errGeneration
	}
	var chunk *store.GenerationChunk
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var digest string
		err := tx.QueryRow(ctx, generationCandidate, class, store.GenerationPriorityRetry, queueNow(ctx)).Scan(&digest)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return failure(ctx, errGeneration)
		}
		// Recheck eligibility on a fresh snapshot after locking the repository.
		chunk, err = scanChunk(tx.QueryRow(ctx, claimGeneration, digest, store.GenerationPriorityRetry, queueNow(ctx), worker))
		if err != nil {
			return err
		}
		return changeRunning(ctx, tx, claimProgress, digest, chunk.Repository)
	})
	if err != nil {
		return nil, err
	}
	return chunk, nil
}

// The repository is already locked. Each statement updates one schedule
// by primary key, then uses its RETURNING row to update the matching token
// counter. A missing row on either side must roll back the whole transition.
func changeRunning(ctx context.Context, tx pgx.Tx, statement string, args ...any) error {
	tag, err := tx.Exec(commandOnly(ctx), statement, args...)
	if err != nil || tag.RowsAffected() != 1 {
		return failure(ctx, errGeneration)
	}
	return nil
}

func validClaim(c store.GenerationChunk) bool {
	return c.ID != "" && c.ID == c.Identity && c.Status == store.GenerationChunkRunning && c.LeaseToken != "" && c.ClaimedBy != ""
}

func (s *Store) HeartbeatGenerationChunk(ctx context.Context, c store.GenerationChunk) error {
	if !validClaim(c) {
		return store.ErrGenerationLeaseLost
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE phebs.generation_chunk SET heartbeat_at=clock_timestamp()
 WHERE id=$1 AND digest=$2 AND status='running' AND lease=$3 AND claimed_by=$4`, c.ID, c.ScheduleDigest, c.LeaseToken, c.ClaimedBy)
		if err != nil {
			return failure(ctx, errGeneration)
		}
		if tag.RowsAffected() != 1 {
			return store.ErrGenerationLeaseLost
		}
		return nil
	})
}

type transition struct {
	status  store.GenerationChunkStatus
	message string
	retryAt time.Time
	delay   time.Duration
	cutoff  time.Time
}

func (s *Store) CompleteGenerationChunk(ctx context.Context, c store.GenerationChunk) error {
	_, err := s.settle(ctx, c, transition{status: store.GenerationChunkDone})
	return err
}

func (s *Store) FailGenerationChunk(ctx context.Context, c store.GenerationChunk, reason string) error {
	_, err := s.settle(ctx, c, transition{status: store.GenerationChunkFailed, message: reason})
	return err
}

func (s *Store) RetryGenerationChunk(ctx context.Context, c store.GenerationChunk, reason string, at time.Time) (*store.GenerationChunk, error) {
	if at.IsZero() {
		return nil, errors.New("retry generation chunk: not-before is required")
	}
	return s.settle(ctx, c, transition{status: store.GenerationChunkFailed, message: reason, retryAt: at})
}

func (s *Store) DeferGenerationChunk(ctx context.Context, c store.GenerationChunk, reason string, delay time.Duration) error {
	if delay <= 0 {
		return errors.New("defer generation chunk: positive delay is required")
	}
	_, err := s.settle(ctx, c, transition{status: store.GenerationChunkPending, message: reason, delay: delay})
	return err
}

func (s *Store) ReleaseGenerationChunk(ctx context.Context, c store.GenerationChunk, reason string) error {
	_, err := s.settle(ctx, c, transition{status: store.GenerationChunkPending, message: reason})
	return err
}

const lockedChunk = `SELECT ` + chunkFields + `,g.is_current,g.max_attempts,c.receipt
 FROM phebs.generation_chunk c JOIN phebs.generation_schedule g ON g.digest=c.digest
 WHERE c.id=$1 AND g.repository=$2 FOR UPDATE OF g,c`

const updateProgress = `WITH changed AS (UPDATE phebs.generation_schedule SET running=running-1,pending=pending+$2,
 materialized=materialized+$3,succeeded=succeeded+$4,failed=failed+$5,updated_at=statement_timestamp(),
 status=CASE WHEN is_current AND next_offset=total_items AND pending=0 AND running=1
 AND succeeded+failed+$4+$5=total_chunks THEN 'settled' ELSE status END WHERE digest=$1 AND repository=$6
 RETURNING repository)
 UPDATE phebs.generation_repo r SET running=r.running-1 FROM changed WHERE r.repository=changed.repository`

// All token changes lock the repository first. The stored chunk supplies
// successor fields and attempt limits. Stale cancellation and exhaustion are
// committed outcomes, so report them only after the owner transaction commits.
func (s *Store) settle(ctx context.Context, claim store.GenerationChunk, t transition) (*store.GenerationChunk, error) {
	if !validClaim(claim) {
		return nil, store.ErrGenerationLeaseLost
	}
	t.message = store.BoundedGenerationError(t.message)
	var successor *store.GenerationChunk
	var outcome error
	var confirm bool
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockGenerationRepo(ctx, tx, claim.Repository); err != nil {
			return err
		}
		var current bool
		var maxAttempts int
		var receipt string
		c, err := scanChunk(tx.QueryRow(ctx, lockedChunk, claim.ID, claim.Repository), &current, &maxAttempts, &receipt)
		if errors.Is(err, store.ErrNotFound) {
			return store.ErrGenerationLeaseLost
		}
		if err != nil {
			return err
		}
		if c.ScheduleDigest != claim.ScheduleDigest || c.Generation != claim.Generation || c.Stage != claim.Stage ||
			c.ResourceClass != claim.ResourceClass || c.Offset != claim.Offset || c.Attempt != claim.Attempt || c.Length != claim.Length ||
			c.ClaimedBy != claim.ClaimedBy {
			return store.ErrGenerationLeaseLost
		}
		// A replay after a lost commit response must prove this exact lease,
		// including when a restarted worker reused the same name.
		proof := store.GenerationLeaseTokenDigest(claim.LeaseToken)
		if c.Status != store.GenerationChunkRunning || c.LeaseToken != claim.LeaseToken {
			if receipt != proof || c.Status != t.status {
				return store.ErrGenerationLeaseLost
			}
			if !current {
				return store.ErrGenerationStale
			}
			if c.Status == store.GenerationChunkDone {
				return nil
			}
			if !t.retryAt.IsZero() && c.Attempt+1 >= maxAttempts && c.Error == t.message {
				return store.ErrGenerationExhausted
			}
			return store.ErrGenerationLeaseLost
		}
		if !t.cutoff.IsZero() && (claim.HeartbeatAt == nil || c.HeartbeatAt == nil || !c.HeartbeatAt.Equal(*claim.HeartbeatAt) || !c.HeartbeatAt.Before(t.cutoff)) {
			return store.ErrGenerationLeaseLost
		}
		// The service cursor controls the next eligible lease. Advancing it
		// without committing the corresponding prefix would strand that plan.
		serial := c.Stage == store.ServiceStateV3ReconcileStage || c.Stage == store.ServiceStateV3ActivateStage
		if current && t.status == store.GenerationChunkDone && serial {
			phase := reconcilePhase
			if c.Stage == store.ServiceStateV3ActivateStage {
				phase = activatePhase
			}
			p, err := getServicePlan(ctx, tx, c.Repository, phase)
			if err != nil {
				return err
			}
			if p.ScheduleDigest != c.ScheduleDigest || p.NextChunk <= p.BaseChunk+int(c.Offset) {
				return store.ErrGenerationStale
			}
		}
		pending, added, done, failed := 0, 0, 0, 0
		switch {
		case !current:
			t.status = store.GenerationChunkCanceled
			outcome = store.ErrGenerationStale
		case t.status == store.GenerationChunkPending:
			pending = 1
		case t.status == store.GenerationChunkDone:
			// A reclaimed activation retains its bounded release reason as recovery evidence.
			if c.Stage == store.ServiceStateV3ActivateStage && c.Priority == store.GenerationPriorityStale {
				t.message = c.Error
			}
			done = 1
		case !t.retryAt.IsZero() && c.Attempt+1 < maxAttempts:
			successor, err = insertRetry(ctx, tx, *c, t.retryAt)
			if err != nil {
				return err
			}
			pending, added = 1, 1
		default:
			failed = 1
			if !t.retryAt.IsZero() {
				outcome = store.ErrGenerationExhausted
			}
		}
		var tag pgconn.CommandTag
		if t.status == store.GenerationChunkPending {
			// Reset even a retry to stale priority. generationDue must compare
			// this database-relative delay against the database clock.
			tag, err = tx.Exec(ctx, `UPDATE phebs.generation_chunk SET status='pending',priority=$2,lease='',claimed_by='',
 claimed_at=NULL,heartbeat_at=NULL,error=$3,not_before=clock_timestamp()+$4::bigint*interval '1 microsecond'
 WHERE id=$1`, c.ID, store.GenerationPriorityStale, t.message, ceilMicros(t.delay))
		} else {
			tag, err = tx.Exec(ctx, `UPDATE phebs.generation_chunk SET status=$2,lease='',heartbeat_at=NULL,
 finished_at=statement_timestamp(),error=$3,receipt=$4 WHERE id=$1`, c.ID, t.status, t.message, proof)
		}
		if err != nil || tag.RowsAffected() != 1 {
			return failure(ctx, errGeneration)
		}
		err = changeRunning(ctx, tx, updateProgress, c.ScheduleDigest, pending, added, done, failed, c.Repository)
		if err == nil && serial && failed != 0 {
			// No later offset can run after a failed prefix. Keep the failed
			// schedule addressable for replay and repair, out of both queues.
			_, err = tx.Exec(ctx, `WITH canceled AS (
 UPDATE phebs.generation_chunk SET status='canceled',finished_at=statement_timestamp()
 WHERE digest=$1 AND status='pending')
 UPDATE phebs.generation_schedule SET pending=0,status='superseded'
 WHERE digest=$1 AND status='active'`, c.ScheduleDigest)
			if err != nil {
				return failure(ctx, errGeneration)
			}
		}
		confirm = err == nil && (t.status == store.GenerationChunkDone || outcome == store.ErrGenerationExhausted)
		return err
	})
	if err != nil {
		// A committed final attempt must reach the scheduler's exhaustion
		// callback even when the socket loses the commit acknowledgement.
		if confirm {
			check, cancel := context.WithTimeout(context.WithoutCancel(ctx), operationTimeout)
			defer cancel()
			var current bool
			if s.Ready(check) == nil && s.pool.QueryRow(check, `SELECT g.is_current FROM phebs.generation_chunk c
 JOIN phebs.generation_schedule g ON g.digest=c.digest WHERE c.id=$1 AND c.receipt=$2 AND c.status=$3`,
				claim.ID, store.GenerationLeaseTokenDigest(claim.LeaseToken), t.status).Scan(&current) == nil {
				if !current {
					return nil, store.ErrGenerationStale
				}
				return nil, outcome
			}
		}
		return nil, err
	}
	return successor, outcome
}

func ceilMicros(d time.Duration) int64 {
	if d == 0 {
		return 0
	}
	return (d - 1).Microseconds() + 1
}

func insertRetry(ctx context.Context, tx pgx.Tx, c store.GenerationChunk, at time.Time) (*store.GenerationChunk, error) {
	id, err := store.GenerationChunkIdentity(c.ScheduleDigest, c.Offset, c.Attempt+1)
	if err != nil {
		return nil, err
	}
	// PostgreSQL timestamps have microsecond precision. Never wake early.
	if at.Nanosecond()%1000 != 0 {
		at = at.Truncate(time.Microsecond).Add(time.Microsecond)
	}
	return scanChunk(tx.QueryRow(ctx, `WITH c AS (INSERT INTO phebs.generation_chunk
 (id,digest,class,item_offset,length,attempt,priority,not_before) VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING *)
 SELECT `+chunkFields+` FROM c JOIN phebs.generation_schedule g ON g.digest=c.digest`, id, c.ScheduleDigest,
		c.ResourceClass, c.Offset, c.Length, c.Attempt+1, store.GenerationPriorityRetry, at))
}

func (s *Store) ReapStaleGenerationChunks(ctx context.Context, class store.GenerationResourceClass, age time.Duration) (int, error) {
	return s.reapChunks(ctx, class, age, nil)
}

func (s *Store) ReapStaleGenerationChunksObserved(ctx context.Context, class store.GenerationResourceClass, age time.Duration, observer store.GenerationStaleLeaseTransitionObserver) (int, error) {
	if observer == nil {
		return 0, errGeneration
	}
	return s.reapChunks(ctx, class, age, observer)
}

const staleChunks = `SELECT ` + chunkFields + `,statement_timestamp()-$2::bigint*interval '1 microsecond'
 FROM phebs.generation_chunk c JOIN phebs.generation_schedule g ON g.digest=c.digest
 WHERE c.class=$1 AND c.status='running' AND c.heartbeat_at<statement_timestamp()-$2::bigint*interval '1 microsecond'
 ORDER BY c.heartbeat_at,c.id LIMIT $3`

func (s *Store) reapChunks(ctx context.Context, class store.GenerationResourceClass, age time.Duration, observer store.GenerationStaleLeaseTransitionObserver) (int, error) {
	if !class.Valid() || age <= 0 {
		return 0, errGeneration
	}
	var cutoff time.Time
	chunks, err := readRows(ctx, s, errGeneration, staleChunks, func(row pgx.CollectableRow) (store.GenerationChunk, error) {
		c, err := scanChunk(row, &cutoff)
		if err != nil {
			return store.GenerationChunk{}, err
		}
		return *c, nil
	}, class, ceilMicros(age), store.MaxGenerationClaimCandidates)
	if err != nil {
		return 0, err
	}
	return store.ReapGenerationCandidates(ctx, chunks, cutoff, observer, func(ctx context.Context, c store.GenerationChunk, cutoff time.Time) error {
		_, err := s.settle(ctx, c, transition{status: store.GenerationChunkPending, message: "stale worker lease reaped", cutoff: cutoff})
		return err
	})
}

func (s *Store) GetGenerationScheduleFailure(ctx context.Context, repo, stage, digest string) (*store.GenerationScheduleFailure, error) {
	g, err := s.GetGenerationSchedule(ctx, repo, stage)
	if err != nil {
		return nil, err
	}
	if g.Digest != digest || g.Status != store.GenerationScheduleSettled || g.Failed == 0 {
		return nil, store.ErrGenerationStale
	}
	var attempt int
	var message string
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	err = s.pool.QueryRow(ctx, `SELECT c.attempt,c.error FROM phebs.generation_chunk c
 WHERE c.digest=$1 AND c.status='failed' AND NOT EXISTS (
     SELECT 1 FROM phebs.generation_chunk newer
     WHERE newer.digest=c.digest AND newer.item_offset=c.item_offset AND newer.attempt>c.attempt)
 ORDER BY c.attempt DESC,c.item_offset ASC LIMIT 1`, digest).Scan(&attempt, &message)
	if err != nil || attempt < 0 || attempt >= g.MaxAttempts {
		return nil, failure(ctx, errGeneration)
	}
	out := &store.GenerationScheduleFailure{ScheduleDigest: digest, Generation: g.Generation, Attempt: attempt}
	if receipt, ok := pipelinerefusal.ParseDurableErrorText(message); ok {
		out.Refusal = &receipt
	}
	return out, nil
}
