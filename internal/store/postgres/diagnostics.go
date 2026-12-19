package postgres

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Probe requires both the dedicated owner session and a connection from the
// worker pool. A transient pool timeout does not relinquish ownership.
func (s *Store) Probe(ctx context.Context) error {
	return s.probeOwnership(ctx, s.pool)
}

func (s *Store) probeOwnership(ctx context.Context, q querier) error {
	if err := s.Ready(ctx); err != nil {
		return err
	}
	var current bool
	if err := q.QueryRow(ctx, "SELECT identity::text=$1 AND epoch=$2 FROM phebs.installation WHERE singleton", s.owner.id, s.owner.epoch).Scan(&current); err != nil {
		return failure(ctx, errConnection)
	}
	if !current {
		s.owner.cancel()
		return ErrOwnerLost
	}
	if s.owner.ctx.Err() != nil {
		return ErrOwnerLost
	}
	return ctx.Err()
}

type admissionKey struct{}
type admission struct {
	owner   *ownership
	checked time.Time
	used    atomic.Bool
}

// Admit checks the worker pool and owner. Only the first immediate auth lookup
// on this store can reuse the check. No grants or authentication data are cached.
func (s *Store) Admit(ctx context.Context) (context.Context, error) {
	checked := time.Now()
	probe, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := s.Probe(probe); err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, admissionKey{}, &admission{owner: s.owner, checked: checked}), nil
}

func (s *Store) checkAuthOwner(ctx context.Context) error {
	a, _ := ctx.Value(admissionKey{}).(*admission)
	if a == nil || a.owner != s.owner || time.Since(a.checked) > 100*time.Millisecond || !a.used.CompareAndSwap(false, true) {
		return s.Ready(ctx)
	}
	if s.owner.ctx.Err() != nil {
		return ErrOwnerLost
	}
	return ctx.Err()
}

// RegisterMetrics uses the listener's private registry. Collectors inspect
// in-memory statistics without taking another connection.
func (s *Store) RegisterMetrics(reg prometheus.Registerer) {
	reg.MustRegister(
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "phebs_postgres_pool_limit", Help: "Maximum worker pool connections, excluding the owner."}, func() float64 { return float64(s.pool.Stat().MaxConns()) }),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "phebs_postgres_pool_acquired", Help: "Worker connections in use."}, func() float64 { return float64(s.pool.Stat().AcquiredConns()) }),
		prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "phebs_postgres_pool_wait_seconds_total", Help: "Time spent waiting for a connection when the worker pool was empty."}, func() float64 { return s.pool.Stat().EmptyAcquireWaitTime().Seconds() }),
		prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "phebs_postgres_pool_canceled_total", Help: "Canceled pool acquisitions."}, func() float64 { return float64(s.pool.Stat().CanceledAcquireCount()) }),
		prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "phebs_postgres_failed_transactions_total", Help: "Failed runtime write transactions excluding expected missing rows."}, func() float64 { return float64(s.failedTransactions.Load()) }),
	)
}
