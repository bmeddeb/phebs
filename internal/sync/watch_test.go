package sync_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	stdsync "sync"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/sync"
)

type watchQueueStore struct {
	store.Store
	mu       stdsync.Mutex
	pending  bool
	enqueued int
}

func (s *watchQueueStore) EnqueuePending(_ context.Context, kind store.JobKind, target string, force bool) (*store.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = true
	s.enqueued++
	return &store.Job{Kind: kind, Target: target, Force: force, Status: store.StatusPending}, nil
}

func (s *watchQueueStore) enqueueCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.enqueued
}

func (s *watchQueueStore) ListJobs(_ context.Context, kind store.JobKind, status store.JobStatus) ([]store.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.pending || status != store.StatusPending {
		return nil, nil
	}
	return []store.Job{{Kind: kind, Target: "w", Status: store.StatusPending}}, nil
}

func (s *watchQueueStore) CancelPendingJobs(context.Context, store.JobKind, string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.pending {
		return 0, nil
	}
	s.pending = false
	return 1, nil
}

func TestRepoNamePlainPath(t *testing.T) {
	tests := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"/Users/ben/src/myproject", "local/Users/ben/src/myproject", false},
		{"/Users/ben/src/myproject.git", "local/Users/ben/src/myproject", false},
		{"/a/b/../c", "local/a/c", false},
		{"/", "", true},
	}
	for _, tt := range tests {
		got, err := sync.RepoName(tt.in)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("RepoName(%q) = %q, %v; want %q, wantErr %v", tt.in, got, err, tt.want, tt.wantErr)
		}
	}
}

