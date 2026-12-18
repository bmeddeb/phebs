//go:build postgresintegration

package postgres

import (
	"context"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

type counter struct{}

var queries, pings, rows atomic.Uint64

type returnsRows struct{}
type observeAtomLock struct{}
type atomLockProbe struct {
	exclusive     chan struct{}
	start         time.Time
	insertElapsed time.Duration
}

func (counter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	queries.Add(1)
	if probe, ok := ctx.Value(observeAtomLock{}).(*atomLockProbe); ok {
		if data.SQL == lockOrphans {
			close(probe.exclusive)
		}
		if data.SQL == stageAtoms {
			probe.start = time.Now()
		}
	}
	return context.WithValue(ctx, returnsRows{}, strings.Contains(data.SQL, "RETURNING"))
}
func (counter) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if probe, ok := ctx.Value(observeAtomLock{}).(*atomLockProbe); ok && !probe.start.IsZero() && probe.insertElapsed == 0 {
		probe.insertElapsed = time.Since(probe.start)
	}
	if data.CommandTag.Select() || ctx.Value(returnsRows{}) == true {
		rows.Add(uint64(data.CommandTag.RowsAffected()))
	}
}

// IntegrationRows counts result rows including owner checks, excluding bare DML counts.
func IntegrationRows() uint64            { return rows.Load() }
func integrationTracer() pgx.QueryTracer { return counter{} }
func observePing()                       { pings.Add(1) }

// IntegrationQueries separates pgx query attempts from owner checks.
func IntegrationQueries() (uint64, uint64) { return queries.Load(), pings.Load() }
