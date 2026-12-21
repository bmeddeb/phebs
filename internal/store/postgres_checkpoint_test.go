//go:build postgresintegration

package store_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/indexer"
	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
	reposync "github.com/bmeddeb/phebs/internal/sync"
)

// Both stores see the same three Git commits, one worker and one origin.
// Run serially so query counter deltas are attributable to this test.
func TestPostgresSearchCheckpoint(t *testing.T) {
	bin, err := indexer.FindBinary()
	if err != nil {
		t.Fatal(err)
	}
	origin := t.TempDir()
	git := func(t *testing.T, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", origin, "-c", "user.name=fixture", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE=2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("fixture git: %v %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(t, "init", "-b", "main")
	var revs, trees []string
	for _, marker := range []string{"A", "B", "A"} {
		data := "package fixture\n\nfunc PhebsFixture" + marker + "() {}\n"
		if err := os.WriteFile(filepath.Join(origin, "search.go"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		git(t, "add", "search.go")
		git(t, "commit", "-m", marker)
		revs = append(revs, git(t, "rev-parse", "HEAD"))
		trees = append(trees, git(t, "rev-parse", "HEAD^{tree}"))
	}
	if trees[0] != trees[2] || trees[0] == trees[1] || revs[0] == revs[2] {
		t.Fatal("invalid rollback fixture")
	}
	t.Logf("revisions=%v", revs)
	// Keep future commits off all advertised refs while indexing each step.
	advance := func(t *testing.T, i int) { git(t, "checkout", "-B", "main", revs[i]) }
	conn := config.Connection{Name: "fixture", Type: "git", URL: "file://" + origin}
	var baseline []string
	order := []string{"surrealkv", "postgresql"}
	first := os.Getenv("PHEBS_CHECKPOINT_FIRST")
	if first == "postgresql" {
		order[0], order[1] = order[1], order[0]
	}
	for _, backend := range order {
		t.Run(backend, func(t *testing.T) {
			dir := t.TempDir()
			ctx := t.Context()
			open := func() (store.Store, error) { return store.OpenLocal(ctx, dir) }
			calls := func() (uint64, uint64) { return store.IntegrationQueries(), 0 }
			if backend == "postgresql" {
				port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
				if err != nil {
					t.Fatal("run make ci-postgres")
				}
				cfg := config.Storage{Backend: backend, Postgres: &config.Postgres{
					Host: os.Getenv("PHEBS_TEST_SOCKET"), Database: "phebs_checkpoint", Port: uint16(port), MaxConns: 6,
				}}
				if err := postgres.Migrate(ctx, cfg); err != nil {
					t.Fatal(err)
				}
				postgres.IntegrationTransport(t, cfg)
				calls = postgres.IntegrationQueries
				open = func() (store.Store, error) { return postgres.Open(ctx, cfg, dir) }
				// No local database binary in the PostgreSQL test's search path.
				tools := t.TempDir()
				path, err := exec.LookPath("git")
				if err != nil {
					t.Fatal(err)
				}
				if err = os.Symlink(path, filepath.Join(tools, "git")); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PATH", tools)
			}
			meter := newCheckpointMeter(first, backend, revs, calls)
			got := runCheckpoint(t, conn, bin, dir, revs, advance, open, calls, meter)
			meter.report(t, dir)
			if baseline == nil {
				baseline = got
			} else if !reflect.DeepEqual(got, baseline) {
				t.Fatalf("different results: %v / %v", baseline, got)
			}
		})
	}
}

func runCheckpoint(t *testing.T, conn config.Connection, bin, dir string, revs []string, advance func(*testing.T, int), open func() (store.Store, error), calls func() (uint64, uint64), meter *checkpointMeter) []string {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{Server: config.Server{DataDir: dir}, Connections: []config.Connection{conn}}
	name, err := reposync.RepoName(conn.URL)
	must(err)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	meter.begin("open")
	start := time.Now()
	st, err := open()
	must(err)
	t.Cleanup(func() {
		if st != nil {
			_ = st.Close(context.Background())
		}
	})
	meter.end()
	t.Logf("open=%s", time.Since(start))
	if pg, ok := st.(*postgres.Store); ok && meter != nil {
		for range 9 {
			meter.begin("select_one")
			must(pg.IntegrationRoundTrip(ctx))
			meter.end()
		}
	}
	q0, p0 := calls()
	start = time.Now()
	for range 5 {
		meter.begin("idle_claim")
		if _, err := st.ClaimJob(ctx, store.JobIndex, "idle"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("idle: %v", err)
		}
		meter.end()
	}
	q, p := calls()
	t.Logf("idle n=5 elapsed=%s queries=%d owner_pings=%d", time.Since(start), q-q0, p-p0)
	var observed []string
	searchAt := func(i int) {
		t.Helper()
		reader, err := search.Open(filepath.Join(dir, "index"), st)
		must(err)
		defer reader.Close()
		for _, marker := range []string{"A", "B"} {
			result, err := reader.Search(ctx, "PhebsFixture"+marker, search.Options{})
			must(err)
			if (marker == "B") != (i == 1) {
				if len(result.Files) != 0 {
					t.Fatalf("stale %s at %s", marker, revs[i])
				}
				continue
			}
			if len(result.Files) != 1 {
				t.Fatalf("expected one %s hit, got %d", marker, len(result.Files))
			}
			f := result.Files[0]
			if f.Repo != name || f.Path != "search.go" || f.Ref != revs[i] {
				t.Fatalf("incorrect search result: %+v", f)
			}
			observed = append(observed, f.Path+"@"+f.Ref)
		}
	}
	claims := map[string]string{}
	var old *store.Job
	var incarnation string
	for step, i := range []int{0, 1, 2, 2, 2} {
		label := []string{"A", "B", "A-return", "forced", "unchanged"}[step]
		if step == 4 {
			must(st.Close(ctx))
			st = nil
			start = time.Now()
			meter.begin("restart_to_verified_search")
			reopened, err := open()
			must(err)
			st = reopened
			searchAt(2)
			meter.end()
			t.Logf("reopen_to_search=%s", time.Since(start))
		}
		if step < 3 {
			advance(t, i)
		}
		q0, p0 = calls()
		start = time.Now()
		meter.begin(label + "/sync")
		must(reposync.Handler(config.NewSnapshots(cfg), st)(ctx, store.Job{Kind: store.JobSync, Target: conn.Name}))
		if step == 3 {
			_, err := st.EnqueuePending(ctx, store.JobIndex, name, true)
			must(err)
		}
		meter.end()
		meter.begin(label + "/claim_to_running")
		queued := time.Now()
		claim := func() *store.Job {
			j, err := st.ClaimJob(ctx, store.JobIndex, "worker")
			must(err)
			if j.Target != name || j.Force != (step == 3) || j.LeaseToken == "" || !strings.HasPrefix(j.ID, "indexing_job:") {
				t.Fatal("wrong claim")
			}
			must(st.SetJobStatus(ctx, *j, store.StatusRunning, ""))
			return j
		}
		j := claim()
		meter.end()
		if step == 0 {
			meter.begin(label + "/reap_and_reclaim")
			old = j
			n, err := st.ReapStale(ctx, store.JobIndex, -time.Second, 3)
			must(err)
			if n != 1 {
				t.Fatal("expected stale job")
			}
			j = claim()
			meter.end()
			if old.ID != j.ID || old.LeaseToken == j.LeaseToken {
				t.Fatal("invalid reclaim")
			}
		}
		if _, exists := claims[j.ID]; exists {
			t.Fatal("job ID reused across syncs")
		}
		claims[j.ID] = label
		started := time.Now()
		built := false
		reused := false
		ix := indexer.Indexer{Snapshots: config.NewSnapshots(&config.Config{}), Bin: bin, DataDir: dir, Store: meter.publisher(st, label),
			AdmitDerived: func(context.Context, int64) error { built = true; return nil },
			OnReuse: func(_ context.Context, _ string, _ string, d indexer.IndexReuseDecision) error {
				reused = d == indexer.IndexReuseCurrent
				return nil
			},
		}
		meter.begin(label + "/index_handler")
		must(ix.Handle(ctx, *j))
		meter.end()
		indexed := time.Now()
		if (step == 4) != reused || built == reused {
			t.Fatalf("%s built=%t reused=%t", label, built, reused)
		}
		meter.begin(label + "/complete")
		must(st.SetJobStatus(ctx, *j, store.StatusDone, ""))
		meter.end()
		meter.begin(label + "/verify")
		r, err := st.GetRepo(ctx, name)
		must(err)
		if step == 0 {
			incarnation = r.TypedIncarnation
		}
		if incarnation == "" || r.TypedIncarnation != incarnation || r.IndexedCommitHash != revs[i] {
			t.Fatal("stale repository state")
		}
		searchAt(i)
		elapsed := time.Since(start)
		meter.end()
		meter.total(label, elapsed)
		q, p = calls()
		t.Logf("%s queue_to_running=%s index=%s sync_to_search=%s queries=%d owner_pings=%d reuse=%t", label, started.Sub(queued), indexed.Sub(started), elapsed, q-q0, p-p0, reused)
		// Keep the asymmetric PostgreSQL stale-handler probe outside the
		// comparable sync-to-search and query-count windows.
		if step == 1 {
			meter.begin("B/reject_stale_completion")
			if err := st.SetJobStatus(ctx, *old, store.StatusDone, ""); !errors.Is(err, store.ErrLeaseLost) {
				t.Fatal("late completion accepted")
			}
			meter.end()
			if _, ok := st.(*postgres.Store); ok {
				meter.begin("B/reject_stale_handler")
				if err := ix.Handle(ctx, *old); !errors.Is(err, store.ErrLeaseLost) {
					t.Fatalf("late indexer: %v", err)
				}
				meter.end()
			}
			// A refusal must not disturb the selected generation.
			searchAt(i)
		}
	}
	history, err := st.(store.JobHistoryStore).ListJobsPage(ctx, store.JobPageQuery{Kind: store.JobIndex, Limit: 100})
	must(err)
	if len(history.Jobs) != 5 || history.Next != nil {
		t.Fatal("unexpected job count")
	}
	var order []string
	for _, j := range history.Jobs {
		label, ok := claims[j.ID]
		if !ok {
			t.Fatalf("unexpected history ID %s", j.ID)
		}
		order = append(order, label)
		delete(claims, j.ID)
		if j.Status != store.StatusDone {
			t.Fatal("unfinished index job")
		}
	}
	t.Logf("history_in_id_order=%v", order)
	runtime.ReadMemStats(&after)
	t.Logf("go_allocated_bytes=%d heap_bytes=%d jobs=%d", after.TotalAlloc-before.TotalAlloc, after.HeapAlloc, len(history.Jobs))
	meter.warmSearch(t, dir, st, name, revs[2])
	must(st.Close(ctx))
	st = nil
	return observed
}
