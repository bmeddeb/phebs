package sync

import (
	"context"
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
		if _, err := s.holder.Transition(func(*config.Snapshot) (*config.Config, error) {
			return next, nil
		}); err != nil {
			panic("test source: transition failed: " + err.Error())
		}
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
	if err == nil || !strings.Contains(err.Error(), "no longer in config") {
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
	claims map[string][]string
}

func (s *claimingStore) GetRepoConnections(_ context.Context, repo string) ([]string, error) {
	return s.claims[repo], nil
}

// TestClaimingConnectionFollowsConfiguredOrder pins the precedence rule the
// config diff reports as ConnectionOrder: the first configured connection
// that claims a repository supplies the credentials.
func TestClaimingConnectionFollowsConfiguredOrder(t *testing.T) {
	st := &claimingStore{claims: map[string][]string{"github.com/acme/api": {"secondary", "primary"}}}
	conns := []config.Connection{
		{Name: "primary", Type: "github", Token: "primary-token"},
		{Name: "secondary", Type: "github", Token: "secondary-token"},
	}
	conn, err := claimingConnection(context.Background(), conns, st, "github.com/acme/api")
	if err != nil {
		t.Fatalf("claimingConnection() error = %v", err)
	}
	if conn.Name != "primary" {
		t.Fatalf("claimingConnection() = %q, want the first configured claimer %q", conn.Name, "primary")
	}
	reversed := []config.Connection{conns[1], conns[0]}
	conn, err = claimingConnection(context.Background(), reversed, st, "github.com/acme/api")
	if err != nil {
		t.Fatalf("claimingConnection() error = %v", err)
	}
	if conn.Name != "secondary" {
		t.Fatalf("claimingConnection() = %q, want the swapped winner %q", conn.Name, "secondary")
	}
	if _, err := claimingConnection(context.Background(), nil, st, "github.com/acme/api"); err == nil {
		t.Fatal("claimingConnection() with no configured connections = nil error")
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
	if _, err := source.Transition(func(*config.Snapshot) (*config.Config, error) {
		return second, nil
	}); err != nil {
		t.Fatalf("Transition() error = %v", err)
	}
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
