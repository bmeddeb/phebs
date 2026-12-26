package sync

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
)

// countingSource counts Acquire/release and, when swap is set, publishes a
// different configuration immediately after the first Acquire returns: the
// operation that already holds its snapshot keeps running on it while the
// holder moves to the next generation.
type countingSource struct {
	holder   *config.Snapshots
	swap     *config.Config
	acquired atomic.Int64
	released atomic.Int64
}

func (s *countingSource) Acquire() (*config.Snapshot, func()) {
	snap, release := s.holder.Acquire()
	s.acquired.Add(1)
	if s.swap != nil {
		next := s.swap
		s.swap = nil
		reload := s.holder.BeginReload()
		if _, err := reload.Publish(next); err != nil {
			reload.End()
			panic("test source: publish failed: " + err.Error())
		}
		reload.End()
	}
	return snap, func() { s.released.Add(1); release() }
}

// emptySyncStore satisfies the store calls the generic-git sync path makes
// before it reaches the mirror step.
type emptySyncStore struct {
	store.Store
}

func (s *emptySyncStore) ListRepos(context.Context) ([]store.Repo, error) { return nil, nil }

// TestSyncHandlerKeepsOneSnapshotAcrossPublish runs a sync job whose local
// source does not exist (the fetch fails fast) while a reload lands right
// after the job acquired its snapshot. The failure must come from the source,
// not from a "connection no longer in config" lookup against the newer
// generation.
func TestSyncHandlerKeepsOneSnapshotAcrossPublish(t *testing.T) {
	dataDir := t.TempDir()
	before := &config.Config{
		Server:      config.Server{DataDir: dataDir},
		Connections: []config.Connection{{Name: "c1", Type: "git", URL: "file:///nonexistent/missing"}},
	}
	after := &config.Config{Server: config.Server{DataDir: dataDir}}
	source := &countingSource{holder: config.NewSnapshots(before), swap: after}

	err := Handler(source, &emptySyncStore{})(context.Background(), store.Job{Target: "c1"})
	if err == nil {
		t.Fatal("Handler() = nil error, want the git source failure")
	}
	if strings.Contains(err.Error(), "no longer in config") {
		t.Fatalf("Handler() = %v; the job must keep the snapshot it started on, but it observed the mid-job publish", err)
	}
	if got := source.acquired.Load(); got != 1 {
		t.Fatalf("Acquire() calls = %d, want 1 per job", got)
	}
	if got := source.released.Load(); got != 1 {
		t.Fatalf("release() calls = %d, want 1 per job", got)
	}
}

// TestSyncHandlerAcquiresExactlyOnceForAnUnknownTarget pins the acquire/release
// balance on the early error path too.
func TestSyncHandlerAcquiresExactlyOnceForAnUnknownTarget(t *testing.T) {
	source := &countingSource{holder: config.NewSnapshots(&config.Config{})}
	err := Handler(source, nil)(context.Background(), store.Job{Target: "ghost"})
	if !store.IsTerminal(err) || !strings.Contains(err.Error(), "no longer in config") {
		t.Fatalf("Handler() = %v, want the unknown-connection refusal", err)
	}
	if got := source.acquired.Load(); got != 1 {
		t.Fatalf("Acquire() calls = %d, want 1 per job", got)
	}
	if got := source.released.Load(); got != 1 {
		t.Fatalf("release() calls = %d, want 1 per job", got)
	}
}

// claimingStore serves repository claims from a map; the config-side
// connection order decides which claims win.
type claimingStore struct {
	store.Store
	claims    map[string][]string
	lookupErr error
}

func (s *claimingStore) GetRepoConnections(_ context.Context, repo string) ([]string, error) {
	return s.claims[repo], s.lookupErr
}

// TestClaimingConnectionFollowsConfiguredOrder pins the precedence rule the
// config diff reports as ConnectionOrder: the first configured connection
// that claims a repository supplies the credentials.
func TestClaimingConnectionFollowsConfiguredOrder(t *testing.T) {
	repo := &store.Repo{Name: "github.com/acme/api", CloneURL: "https://github.com/acme/api.git"}
	st := &claimingStore{claims: map[string][]string{repo.Name: {"secondary", "primary"}}}
	conns := []config.Connection{
		{Name: "primary", Type: "github", Token: "primary-token"},
		{Name: "secondary", Type: "github", Token: "secondary-token"},
	}
	conn, err := claimingConnection(context.Background(), conns, st, repo)
	if err != nil {
		t.Fatalf("claimingConnection() error = %v", err)
	}
	if conn.Name != "primary" {
		t.Fatalf("claimingConnection() = %q, want the first configured claimer %q", conn.Name, "primary")
	}
	reversed := []config.Connection{conns[1], conns[0]}
	conn, err = claimingConnection(context.Background(), reversed, st, repo)
	if err != nil {
		t.Fatalf("claimingConnection() error = %v", err)
	}
	if conn.Name != "secondary" {
		t.Fatalf("claimingConnection() = %q, want the swapped winner %q", conn.Name, "secondary")
	}
	if _, err := claimingConnection(context.Background(), nil, st, repo); err == nil {
		t.Fatal("claimingConnection() with no configured connections = nil error")
	}
}

