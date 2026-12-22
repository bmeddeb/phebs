//go:build postgresintegration

package main

import (
	"context"
	"errors"
	"log"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/callerexecute"
	"github.com/bmeddeb/phebs/internal/callerpublication"
	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/recovery"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
	reposync "github.com/bmeddeb/phebs/internal/sync"
	"gopkg.in/yaml.v3"
)

func TestPostgresReloadRetirement(t *testing.T) {
	for _, backend := range []string{"postgresql", "surrealdb"} {
		t.Run(backend, func(t *testing.T) { checkConnectionRetirement(t, backend) })
	}
}

func openRetirementStore(t *testing.T, cfg config.Config) (*serveDeps, string) {
	t.Helper()
	raw, err := yaml.Marshal(cfg)
	requireACL(t, err)
	d, path := newReloadDeps(t, string(raw))
	digest := recovery.ConfigDigest(raw)
	if cfg.Storage.Postgres != nil {
		d.st, err = postgres.OpenServer(t.Context(), cfg.Storage, cfg.Server.DataDir, digest)
	} else {
		d.st, err = store.OpenLocalWithConfig(t.Context(), cfg.Server.DataDir, digest)
	}
	requireACL(t, err)
	d.serviceRuntime = &serviceRuntimeController{store: d.st}
	d.callerPublications = callerpublication.NewRegistry(callerexecute.Root(cfg.Server.DataDir))
	d.retirement = newConnectionRetirement(d.cfg)
	return d, path
}

// Interrupt a successful mirror and index handoff just before membership
// publication. A previous success for this same name cannot cover it.
type failedMembershipStore struct{ serveStore }

func (s failedMembershipStore) SetRepoConnections(context.Context, string, []string) error {
	return errors.New("interrupted membership")
}

