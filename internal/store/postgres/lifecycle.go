package postgres

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

var errLifecycle = errors.New("postgresql lifecycle operation failed")

func (s *Store) GetLifecycleCursor(ctx context.Context, key string) (string, uint64, error) {
	if err := store.ValidateLifecycleCursor(key, ""); err != nil {
		return "", 0, err
	}
	type checkpoint struct {
		Cursor   string
		Revision uint64
	}
	rows, err := readRows(ctx, s, errLifecycle, "SELECT cursor,revision FROM phebs.lifecycle_cursor WHERE owner=$1", pgx.RowToStructByPos[checkpoint], key)
	if err != nil || len(rows) == 0 {
		return "", 0, err
	}
	if rows[0].Revision == 0 || store.ValidateLifecycleCursor(key, rows[0].Cursor) != nil {
		return "", 0, errLifecycle
	}
	return rows[0].Cursor, rows[0].Revision, nil
}

func (s *Store) CompareAndSwapLifecycleCursor(ctx context.Context, key string, expected uint64, cursor string) error {
	if err := store.ValidateLifecycleCursor(key, cursor); err != nil {
		return err
	}
	if expected >= math.MaxInt64 {
		return store.ErrLifecycleCursorConflict
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		sql := "UPDATE phebs.lifecycle_cursor SET cursor=$2,trim_count=NULL,revision=revision+1 WHERE owner=$1 AND revision=$3"
		if expected == 0 {
			sql = "INSERT INTO phebs.lifecycle_cursor(owner,cursor,revision) VALUES($1,$2,$3::bigint+1) ON CONFLICT DO NOTHING"
		}
		tag, err := tx.Exec(ctx, sql, key, cursor, expected)
		if err != nil {
			return failure(ctx, errLifecycle)
		}
		if tag.RowsAffected() != 1 {
			return store.ErrLifecycleCursorConflict
		}
		return nil
	})
}

func (s *Store) ScanJobLifecycle(ctx context.Context, kind store.JobKind, after string, limit int) (store.JobLifecyclePage, error) {
	var page store.JobLifecyclePage
	q := store.JobPageQuery{Kind: kind, Limit: 1}
	if after != "" {
		q.After = &store.JobCursor{Kind: kind, ID: after}
	}
	if store.ValidateJobPageQuery(q) != nil || limit < 1 || limit > store.MaxJobLifecycleScanRows {
		return page, errJob
	}
	rows, err := readRows(ctx, s, errJob, `SELECT id,status,finished_at FROM phebs.job WHERE kind=$1 AND id>$2 ORDER BY id LIMIT $3`, func(row pgx.CollectableRow) (store.JobLifecycleRow, error) {
		var r store.JobLifecycleRow
		var at []int64
		if err := row.Scan(&r.ID, &r.Status, &at); err != nil {
			return r, err
		}
		q.After = &store.JobCursor{Kind: kind, ID: r.ID}
		var err error
		r.FinishedAt, err = fromInstant(at)
		if store.ValidateJobPageQuery(q) != nil || (r.FinishedAt == nil && (r.Status == store.StatusDone || r.Status == store.StatusFailed || r.Status == store.StatusCanceled)) {
			return r, errJob
		}
		return r, err
	}, kind, after, limit+1)
	if err != nil {
		return page, err
	}
	if len(rows) > limit {
		rows = rows[:limit]
		page.Next = rows[limit-1].ID
	}
	page.Rows = rows
	return page, nil
}

func (s *Store) DeleteOldestTerminalJobs(ctx context.Context, kind store.JobKind, before *time.Time, limit int) (int, error) {
	return s.deleteTerminal(ctx, kind, before, limit, "", "")
}