// A watched mirror follows the branch the source repo has checked out.
func TestSyncFollowsSourceBranch(t *testing.T) {
	if _, err := exec.LookPath("surreal"); err != nil {
		t.Skip("surreal binary not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	origin := t.TempDir()
	gitc(t, origin, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(origin, "a.txt"), []byte("main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitc(t, origin, "add", ".")
	gitc(t, origin, "commit", "-m", "on main")

	dataDir := t.TempDir()
	st, err := store.OpenLocalMemory(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })

	conn := config.Connection{Name: "w", Type: "git", URL: origin, Watch: true} // plain path
	if _, err := sync.SyncConnection(ctx, st, dataDir, conn, nil); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	name, _ := sync.RepoName(origin)
	repo, err := st.GetRepo(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if repo.DefaultBranch != "main" {
		t.Fatalf("branch = %q, want main", repo.DefaultBranch)
	}

	// switch the source to a feature branch with a new commit
	gitc(t, origin, "checkout", "-b", "feature")
	if err := os.WriteFile(filepath.Join(origin, "b.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitc(t, origin, "add", ".")
	gitc(t, origin, "commit", "-m", "on feature")

	if _, err := sync.SyncConnection(ctx, st, dataDir, conn, nil); err != nil {
		t.Fatalf("resync: %v", err)
	}
	repo, _ = st.GetRepo(ctx, name)
	if repo.DefaultBranch != "feature" {
		t.Errorf("after branch switch, mirror branch = %q, want feature", repo.DefaultBranch)
	}
	dir := sync.RepoDir(dataDir, name)
	if head, srcHead := gitc(t, dir, "rev-parse", "HEAD"), gitc(t, origin, "rev-parse", "HEAD"); head != srcHead {
		t.Errorf("mirror HEAD %s != source HEAD %s", head, srcHead)
	}
}

// The watcher enqueues exactly one sync when HEAD moves, none when idle.
func TestWatcherEnqueuesOnHeadMove(t *testing.T) {
	if _, err := exec.LookPath("surreal"); err != nil {
		t.Skip("surreal binary not installed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	origin := t.TempDir()
	gitc(t, origin, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(origin, "a.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitc(t, origin, "add", ".")
	gitc(t, origin, "commit", "-m", "one")

	st, err := store.OpenLocalMemory(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	if _, err := st.EnqueuePending(ctx, store.JobSync, "w", false); err != nil {
		t.Fatal(err)
	}

	conn := config.Connection{Name: "w", Type: "git", URL: origin, Watch: true}
	w := &sync.Watcher{Store: st, Source: config.NewSnapshots(&config.Config{Connections: []config.Connection{conn}}), Interval: 40 * time.Millisecond}
	go w.Run(ctx)

	pendingCount := func() int {
		jobs, err := st.ListJobs(ctx, store.JobSync, store.StatusPending)
		if err != nil {
			return -1
		}
		return len(jobs)
	}

	// idle: several ticks, the watcher reuses the boot-time pending job
	time.Sleep(300 * time.Millisecond)
	if n := pendingCount(); n != 1 {
		t.Fatalf("idle watcher has %d pending jobs, want the single boot job", n)
	}

	// commit → exactly one sync job, deduped across subsequent ticks
	if err := os.WriteFile(filepath.Join(origin, "b.txt"), []byte("y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitc(t, origin, "add", ".")
	gitc(t, origin, "commit", "-m", "two")

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && pendingCount() == 0 {
		time.Sleep(25 * time.Millisecond)
	}
	if n := pendingCount(); n != 1 {
		t.Fatalf("after HEAD move, pending = %d, want 1", n)
	}
	time.Sleep(300 * time.Millisecond) // more ticks; dedupe must hold
	if n := pendingCount(); n != 1 {
		t.Errorf("dedupe failed: pending = %d, want 1", n)
	}
}

func TestWatcherResolvesHomeRelativePath(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	home := t.TempDir()
	t.Setenv("HOME", home)
	origin := filepath.Join(home, "Uber", "go-code")
	if err := os.MkdirAll(origin, 0o755); err != nil {
		t.Fatal(err)
	}
	gitc(t, origin, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(origin, "a.go"), []byte("package example\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitc(t, origin, "add", ".")
	gitc(t, origin, "commit", "-m", "one")

	st := &watchQueueStore{}
	conn := config.Connection{Name: "w", Type: "git", URL: "~/Uber/go-code", Watch: true}
	w := &sync.Watcher{
		Store: st, Source: config.NewSnapshots(&config.Config{Connections: []config.Connection{conn}}), Interval: 30 * time.Millisecond,
	}
	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	pendingCount := func() int {
		jobs, err := st.ListJobs(ctx, store.JobSync, store.StatusPending)
		if err != nil {
			return -1
		}
		return len(jobs)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && pendingCount() == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if n := pendingCount(); n != 1 {
		t.Fatalf("home-relative watcher baseline pending = %d, want 1", n)
	}
	if _, err := st.CancelPendingJobs(ctx, store.JobSync, conn.Name); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(origin, "b.go"), []byte("package example\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitc(t, origin, "add", ".")
	gitc(t, origin, "commit", "-m", "two")
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && pendingCount() == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if n := pendingCount(); n != 1 {
		t.Fatalf("home-relative watcher move pending = %d, want 1", n)
	}
}

func TestWatcherEnqueuesWhenAllowlistedRefMovesWithoutHEAD(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	origin := t.TempDir()
	gitc(t, origin, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(origin, "a.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitc(t, origin, "add", ".")
	gitc(t, origin, "commit", "-m", "one")
	gitc(t, origin, "branch", "release")
	repoName, err := sync.RepoName(origin)
	if err != nil {
		t.Fatal(err)
	}

	st := &watchQueueStore{}
	conn := config.Connection{Name: "w", Type: "git", URL: origin, Watch: true}
	w := &sync.Watcher{
		Store: st, Interval: 30 * time.Millisecond,
		Source: config.NewSnapshots(&config.Config{Connections: []config.Connection{conn},
			Revisions: config.RevisionAllowlist{repoName: {"release": "refs/heads/release"}}}),
	}
	go w.Run(ctx)
	pendingCount := func() int {
		jobs, err := st.ListJobs(ctx, store.JobSync, store.StatusPending)
		if err != nil {
			return -1
		}
		return len(jobs)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && pendingCount() == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if n := pendingCount(); n != 1 {
		t.Fatalf("initial watcher baseline pending = %d, want 1", n)
	}
	if _, err := st.CancelPendingJobs(ctx, store.JobSync, conn.Name); err != nil {
		t.Fatal(err)
	}

	// Create and install a commit directly on release. The checked-out HEAD
	// remains main throughout, so only the allowlisted-ref fingerprint moves.
	tree := gitc(t, origin, "rev-parse", "refs/heads/release^{tree}")
	commit := gitc(t, origin, "commit-tree", tree, "-p", "refs/heads/release", "-m", "move release")
	gitc(t, origin, "update-ref", "refs/heads/release", commit)
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && pendingCount() == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if n := pendingCount(); n != 1 {
		t.Fatalf("allowlisted ref move pending = %d, want 1", n)
	}
}

func TestWatchConfigValidation(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string // error substring; "" = valid
	}{
		{"local path ok", "connections:\n  - {name: a, type: git, url: /tmp/x, watch: true}\n", ""},
		{"file url ok", "connections:\n  - {name: a, type: git, url: file:///tmp/x, watch: true}\n", ""},
		{"home-relative path ok", "connections:\n  - {name: a, type: git, url: '~/tmp/x', watch: true}\n", ""},
		{"remote url rejected", "connections:\n  - {name: a, type: git, url: https://github.com/a/b.git, watch: true}\n", "watch requires a local url"},
		{"github rejected", "connections:\n  - {name: a, type: github, users: [u], watch: true}\n", "watch is only valid for local git"},
		{"bad poll interval", "sync:\n  poll_interval: fast\n", "not a positive Go duration"},
		{"good poll interval", "sync:\n  poll_interval: 2s\n", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := config.Parse([]byte(tt.in))
			if tt.want == "" && err != nil {
				t.Fatalf("Parse err = %v, want nil", err)
			}
			if tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Fatalf("Parse err = %v, want substring %q", err, tt.want)
			}
		})
	}
}

// PHEBS-63: a mirror that already matches the source makes the first tick
// record its baseline only; a later move still enqueues. A missing mirror
// keeps the first-tick enqueue (covered by the tests above without DataDir).
func TestWatcherFirstTickSkipsWhenMirrorMatches(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	origin := t.TempDir()
	gitc(t, origin, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(origin, "a.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitc(t, origin, "add", ".")
	gitc(t, origin, "commit", "-m", "one")
	dataDir := t.TempDir()
	name, err := sync.RepoName(origin)
	if err != nil {
		t.Fatal(err)
	}
	mirror, err := sync.SafeRepoDir(dataDir, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(mirror), 0o755); err != nil {
		t.Fatal(err)
	}
	gitc(t, origin, "clone", "-q", "--mirror", origin, mirror)

	st := &watchQueueStore{}
	conn := config.Connection{Name: "w", Type: "git", URL: origin, Watch: true}
	w := &sync.Watcher{Store: st, Source: config.NewSnapshots(&config.Config{Connections: []config.Connection{conn}}), Interval: 20 * time.Millisecond, DataDir: dataDir}
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	pending := func() bool {
		jobs, _ := st.ListJobs(ctx, store.JobSync, store.StatusPending)
		return len(jobs) > 0
	}
	time.Sleep(300 * time.Millisecond) // many ticks, including the first
	if pending() {
		t.Fatal("first tick enqueued although the mirror matches the source")
	}
	if err := os.WriteFile(filepath.Join(origin, "b.txt"), []byte("y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitc(t, origin, "add", ".")
	gitc(t, origin, "commit", "-m", "two")
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && !pending() {
		time.Sleep(20 * time.Millisecond)
	}
	if !pending() {
		t.Fatal("HEAD move after a matching baseline did not enqueue")
	}
}

// A mirror behind the source keeps the first-tick enqueue.
func TestWatcherFirstTickEnqueuesWhenMirrorBehind(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	origin := t.TempDir()
	gitc(t, origin, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(origin, "a.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitc(t, origin, "add", ".")
	gitc(t, origin, "commit", "-m", "one")
	dataDir := t.TempDir()
	name, _ := sync.RepoName(origin)
	mirror, _ := sync.SafeRepoDir(dataDir, name)
	if err := os.MkdirAll(filepath.Dir(mirror), 0o755); err != nil {
		t.Fatal(err)
	}
	gitc(t, origin, "clone", "-q", "--mirror", origin, mirror)
	gitc(t, origin, "commit", "--allow-empty", "-m", "two")

	st := &watchQueueStore{}
	conn := config.Connection{Name: "w", Type: "git", URL: origin, Watch: true}
	w := &sync.Watcher{Store: st, Source: config.NewSnapshots(&config.Config{Connections: []config.Connection{conn}}), Interval: 20 * time.Millisecond, DataDir: dataDir}
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if jobs, _ := st.ListJobs(ctx, store.JobSync, store.StatusPending); len(jobs) > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("first tick did not enqueue for a mirror behind its source")
}

// hasPending reports whether the watcher enqueued a sync job.
func (s *watchQueueStore) hasPending() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pending
}

// TestWatcherObservesReloadedWatchConnections proves the watcher reads the
// watched set per tick: a connection flipped to watch:true by a reload is
// picked up on the next tick without restarting the loop.
func TestWatcherObservesReloadedWatchConnections(t *testing.T) {
	origin := t.TempDir()
	gitc(t, origin, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(origin, "w.go"), []byte("package w\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitc(t, origin, "add", ".")
	gitc(t, origin, "commit", "-m", "one")

	st := &watchQueueStore{}
	unwatched := &config.Config{Connections: []config.Connection{{Name: "w", Type: "git", URL: origin}}}
	watched := &config.Config{Connections: []config.Connection{{Name: "w", Type: "git", URL: origin, Watch: true}}}
	source := config.NewSnapshots(unwatched)
	w := &sync.Watcher{Store: st, Source: source, Interval: 10 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	time.Sleep(40 * time.Millisecond)
	if st.hasPending() {
		t.Fatal("watcher enqueued for a connection with watch:false")
	}
	reload := source.BeginReload()
	if _, err := reload.Publish(watched); err != nil {
		reload.End()
		t.Fatalf("Publish() error = %v", err)
	}
	reload.End()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && !st.hasPending() {
		time.Sleep(5 * time.Millisecond)
	}
	if !st.hasPending() {
		t.Fatal("watcher did not observe the reloaded watch connection")
	}
}

// TestWatcherReleasesReaderOnSkippedTicks covers the watcher boundary: ticks
// that skip every connection (unreadable source path) must still release the
// snapshot reader, so a reload's wait is not stuck behind a broken poll.
func TestWatcherReleasesReaderOnSkippedTicks(t *testing.T) {
	st := &watchQueueStore{}
	source := config.NewSnapshots(&config.Config{Connections: []config.Connection{
		{Name: "broken", Type: "git", URL: "/nonexistent/missing-repo", Watch: true},
	}})
	w := &sync.Watcher{Store: st, Source: source, Interval: 10 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	time.Sleep(30 * time.Millisecond) // several skipped ticks
	reload := source.BeginReload()
	published, err := reload.Publish(&config.Config{})
	if err != nil {
		reload.End()
		t.Fatal(err)
	}
	reload.End()
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer waitCancel()
	if err := source.WaitIdle(waitCtx, published.Generation); err != nil {
		t.Fatalf("WaitIdle() error = %v, want the skipped watcher ticks to release their readers", err)
	}
}

// A configuration-only selector removal is not a source move: with an
// established baseline the watcher must not queue a redundant connection sync,
// while a retained ref or HEAD move still does.
func TestWatcherIgnoresConfigOnlySelectorRemoval(t *testing.T) {
	origin := t.TempDir()
	gitc(t, origin, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(origin, "a.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitc(t, origin, "add", ".")
	gitc(t, origin, "commit", "-m", "one")
	gitc(t, origin, "branch", "release")
	gitc(t, origin, "branch", "keep")
	repoName, err := sync.RepoName(origin)
	if err != nil {
		t.Fatal(err)
	}
	st := &watchQueueStore{}
	conn := config.Connection{Name: "w", Type: "git", URL: origin, Watch: true}
	source := config.NewSnapshots(&config.Config{
		Connections: []config.Connection{conn},
		Revisions:   config.RevisionAllowlist{repoName: {"release": "refs/heads/release", "keep": "refs/heads/keep"}},
	})
	w := &sync.Watcher{Store: st, Interval: 10 * time.Millisecond, Source: source}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	waitFor := func(t *testing.T, want int, why string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) && st.enqueueCount() < want {
			time.Sleep(10 * time.Millisecond)
		}
		if got := st.enqueueCount(); got != want {
			t.Fatalf("%s: enqueued %d syncs, want %d", why, got, want)
		}
	}
	// Let the first tick record its baseline, then clear that one sync.
	waitFor(t, 1, "initial baseline")
	if _, err := st.CancelPendingJobs(ctx, store.JobSync, conn.Name); err != nil {
		t.Fatal(err)
	}

	// Remove the `keep` selector: HEAD and the retained ref did not move.
	reload := source.BeginReload()
	if _, err := reload.Publish(&config.Config{
		Connections: []config.Connection{conn},
		Revisions:   config.RevisionAllowlist{repoName: {"release": "refs/heads/release"}},
	}); err != nil {
		reload.End()
		t.Fatal(err)
	}
	reload.End()
	time.Sleep(200 * time.Millisecond) // many ticks with the new baseline
	if got := st.enqueueCount(); got != 1 {
		t.Fatalf("configuration-only removal queued a sync: %d enqueued", got)
	}

	// A retained ref moving is still a source change.
	tree := gitc(t, origin, "rev-parse", "refs/heads/release^{tree}")
	commit := gitc(t, origin, "commit-tree", tree, "-p", "refs/heads/release", "-m", "move release")
	gitc(t, origin, "update-ref", "refs/heads/release", commit)
	waitFor(t, 2, "retained ref move")

	// HEAD moving is still a source change too.
	if err := os.WriteFile(filepath.Join(origin, "b.txt"), []byte("y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitc(t, origin, "add", ".")
	gitc(t, origin, "commit", "-m", "two")
	waitFor(t, 3, "HEAD move")
}
