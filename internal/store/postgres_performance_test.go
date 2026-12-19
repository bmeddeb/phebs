//go:build postgresintegration

package store_test

import (
	"encoding/json"
	"io/fs"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/store"
)

// Only the opt-in serial checkpoint collects timings. Query attempts are
// measured at the SDK or pgx boundary. They are not equivalent statements.
type checkpointSample struct {
	Phase      string `json:"phase"`
	NS         int64  `json:"ns"`
	Attempts   uint64 `json:"attempts"`
	OwnerPings uint64 `json:"owner_pings"`
}
type checkpointMeter struct {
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
	return &checkpointMeter{Backend: backend, First: first, Revisions: revs, Procs: runtime.GOMAXPROCS(0), SyncToVerifiedNS: map[string]int64{}, Samples: make([]checkpointSample, 0, 100), calls: calls}
}

func (m *checkpointMeter) begin(phase string) {
	if m == nil {
		return
	}
	q, p := m.calls()
	m.sample = checkpointSample{Phase: phase, Attempts: q, OwnerPings: p}
	m.start = time.Now()
}

func (m *checkpointMeter) end() {
	if m == nil {
		return
	}
	m.sample.NS = time.Since(m.start).Nanoseconds()
	q, p := m.calls()
	m.sample.Attempts = q - m.sample.Attempts
	m.sample.OwnerPings = p - m.sample.OwnerPings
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
