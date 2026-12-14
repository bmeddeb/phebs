//go:build postgresintegration

package postgres

import (
	"context"
	"github.com/jackc/pgx/v5"
	"sync/atomic"
)

type counter struct{}

var queries, pings atomic.Uint64

func (counter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	queries.Add(1)
	return ctx
}
func (counter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func integrationTracer() pgx.QueryTracer                                        { return counter{} }
func observePing()                                                              { pings.Add(1) }

// IntegrationQueries separates pgx query attempts from owner checks.
func IntegrationQueries() (uint64, uint64) { return queries.Load(), pings.Load() }