func checkConnectionRetirement(t *testing.T, backend string) {
	ctx := t.Context()
	cfg := config.Config{Sync: config.Sync{CleanupOrphans: true}}
	cfg.Server.DataDir = t.TempDir()
	if backend == "postgresql" {
		cfg.Storage = reloadPostgresStorage(t, "phebs_retire")
	}
	d, path := openRetirementStore(t, cfg)
	defer func() {
		if d != nil {
			requireACL(t, d.st.Close(context.Background()))
		}
	}()
	origin := permissionOrigin(t, "Owned")
	repo, err := reposync.RepoName(origin)
	requireACL(t, err)
	dir := reposync.RepoDir(cfg.Server.DataDir, repo)
	a := config.Connection{Name: "first", Type: "git", URL: origin}
	b := config.Connection{Name: "second", Type: "git", URL: origin}
	reload := func(conns ...config.Connection) reloadResult {
		t.Helper()
		cfg.Connections = conns
		raw, err := yaml.Marshal(cfg)
		requireACL(t, err)
		rewriteReloadConfig(t, path, string(raw))
		result, err := reloadServeConfig(ctx, d)
		requireACL(t, err)
		return result
	}
	run := func(wantSuccess bool) {
		t.Helper()
		j, err := d.st.ClaimJob(ctx, store.JobSync, "retire")
		requireACL(t, err)
		requireACL(t, d.st.SetJobStatus(ctx, *j, store.StatusRunning, ""))
		err = d.syncConnection(ctx, *j)
		if wantSuccess {
			requireACL(t, err)
			requireACL(t, d.st.SetJobStatus(ctx, *j, store.StatusDone, ""))
		} else {
			if err == nil {
				t.Fatal("missing replacement unexpectedly succeeded")
			}
			requireACL(t, d.st.SetJobStatus(ctx, *j, store.StatusFailed, "fixture"))
		}
	}
	who := []string{"host:alice"}
	assertOwned := func(want ...string) {
		t.Helper()
		names, err := d.st.GetRepoConnections(ctx, repo)
		requireACL(t, err)
		slices.Sort(names)
		if !slices.Equal(names, want) {
			t.Fatalf("claims %v want %v", names, want)
		}
		allowed, err := d.st.ListPermittedRepos(ctx, who)
		requireACL(t, err)
		if !slices.Equal(allowed, []string{repo}) {
			t.Fatalf("lost grant: %v", allowed)
		}
		_, err = os.Stat(dir)
		requireACL(t, err)
	}
	discovery := func(pending, failed int, cleanup string) {
		t.Helper()
		s := d.reloadStatusSnapshot()
		p := s.Reconciliation
		if p == nil || p.Generation != s.ActiveGeneration || p.PendingDiscovery != pending || p.FailedDiscovery != failed || p.DiscoveryRunning || p.Cleanup != cleanup {
			t.Fatalf("want pending=%d failed=%d cleanup=%s, got %+v", pending, failed, cleanup, p)
		}
	}
	reload(a, b)
	discovery(2, 0, "waiting_discovery")
	run(true)
	discovery(1, 0, "waiting_discovery")
	run(true)
	discovery(0, 0, "pending")
	requireACL(t, d.st.SetRepoPermissions(ctx, repo, who))
	assertOwned(a.Name, b.Name)
	reload(b)
	requireACL(t, d.retireConnections(ctx))
	assertOwned(b.Name)
	discovery(0, 0, "idle")
	// A partial refresh must invalidate the prior proof, even if the
	// connection definition itself did not change.
	realStore := d.st
	d.st = failedMembershipStore{realStore}
	requireACL(t, store.EnqueuePending(ctx, d.st, store.JobSync, b.Name, false))
	run(false)
	d.st = realStore
	discovery(1, 1, "waiting_discovery")
	if d.retirement.complete[b.Name] != 0 {
		t.Fatal("partial listing retained previous discovery proof")
	}
	assertOwned(b.Name)
	requireACL(t, reposync.FetchHandler(d.snapshots, d.st)(ctx, store.Job{Target: repo}))

	// A failed replacement cannot authorize deletion, even when a second
	// connection has published a successful, unrelated discovery.
	bad := config.Connection{Name: "replacement", Type: "git", URL: "file://" + t.TempDir() + "/missing"}
	reload(bad)
	discovery(1, 0, "waiting_discovery")
	run(false)
	discovery(1, 1, "waiting_discovery")
	requireACL(t, d.retireConnections(ctx))
	assertOwned()
	other := config.Connection{Name: "other", Type: "git", URL: permissionOrigin(t, "Other")}
	reload(bad, other)
	run(true)
	discovery(1, 1, "waiting_discovery")
	requireACL(t, d.retireConnections(ctx))
	assertOwned()

	// Shutdown interrupts the drain. Simulate a late old reader committing
	// a stale claim and enqueuing work after the reload's first cancellation.
	old := serveReloadDrainTimeout
	serveReloadDrainTimeout = 15 * time.Millisecond
	defer func() { serveReloadDrainTimeout = old }()
	_, release := d.snapshots.Acquire()
	defer release()
	replacement := config.Connection{Name: "replacement", Type: "git", URL: origin}
	if result := reload(replacement); result.Drain != "incomplete" {
		t.Fatal("expected held reader")
	}
	requireACL(t, d.st.SetRepoConnections(ctx, other.Name, []string{repo}))
	requireACL(t, store.EnqueuePending(ctx, d.st, store.JobSync, other.Name, false))
	shutdown, cancel := context.WithCancel(ctx)
	d.ctx = shutdown
	done := make(chan struct{})
	go func() { defer close(done); d.runConnectionRetirement() }()
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("retirement did not stop")
	}
	release()
	assertOwned(other.Name)
	requireACL(t, d.st.Close(context.Background()))
	d = nil

	d, path = openRetirementStore(t, cfg)
	discovery(1, 0, "waiting_discovery")
	if s := d.reloadStatusSnapshot(); s.ActiveGeneration != 1 || s.LastAttempt != nil || s.Reconciliation.CleanupRetries != 0 {
		t.Fatal("restart retained prior progress")
	}
	requireACL(t, recoverConnections(ctx, d.st, d.cfg))
	_, err = reposync.AuditBeforeDiscovery(ctx, d.st, cfg.Server.DataDir, true, d.callerPublications)
	requireACL(t, err)
	requireACL(t, d.retireConnections(ctx))
	assertOwned()
	requireACL(t, reposync.EnqueueMissing(ctx, d.st, d.cfg))
	run(true)
	requireACL(t, d.retireConnections(ctx))
	assertOwned(replacement.Name)
	discovery(0, 0, "idle")
	if _, err := d.st.ClaimJob(ctx, store.JobSync, "extra"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("obsolete work survived restart: %v", err)
	}

	// No successor job can drive cleanup after removal of the last source.
	reload()
	requireACL(t, d.retireConnections(ctx))
	if _, err := d.st.GetRepo(ctx, repo); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("orphan survived: %v", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("mirror survived: %v", err)
	}
	allowed, err := d.st.ListPermittedRepos(ctx, who)
	requireACL(t, err)
	if len(allowed) != 0 {
		t.Fatal("orphan grant survived")
	}
	checkOrphanPass(t, d, path, cfg)
}

// Force a stable order on both stores and fail only the first ownership
// read. The raw store error must not cross the process log boundary.
type orphanFailureStore struct {
	serveStore
	blocked  string
	attempts int
}

// The digest publisher is an optional capability outside serveStore.
func (s *orphanFailureStore) UpdateServerConfigDigest(ctx context.Context, digest string) error {
	if server, ok := s.serveStore.(serverDigestPublisher); ok {
		return server.UpdateServerConfigDigest(ctx, digest)
	}
	return s.serveStore.(localDigestPublisher).UpdateLocalConfigDigest(digest)
}

