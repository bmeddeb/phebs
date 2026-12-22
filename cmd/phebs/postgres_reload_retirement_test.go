//go:build postgresintegration

package main

import (
	"context"
	"errors"
	"os"
	"slices"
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
	reload(a, b)
	run(true)
	run(true)
	requireACL(t, d.st.SetRepoPermissions(ctx, repo, who))
	assertOwned(a.Name, b.Name)
	reload(b)
	requireACL(t, d.retireConnections(ctx))
	assertOwned(b.Name)
	// A partial refresh must invalidate the prior proof, even if the
	// connection definition itself did not change.
	realStore := d.st
	d.st = failedMembershipStore{realStore}
	requireACL(t, store.EnqueuePending(ctx, d.st, store.JobSync, b.Name, false))
	run(false)
	d.st = realStore
	if d.retirement.complete[b.Name] != 0 {
		t.Fatal("partial listing retained previous discovery proof")
	}
	assertOwned(b.Name)
	requireACL(t, reposync.FetchHandler(d.snapshots, d.st)(ctx, store.Job{Target: repo}))

	// A failed replacement cannot authorize deletion, even when a second
	// connection has published a successful, unrelated discovery.
	bad := config.Connection{Name: "replacement", Type: "git", URL: "file://" + t.TempDir() + "/missing"}
	reload(bad)
	run(false)
	requireACL(t, d.retireConnections(ctx))
	assertOwned()
	other := config.Connection{Name: "other", Type: "git", URL: permissionOrigin(t, "Other")}
	reload(bad, other)
	run(true)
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
	requireACL(t, recoverConnections(ctx, d.st, d.cfg))
	_, err = reposync.AuditBeforeDiscovery(ctx, d.st, cfg.Server.DataDir, true, d.callerPublications)
	requireACL(t, err)
	requireACL(t, d.retireConnections(ctx))
	assertOwned()
	requireACL(t, reposync.EnqueueMissing(ctx, d.st, d.cfg))
	run(true)
	requireACL(t, d.retireConnections(ctx))
	assertOwned(replacement.Name)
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
}
