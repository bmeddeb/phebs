package postgres

import (
	"context"
	"errors"

	"github.com/bmeddeb/phebs/internal/readaccounting"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

// ReadServiceStateV3ActivationTransition brackets a consistent schedule snapshot
// with independent selector reads so a concurrent replacement invalidates it.
func (s *Store) ReadServiceStateV3ActivationTransition(ctx context.Context, r store.ServiceStateV3ActivationTransitionRequest) (store.ServiceStateV3ActivationTransition, error) {
	var zero store.ServiceStateV3ActivationTransition
	if ctx == nil || r.Validate() != nil {
		return zero, store.ErrInvalidServiceStateV3
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	sel, err := s.GetServiceRuntimeSelector(ctx, r.ExpectedSelector.Repository)
	if err != nil {
		return zero, err
	}
	if sel != r.ExpectedSelector {
		return zero, store.ErrInvalidServiceStateV3
	}
	data, err := s.readActivation(ctx, sel, &r)
	if err != nil {
		return zero, err
	}
	snapshot, err := r.Resolve(sel, data.plan, data.schedule, data.unit)
	if err != nil {
		return zero, err
	}
	if err := s.ConfirmServiceRuntimeSelector(ctx, sel); err != nil {
		return zero, err
	}
	return snapshot, nil
}

func (s *Store) ReadServiceStateV3ActivationAuthority(ctx context.Context, sel store.ServiceRuntimeSelector) (store.ServiceStateV3ActivationAuthority, error) {
	var zero store.ServiceStateV3ActivationAuthority
	if ctx == nil || sel.Validate() != nil || sel.Backend != segmented {
		return zero, store.ErrInvalidServiceStateV3
	}
	data, err := s.readActivation(ctx, sel, nil)
	if err != nil {
		return zero, err
	}
	return data.plan.ActivationAuthority(sel, data.schedule, data.unit)
}

type activationSnapshot struct {
	plan     store.ServiceStateV3Plan
	schedule store.GenerationSchedule
	unit     store.GenerationChunk
}

func (s *Store) readActivation(ctx context.Context, sel store.ServiceRuntimeSelector, r *store.ServiceStateV3ActivationTransitionRequest) (activationSnapshot, error) {
	var zero activationSnapshot
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	if err := s.Ready(ctx); err != nil {
		return zero, err
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return zero, serviceErr(ctx, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return zero, err
	}
	plan, err := getServicePlan(ctx, tx, sel.Repository, activatePhase)
	if errors.Is(err, store.ErrNotFound) {
		return zero, store.ErrInvalidServiceStateV3
	}
	if err != nil {
		return zero, err
	}
	if r != nil && r.CheckPlan(plan) != nil {
		return zero, store.ErrInvalidServiceStateV3
	}
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return zero, err
	}
	sched, err := scanSchedule(tx.QueryRow(ctx, "SELECT "+scheduleFields+" FROM phebs.generation_schedule WHERE digest=$1", plan.ScheduleDigest))
	if err != nil {
		return zero, err
	}
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return zero, err
	}
	// The unique (digest, offset, attempt) key makes the second probe bounded.
	unit, err := scanChunk(tx.QueryRow(ctx, `SELECT `+chunkFields+`
 FROM phebs.generation_chunk c JOIN phebs.generation_schedule g ON g.digest=c.digest
 WHERE c.digest=$1 AND c.item_offset=$2 AND c.attempt=0 AND NOT EXISTS
 (SELECT FROM phebs.generation_chunk x WHERE x.digest=c.digest AND x.item_offset=c.item_offset AND x.attempt<>0)`,
		sched.Digest, store.ServiceStateV3ActivationTransitionTargetOffset))
	if errors.Is(err, store.ErrNotFound) {
		return zero, store.ErrInvalidServiceStateV3
	}
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(ctx); err != nil {
		return zero, serviceErr(ctx, err)
	}
	if err := s.Ready(ctx); err != nil {
		return zero, err
	}
	return activationSnapshot{plan, *sched, *unit}, nil
}