// TrimTerminalJobs records a receipt with the destructive transaction. If
// the process dies before the controller checkpoints, replay that count
// instead of spending the excess twice.
func (s *Store) TrimTerminalJobs(ctx context.Context, kind store.JobKind, limit int, key, cursor string) (int, error) {
	if key == "" || cursor == "" || store.ValidateLifecycleCursor(key, cursor) != nil {
		return 0, errJob
	}
	return s.deleteTerminal(ctx, kind, nil, limit, key, cursor)
}
func (s *Store) deleteTerminal(ctx context.Context, kind store.JobKind, before *time.Time, limit int, key, cursor string) (int, error) {
	if store.ValidateJobPageQuery(store.JobPageQuery{Kind: kind, Limit: 1}) != nil || limit < 1 || limit > 16 {
		return 0, errJob
	}
	var n int
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if key != "" {
			var prev *int
			err := tx.QueryRow(ctx, "SELECT trim_count FROM phebs.lifecycle_cursor WHERE owner=$1 AND cursor=$2 FOR UPDATE", key, cursor).Scan(&prev)
			if errors.Is(err, pgx.ErrNoRows) {
				return store.ErrLifecycleCursorConflict
			}
			if err != nil {
				return failure(ctx, errJob)
			}
			if prev != nil {
				n = *prev
				return nil
			}
		}
		tag, err := tx.Exec(ctx, `WITH victims AS MATERIALIZED (
 SELECT id FROM phebs.job WHERE kind=$1 AND status IN ('done','failed','canceled') AND finished_at IS NOT NULL
 AND ($2::bigint[] IS NULL OR finished_at<$2) ORDER BY finished_at,id LIMIT $3 FOR UPDATE) DELETE FROM phebs.job j USING victims v WHERE j.kind=$1 AND j.id=v.id`, kind, instant(before), limit)
		if err != nil {
			return failure(ctx, errJob)
		}
		n = int(tag.RowsAffected())
		if n > limit {
			return errJob
		}
		if key != "" {
			if _, err := tx.Exec(ctx, "UPDATE phebs.lifecycle_cursor SET trim_count=$2 WHERE owner=$1", key, n); err != nil {
				return failure(ctx, errJob)
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

type scheduleCandidate struct{ Digest, Repo, Stage, Generation string }

func (s *Store) SweepGenerationScheduleLifecycle(ctx context.Context, after string, scanLimit, deleteLimit, retained int) (store.GenerationLifecycleSweep, error) {
	var out store.GenerationLifecycleSweep
	if (after != "" && !store.ValidCallerGenerationDigest(after)) || scanLimit < 1 || scanLimit > store.MaxGenerationClaimCandidates || deleteLimit < 1 || deleteLimit > store.MaxGenerationFanoutPage || retained < 1 || retained > 8 {
		return out, errGeneration
	}
	// One transaction per turn bounds token locks and database round trips.
	rows, err := readRows(ctx, s, errGeneration, `SELECT digest,repository,stage,generation FROM phebs.generation_schedule WHERE status<>'active' AND digest>$1 ORDER BY digest LIMIT 1`, pgx.RowToStructByPos[scheduleCandidate], after)
	if err != nil || len(rows) == 0 {
		return out, err
	}
	r := rows[0]
	if !store.ValidCallerGenerationDigest(r.Digest) || !store.ValidCallerGenerationDigest(r.Generation) || r.Repo == "" || r.Stage == "" {
		return out, errGeneration
	}
	out.Scanned = 1
	var n int
	err = s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockGenerationRepo(ctx, tx, r.Repo); err != nil {
			return err
		}
		var err error
		n, err = collectSchedule(ctx, tx, r, deleteLimit, retained)
		return err
	})
	if err != nil {
		return out, err
	}
	out.Cursor = r.Digest
	out.Deleted = n
	out.More = true
	return out, nil
}

// The generation token lock also fences replacement, claim and settlement.
// Delete the schedule and its finished service plan only after the last chunk.
func collectSchedule(ctx context.Context, tx pgx.Tx, r scheduleCandidate, budget, retained int) (int, error) {
	if budget < 2 {
		return 0, nil
	}
	var eligible bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM phebs.generation_schedule
 WHERE digest=$1 AND repository=$2 AND stage=$3 AND generation=$4 AND status<>'active' AND NOT is_current AND running=0
 AND NOT EXISTS(SELECT FROM phebs.generation_chunk WHERE digest=$1 AND status='running')
 AND digest NOT IN (SELECT digest FROM phebs.generation_schedule WHERE repository=$2 AND stage=$3 AND status<>'active'
 ORDER BY updated_at DESC,digest DESC LIMIT $5) FOR UPDATE)`, r.Digest, r.Repo, r.Stage, r.Generation, retained).Scan(&eligible)
	if err != nil {
		return 0, failure(ctx, errGeneration)
	}
	if !eligible {
		return 0, nil
	}
	reserve := 1
	if r.Stage == store.ServiceStateV3ReconcileStage || r.Stage == store.ServiceStateV3ActivateStage {
		reserve++
		phase := reconcilePhase
		if r.Stage == store.ServiceStateV3ActivateStage {
			phase = activatePhase
		}
		p, err := getServicePlan(ctx, tx, r.Repo, phase)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return 0, err
		}
		if p.ScheduleDigest == r.Digest && p.State == "running" {
			return 0, nil
		}
	}
	tag, err := tx.Exec(ctx, `DELETE FROM phebs.generation_chunk WHERE digest=$1 AND id IN
 (SELECT id FROM phebs.generation_chunk WHERE digest=$1 ORDER BY item_offset,attempt LIMIT $2)`, r.Digest, budget-reserve)
	if err != nil {
		return 0, failure(ctx, errGeneration)
	}
	n := int(tag.RowsAffected())
	var remaining bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM phebs.generation_chunk WHERE digest=$1)", r.Digest).Scan(&remaining); err != nil {
		return 0, failure(ctx, errGeneration)
	}
	if remaining {
		return n, nil
	}
	if reserve == 2 {
		tag, err = tx.Exec(ctx, "DELETE FROM phebs.service_plan WHERE schedule=$1 AND repo=$2", r.Digest, r.Repo)
		if err != nil || tag.RowsAffected() > 1 {
			return 0, failure(ctx, errGeneration)
		}
		n += int(tag.RowsAffected())
	}
	if err := serviceExec(ctx, tx, "DELETE FROM phebs.generation_schedule WHERE digest=$1", r.Digest); err != nil {
		return 0, err
	}
	return n + 1, nil
}