func (s *orphanFailureStore) RepoStatuses(ctx context.Context) ([]store.RepoStatus, error) {
	rows, err := s.serveStore.RepoStatuses(ctx)
	slices.SortFunc(rows, func(a, b store.RepoStatus) int { return strings.Compare(a.Name, b.Name) })
	return rows, err
}
func (s *orphanFailureStore) GetRepoConnections(ctx context.Context, name string) ([]string, error) {
	if name == s.blocked {
		s.attempts++
		return nil, errors.New("private ownership detail")
	}
	return s.serveStore.GetRepoConnections(ctx, name)
}

// The completion diagnostic is outside both the index and reload locks.
// Pause exactly there to publish a rollback before the next row.
type orphanProgress struct {
	match   string
	deleted chan struct{}
	resume  <-chan struct{}
}

func (p orphanProgress) Write(raw []byte) (int, error) {
	if strings.Contains(string(raw), p.match) {
		close(p.deleted)
		<-p.resume
	}
	return len(raw), nil
}

func checkOrphanPass(t *testing.T, d *serveDeps, path string, cfg config.Config) {
	ctx := t.Context()
	const first = "example.com/team/first"
	const second = "example.com/team/second"
	put := func(name string) {
		t.Helper()
		requireACL(t, d.st.UpsertRepo(ctx, store.Repo{Name: name, CloneURL: "https://" + name + ".git", DefaultBranch: "main"}))
	}
	put(first)
	put(second)
	st := &orphanFailureStore{serveStore: d.st, blocked: first}
	d.st = st
	logs := &lockedBuffer{}
	previous := log.Writer()
	log.SetOutput(logs)
	defer log.SetOutput(previous)
	requireACL(t, d.retireConnections(ctx))
	if _, err := st.GetRepo(ctx, second); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("later orphan survived: %v", err)
	}
	if row, err := st.GetRepo(ctx, first); err != nil || row.Deleting {
		t.Fatalf("failed orphan was hidden: %v", err)
	}
	if got := logs.String(); !strings.Contains(got, "repo=\""+first+"\" reason=read_ownership") || strings.Contains(got, "private ownership detail") {
		t.Fatalf("unsafe or uninformative diagnostic: %s", got)
	}
	retry := d.retirement.failures[first]
	if p := d.reloadStatusSnapshot().Reconciliation; p.Cleanup != "retrying" || p.CleanupRetries != 1 || p.CleanupRemaining != 0 || p.RetryAt == nil || !p.RetryAt.Equal(retry.after) {
		t.Fatalf("orphan retry: %+v", p)
	}
	if retry.delay != syncRetryInterval {
		t.Fatalf("first delay %v", retry.delay)
	}
	// A sync wake cannot bypass the deadline. Expire it without sleeping.
	requireACL(t, d.retireConnections(ctx))
	if st.attempts != 1 {
		t.Fatalf("early retry: %d attempts", st.attempts)
	}
	retry.after = time.Time{}
	d.retirement.failures[first] = retry
	requireACL(t, d.retireConnections(ctx))
	if st.attempts != 2 || d.retirement.failures[first].delay != 2*syncRetryInterval {
		t.Fatalf("missing backoff: %v", d.retirement.failures)
	}
	st.blocked = ""
	d.retirement.failures[first] = orphanRetry{}
	put(second)

	// Restoring the second connection must stop the old pass, even though
	// this generation has no claim for it yet.
	cfg.Connections = []config.Connection{{Name: "restored", Type: "git", URL: "https://" + second + ".git"}}
	raw, err := yaml.Marshal(cfg)
	requireACL(t, err)
	rewriteReloadConfig(t, path, string(raw))
	resume, release := context.WithCancel(ctx)
	defer release()
	progress := orphanProgress{match: "deleted repo=\"" + first + "\"", deleted: make(chan struct{}), resume: resume.Done()}
	log.SetOutput(progress)
	done := make(chan error, 1)
	go func() { done <- d.retireConnections(ctx) }()
	select {
	case <-progress.deleted:
	case err := <-done:
		t.Fatalf("pass ended before first deletion: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("first deletion did not finish")
	}
	if p := d.reloadStatusSnapshot().Reconciliation; p.Cleanup != "running" || p.CleanupRemaining != 1 || p.CleanupRetries != 0 || p.RetryAt != nil {
		t.Fatalf("between deletions: %+v", p)
	}
	reloaded := make(chan error, 1)
	go func() { _, err := reloadServeConfig(ctx, d); reloaded <- err }()
	select {
	case err := <-reloaded:
		release()
		requireACL(t, <-done)
		requireACL(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("reload blocked between deletions")
	}
	if p := d.reloadStatusSnapshot().Reconciliation; p.Cleanup != "waiting_discovery" || p.PendingDiscovery != 1 || p.CleanupRemaining != 0 || p.Retirement != "pending" {
		t.Fatalf("stale pass overwrote rollback: %+v", p)
	}
	if _, err := st.GetRepo(ctx, first); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("first deletion not committed: %v", err)
	}
	if row, err := st.GetRepo(ctx, second); err != nil || row.Deleting {
		t.Fatalf("rollback failed to protect second repository: %v", err)
	}
}