// A single-repository Git connection repointed to another checkout is skipped
// even though its stored claim has not been replaced yet, so the next claimant
// still serves the repository. With no matching claimant the refusal is
// terminal instead of fetching from the wrong checkout.
func TestClaimingConnectionSkipsRepointedGitClaimant(t *testing.T) {
	name, err := RepoName("/tmp/repo")
	if err != nil {
		t.Fatal(err)
	}
	repo := &store.Repo{Name: name, CloneURL: "/tmp/repo"}
	st := &claimingStore{claims: map[string][]string{name: {"first", "second"}}}
	conns := []config.Connection{
		{Name: "first", Type: "git", URL: "/tmp/repointed"},
		{Name: "second", Type: "git", URL: "/tmp/repo"},
	}
	conn, err := claimingConnection(context.Background(), conns, st, repo)
	if err != nil || conn.Name != "second" {
		t.Fatalf("claimingConnection() = %q, %v; want the next claimant %q", conn.Name, err, "second")
	}
	if _, err := claimingConnection(context.Background(), conns[:1], st, repo); !store.IsTerminal(err) {
		t.Fatalf("claimingConnection() with only a repointed claimant = %v, want a terminal refusal", err)
	}
}

// resyncStore records the targets the resync loop enqueues.
type resyncStore struct {
	store.Store
	mu      sync.Mutex
	targets []string
}

func (s *resyncStore) EnqueuePending(_ context.Context, kind store.JobKind, target string, force bool) (*store.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.targets = append(s.targets, target)
	return &store.Job{Kind: kind, Target: target, Force: force, Status: store.StatusPending}, nil
}

func (s *resyncStore) enqueued(target string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, seen := range s.targets {
		if seen == target {
			return true
		}
	}
	return false
}

// TestResyncReadsASnapshotEveryTick proves the resync loop picks up a reload:
// ticks before the transition enqueue the old connection, ticks after enqueue
// the new one.
func TestResyncReadsASnapshotEveryTick(t *testing.T) {
	first := &config.Config{Connections: []config.Connection{{Name: "remote-a", Type: "github", Users: []string{"u"}}}}
	second := &config.Config{Connections: []config.Connection{{Name: "remote-b", Type: "github", Users: []string{"u"}}}}
	source := config.NewSnapshots(first)
	st := &resyncStore{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ResyncWithOwners(ctx, st, source, 5*time.Millisecond, nil)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	waitForEnqueue(t, st, "remote-a")
	reload := source.BeginReload()
	if _, err := reload.Publish(second); err != nil {
		reload.End()
		t.Fatalf("Publish() error = %v", err)
	}
	reload.End()
	waitForEnqueue(t, st, "remote-b")
}

func waitForEnqueue(t *testing.T, st *resyncStore, target string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if st.enqueued(target) {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("resync never enqueued %q", target)
}

// TestClaimingConnectionRejectsUnknownAndEmptyClaims covers the boundary
// paths: a store claiming a name that no longer exists in the configuration,
// and a repository with no claims at all, must both fail without panicking.
func TestClaimingConnectionRejectsUnknownAndEmptyClaims(t *testing.T) {
	conns := []config.Connection{{Name: "primary", Type: "github", Token: "t"}}
	st := &claimingStore{claims: map[string][]string{
		"github.com/acme/api":   {"ghost"},
		"github.com/acme/empty": nil,
	}}
	for _, name := range []string{"github.com/acme/api", "github.com/acme/empty", "github.com/acme/unlisted"} {
		repo := &store.Repo{Name: name, CloneURL: "https://" + name + ".git"}
		if _, err := claimingConnection(t.Context(), conns, st, repo); !store.IsTerminal(err) {
			t.Fatalf("unclaimed fetch %q should be terminal: %v", name, err)
		}
	}
	st.lookupErr = errors.New("transient store failure")
	repo := &store.Repo{Name: "github.com/acme/api", CloneURL: "https://github.com/acme/api.git"}
	if _, err := claimingConnection(t.Context(), conns, st, repo); !errors.Is(err, st.lookupErr) || store.IsTerminal(err) {
		t.Fatalf("claim lookup must remain retryable: %v", err)
	}
}

// erroringResyncStore fails every enqueue; the tick helper still runs through
// its defers, so the reader and the owner turn are released on the error path.
type erroringResyncStore struct {
	resyncStore
}

func (s *erroringResyncStore) EnqueuePending(context.Context, store.JobKind, string, bool) (*store.Job, error) {
	return nil, errors.New("enqueue refused")
}

// TestResyncReleasesReaderOnEnqueueErrors covers the tick error path: even
// when every enqueue fails, a reload's WaitIdle must not stay blocked by the
// resync loop.
func TestResyncReleasesReaderOnEnqueueErrors(t *testing.T) {
	cfg := &config.Config{Connections: []config.Connection{{Name: "remote-a", Type: "github", Users: []string{"u"}}}}
	source := config.NewSnapshots(cfg)
	st := &erroringResyncStore{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ResyncWithOwners(ctx, st, source, 5*time.Millisecond, nil)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	time.Sleep(30 * time.Millisecond) // several failing ticks
	reload := source.BeginReload()
	published, err := reload.Publish(&config.Config{Connections: cfg.Connections})
	if err != nil {
		reload.End()
		t.Fatal(err)
	}
	reload.End()
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer waitCancel()
	if err := source.WaitIdle(waitCtx, published.Generation); err != nil {
		t.Fatalf("WaitIdle() error = %v, want the failing resync ticks to release their readers", err)
	}
}
