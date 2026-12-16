//go:build postgresintegration

package postgres

import (
	"context"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
)

type counter struct{}

var queries, pings, rows atomic.Uint64

type returnsRows struct{}

func (counter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	queries.Add(1)
	return context.WithValue(ctx, returnsRows{}, strings.Contains(data.SQL, "RETURNING"))
}
func (counter) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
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
