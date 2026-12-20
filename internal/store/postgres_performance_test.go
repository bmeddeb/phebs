//go:build postgresintegration

package store_test

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/analysisunit"
	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
	"github.com/prometheus/client_golang/prometheus"
)

// Only the opt-in serial checkpoint collects timings. Query attempts are
// measured at the SDK or pgx boundary. They are not equivalent statements.
type checkpointSample struct {
	Begins     uint64 `json:"begins"`
	Commits    uint64 `json:"commits"`
	Rollbacks  uint64 `json:"rollbacks"`
	ClientNS   int64  `json:"client_ns"`
	PingNS     int64  `json:"ping_ns"`
	Rows       uint64 `json:"returned_rows"`
	Phase      string `json:"phase"`
	NS         int64  `json:"ns"`
	Attempts   uint64 `json:"attempts"`
	Periodic   uint64 `json:"periodic_pings"`
	OwnerPings uint64 `json:"owner_pings"`
}
type checkpointMeter struct {
	ChildNS          int64              `json:"zoekt_child_ns"`
	Publications     []checkpointSample `json:"publications"`
	Backend          string             `json:"backend"`
	First            string             `json:"first"`
	Revisions        []string           `json:"revisions"`
	Procs            int                `json:"gomaxprocs"`
	SyncToVerifiedNS map[string]int64   `json:"sync_to_verified_ns"`
	Samples          []checkpointSample `json:"samples"`
	IndexBytes       int64              `json:"index_bytes"`
	SurrealBytes     *int64             `json:"surrealkv_bytes,omitempty"`
	calls            func() (uint64, uint64)
	start            time.Time
	sample           checkpointSample
}

func newCheckpointMeter(first, backend string, revs []string, calls func() (uint64, uint64)) *checkpointMeter {
	if first == "" {
		return nil
	}
	return &checkpointMeter{ChildNS: builderTime(), Backend: backend, First: first, Revisions: revs, Procs: runtime.GOMAXPROCS(0), SyncToVerifiedNS: map[string]int64{}, Samples: make([]checkpointSample, 0, 100), calls: calls}
}

func (m *checkpointMeter) begin(phase string) {
	if m == nil {
		return
	}
	q, p := m.calls()
	m.sample = checkpointSample{Phase: phase, Attempts: q, OwnerPings: p}
	m.sample.ClientNS, m.sample.PingNS, m.sample.Rows = m.counters()
	if m.Backend == "postgresql" {
		_, _, m.sample.Periodic = postgres.IntegrationChecks()
		m.sample.Begins, m.sample.Commits, m.sample.Rollbacks = postgres.IntegrationTransactions()
	}
	m.start = time.Now()
}

func (m *checkpointMeter) end() {
	if m == nil {
		return
	}
	m.sample.NS = time.Since(m.start).Nanoseconds()
	q, p := m.calls()
	client, ping, rows := m.counters()
	m.sample.ClientNS = client - m.sample.ClientNS
	m.sample.PingNS = ping - m.sample.PingNS
	m.sample.Rows = rows - m.sample.Rows
	m.sample.Attempts = q - m.sample.Attempts
	m.sample.OwnerPings = p - m.sample.OwnerPings
	if m.Backend == "postgresql" {
		_, _, ticks := postgres.IntegrationChecks()
		m.sample.Periodic = ticks - m.sample.Periodic
		b, c, r := postgres.IntegrationTransactions()
		m.sample.Begins = b - m.sample.Begins
		m.sample.Commits = c - m.sample.Commits
		m.sample.Rollbacks = r - m.sample.Rollbacks
	}
	m.Samples = append(m.Samples, m.sample)
}

func (m *checkpointMeter) total(label string, d time.Duration) {
	if m != nil {
		m.SyncToVerifiedNS[label] = d.Nanoseconds()
	}
}

// Warm one reader before sampling. These are direct engine calls, excluding
// HTTP, authentication, client transport and reader construction.
func (m *checkpointMeter) warmSearch(t *testing.T, dir string, st store.Store, name, head string) {
	if m == nil {
		return
	}
	t.Helper()
	reader, err := search.Open(filepath.Join(dir, "index"), st)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	for i := 0; i <= 50; i++ {
		if i != 0 {
			m.begin("warm_search")
		}
		result, err := reader.Search(t.Context(), "PhebsFixtureA", search.Options{})
		if i != 0 {
			m.end()
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Files) != 1 || result.Files[0].Repo != name || result.Files[0].Path != "search.go" || result.Files[0].Ref != head {
			t.Fatal("warm search returned a stale or unexpected result")
		}
	}
}

func (m *checkpointMeter) report(t *testing.T, dir string) {
	if m == nil {
		return
	}
	t.Helper()
	size := func(child string) int64 {
		var n int64
		err := filepath.WalkDir(filepath.Join(dir, child), func(_ string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			n += info.Size()
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	m.ChildNS = builderTime() - m.ChildNS
	if len(m.Publications) != 4 || m.ChildNS <= 0 {
		t.Fatal("expected four builds and publications")
	}
	m.IndexBytes = size("index")
	if m.Backend == "surrealkv" {
		n := size("db")
		m.SurrealBytes = &n
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("checkpoint_json=%s", raw)
}

func (m *checkpointMeter) counters() (int64, int64, uint64) {
	if m.Backend == "surrealkv" {
		return store.IntegrationQueryTime(), 0, store.IntegrationRows()
	}
	q, p := postgres.IntegrationTimes()
	return q, p, postgres.IntegrationRows()
}

// Use the indexer's existing successful child histogram, sampled outside
// the timed path. Do not attribute the rest of the handler to the database.
func builderTime() int64 {
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		panic(err)
	}
	for _, f := range families {
		if f.GetName() == "phebs_index_duration_seconds" {
			return int64(f.Metric[0].GetHistogram().GetSampleSum() * 1e9)
		}
	}
	return 0
}

// Publication is nested inside the index handler, not an extra operation.
type measuredPublisher struct {
	store.Store
	meter *checkpointMeter
	label string
}

func (p measuredPublisher) SetRepoIndexedState(ctx context.Context, name, head string, revs []store.IndexedRevision, unit *analysisunit.State, at time.Time) error {
	sub := checkpointMeter{Backend: p.meter.Backend, calls: p.meter.calls}
	sub.begin(p.label)
	err := p.Store.SetRepoIndexedState(ctx, name, head, revs, unit, at)
	sub.end()
	p.meter.Publications = append(p.meter.Publications, sub.sample)
	return err
}

func (m *checkpointMeter) publisher(st store.Store, label string) store.Store {
	if m == nil {
		return st
	}
	p := measuredPublisher{st, m, label}
	type lease interface {
		IndexJobContext(context.Context, store.Job) (context.Context, error)
	}
	if l, ok := st.(lease); ok {
		return struct {
			measuredPublisher
			lease
		}{p, l}
	}
	return p
}

// Migration always uses the private socket. Only the runtime goes through
// the local TLS relay. Never copy the test password into output.
func checkpointTransport(t *testing.T, cfg config.Storage) {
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
