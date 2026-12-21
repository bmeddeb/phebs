//go:build postgresintegration

package postgres

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/jackc/pgx/v5"
)

type counter struct{}

var queries, pings, idlePings, rows atomic.Uint64
var begins, commits, rollbacks atomic.Uint64

// IntegrationTransactions reports completed transaction control commands.
// They are included in IntegrationChecks, not additional query attempts.
func IntegrationTransactions() (uint64, uint64, uint64) {
	return begins.Load(), commits.Load(), rollbacks.Load()
}

type commandOnlyKey struct{}

// Exec consumes only a command tag, even if a CTE uses RETURNING internally.
func commandOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, commandOnlyKey{}, true)
}

type returnsRows struct{}
type queryStart struct{}
type observeBegin struct{}

var queryTime, pingTime atomic.Int64

// IntegrationTimes returns cumulative pgx and owner-ping wall nanoseconds.
// Concurrent calls can overlap. This excludes untraced protocol operations.
func IntegrationTimes() (int64, int64) { return queryTime.Load(), pingTime.Load() }
func finishPing(started time.Time)     { pingTime.Add(time.Since(started).Nanoseconds()) }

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
	ctx = context.WithValue(ctx, queryStart{}, time.Now())
	returning := ctx.Value(commandOnlyKey{}) != true && strings.Contains(data.SQL, "RETURNING")
	return context.WithValue(ctx, returnsRows{}, returning)
}
func (counter) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if started, ok := ctx.Value(queryStart{}).(time.Time); ok {
		queryTime.Add(time.Since(started).Nanoseconds())
	}
	if probe, ok := ctx.Value(observeAtomLock{}).(*atomLockProbe); ok && !probe.start.IsZero() && probe.insertElapsed == 0 {
		probe.insertElapsed = time.Since(probe.start)
	}
	switch data.CommandTag.String() {
	case "BEGIN":
		begins.Add(1)
		if started, ok := ctx.Value(observeBegin{}).(chan struct{}); ok {
			close(started)
		}
	case "COMMIT":
		commits.Add(1)
	case "ROLLBACK":
		rollbacks.Add(1)
	}
	if data.CommandTag.Select() || ctx.Value(returnsRows{}) == true {
		rows.Add(uint64(data.CommandTag.RowsAffected()))
	}
}

// IntegrationRows counts result rows including owner checks, excluding bare DML counts.
func IntegrationRows() uint64            { return rows.Load() }
func integrationTracer() pgx.QueryTracer { return counter{} }
func observePing(idle bool) time.Time {
	if idle {
		idlePings.Add(1)
	} else {
		pings.Add(1)
	}
	return time.Now()
}

// IntegrationChecks separates the periodic observer from demand-driven checks.
func IntegrationChecks() (uint64, uint64, uint64) {
	return queries.Load(), pings.Load(), idlePings.Load()
}

// IntegrationQueries separates pgx query attempts from owner checks.
func IntegrationQueries() (uint64, uint64) { return queries.Load(), pings.Load() + idlePings.Load() }

// IntegrationRoundTrip measures one trivial statement on an already open connection.
func (s *Store) IntegrationRoundTrip(ctx context.Context) error {
	var n int
	return s.pool.QueryRow(ctx, "SELECT 1").Scan(&n)
}

// IntegrationConnections excludes the dedicated ownership session.
func (s *Store) IntegrationConnections() int32 { return s.pool.Stat().TotalConns() }

// IntegrationTransport selects the measured runtime connection.
// Migration always uses the private socket. Only the runtime goes through
// the local TLS relay. Never copy the test password into output.
func IntegrationTransport(t *testing.T, cfg config.Storage) {
	t.Helper()
	value := os.Getenv("PHEBS_RTT_PORT")
	if value == "" {
		return
	}
	port, err := strconv.ParseUint(value, 10, 16)
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Postgres
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(p.Host, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	p.RootCA = read("ca.crt")
	p.Password = strings.TrimSpace(string(read("password")))
	p.Host, p.Port = "localhost", uint16(port)
}
