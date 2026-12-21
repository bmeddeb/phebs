package postgres

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Probe requires both the dedicated owner session and a connection from the
// worker pool. A transient pool timeout does not relinquish ownership.
func (s *Store) Probe(ctx context.Context) error {
	return s.probeOwnership(ctx, s.pool)
}

func (s *Store) probeOwnership(ctx context.Context, q querier) error {
	ack, err := s.startOwnerCheck(ctx)
	if err != nil {
		return err
	}
	// A slow pool must not hide owner loss while the ping is pending.
	probe, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.owner.ctx, cancel)
	defer stop()
	var current bool
	scanErr := q.QueryRow(probe, "SELECT identity::text=$1 AND epoch=$2 FROM phebs.installation WHERE singleton", s.owner.id, s.owner.epoch).Scan(&current)
	if scanErr == nil && !current {
		s.owner.cancel()
		return ErrOwnerLost
	}
	if err := s.awaitOwnerCheck(ctx, ack); err != nil {
		return err
	}
	if scanErr != nil {
		return failure(ctx, errConnection)
	}
	return nil
}

// Admit checks the worker pool and owner before dispatch. Requests must
// still validate ownership after reading authentication data.
func (s *Store) Admit(ctx context.Context) error {
	probe, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return s.Probe(probe)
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
