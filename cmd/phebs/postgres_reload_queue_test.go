//go:build postgresintegration

package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/indexer"
	"github.com/bmeddeb/phebs/internal/recovery"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
	reposync "github.com/bmeddeb/phebs/internal/sync"
	"gopkg.in/yaml.v3"
)

func TestPostgresReloadRevisionReconciliation(t *testing.T) {
	checkRevisionReconciliation(t, reloadPostgresStorage(t, "phebs_reload_revisions"))
}

// Hold the sync after it has acquired its generation, before taking the
// repository lock. An index of the same checkout can then be in progress.
type heldSyncSource struct {
	config.Source
	entered chan struct{}
	resume  <-chan struct{}
}

func (s heldSyncSource) Acquire() (*config.Snapshot, func()) {
	snap, release := s.Source.Acquire()
	close(s.entered)
	<-s.resume
	return snap, release
}

func TestPostgresReloadQueue(t *testing.T) {
	for _, backend := range []string{"postgresql", "surrealdb"} {
		t.Run(backend, func(t *testing.T) { checkReloadQueue(t, backend) })
	}
}

func checkReloadQueue(t *testing.T, backend string) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	cfg := config.Config{}
	cfg.Server.DataDir = t.TempDir()
	if backend == "postgresql" {
		cfg.Storage = reloadPostgresStorage(t, "phebs_reload_queue")
	}
	header, err := yaml.Marshal(cfg)
	requireACL(t, err)
	d, path := newReloadDeps(t, string(header))
	digest := recovery.ConfigDigest(header)
	if backend == "postgresql" {
		d.st, err = postgres.OpenServer(ctx, cfg.Storage, cfg.Server.DataDir, digest)
	} else {
		d.st, err = store.OpenLocalWithConfig(ctx, cfg.Server.DataDir, digest)
	}
	requireACL(t, err)
	defer func() { _ = d.st.Close(context.Background()) }()
	original := permissionOrigin(t, "Initial")
	intermediate := permissionOrigin(t, "Intermediate")
	final := permissionOrigin(t, "Final")
	reload := func(url string) reloadResult {
		t.Helper()
		cfg.Connections = []config.Connection{{Name: "source", Type: "git", URL: url}}
		raw, err := yaml.Marshal(cfg)
		requireACL(t, err)
		rewriteReloadConfig(t, path, string(raw))
		r, err := reloadServeConfig(ctx, d)
		requireACL(t, err)
		return r
	}
	claim := func(kind store.JobKind) store.Job {
		t.Helper()
		j, err := d.st.ClaimJob(ctx, kind, "reload-test")
		requireACL(t, err)
		requireACL(t, d.st.SetJobStatus(ctx, *j, store.StatusRunning, ""))
		return *j
	}
	finish := func(j store.Job) {
		t.Helper()
		requireACL(t, d.st.SetJobStatus(ctx, j, store.StatusDone, ""))
	}

	reload(original)
	first := claim(store.JobSync)
	syncJob := reposync.Handler(d.snapshots, d.st)
	requireACL(t, syncJob(ctx, first))
	finish(first)
	index := claim(store.JobIndex)
	requireACL(t, store.EnqueuePending(ctx, d.st, store.JobSync, "source", false))
	running := claim(store.JobSync)

	bin, err := indexer.FindBinary()
	requireACL(t, err)
	syncEntered, indexEntered := make(chan struct{}), make(chan struct{})
	pause, resume := context.WithCancel(ctx)
	defer resume()
	source := heldSyncSource{d.snapshots, syncEntered, pause.Done()}
	ix := indexer.Indexer{Snapshots: d.snapshots, Store: d.st, DataDir: cfg.Server.DataDir, Bin: bin}
	var pauseOnce sync.Once
	ix.AdmitDerived = func(ctx context.Context, _ int64) error {
		pauseOnce.Do(func() { close(indexEntered) })
		<-pause.Done()
		return ctx.Err()
	}
	completed := make(chan error, 2)
	go func() { completed <- reposync.Handler(source, d.st)(ctx, running) }()
	go func() { completed <- ix.Handle(ctx, index) }()
	for _, entered := range []chan struct{}{syncEntered, indexEntered} {
		select {
		case <-entered:
		case err := <-completed:
			t.Fatalf("worker exited before pause: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	prior := serveReloadDrainTimeout
	serveReloadDrainTimeout = 25 * time.Millisecond
	defer func() { serveReloadDrainTimeout = prior }()
	for _, url := range []string{intermediate, final} {
		if r := reload(url); r.Drain != "incomplete" || r.syncs != (syncSchedule{submitted: 1}) {
			t.Fatalf("lost successor during active work: %+v", r)
		}
	}
	if r := reload(final); r.syncs != (syncSchedule{}) {
		t.Fatal("unchanged reload submitted work")
	}
	resume()
	requireACL(t, <-completed)
	requireACL(t, <-completed)
	finish(running)
	finish(index)
	// The old claim still exists. It cannot authorize the new source's
	// credentials for the old checkout, even before the next sync runs.
	fetch := reposync.FetchHandler(d.snapshots, d.st)
	if err := fetch(ctx, store.Job{Target: index.Target}); !store.IsTerminal(err) {
		t.Fatalf("reused name did not fence old clone: %v", err)
	}
	successor := claim(store.JobSync)
	if successor.Target != "source" || successor.Force {
		t.Fatal("unexpected successor")
	}
	requireACL(t, syncJob(ctx, successor))
	finish(successor)
	if _, err := d.st.ClaimJob(ctx, store.JobSync, "unexpected"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("duplicate sync successor: %v", err)
	}
	name, err := reposync.RepoName(final)
	requireACL(t, err)
	claims, err := d.st.GetRepoConnections(ctx, name)
	requireACL(t, err)
	if len(claims) != 1 || claims[0] != "source" {
		t.Fatalf("final claims %v", claims)
	}
	skipped, err := reposync.RepoName(intermediate)
	requireACL(t, err)
	if _, err := d.st.GetRepo(ctx, skipped); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("intermediate checkout persisted: %v", err)
	}

	// Retiring the final connection must cancel its pending successor only.
	requireACL(t, store.EnqueuePending(ctx, d.st, store.JobSync, "source", false))
	claimed := claim(store.JobSync)
	requireACL(t, store.EnqueuePending(ctx, d.st, store.JobSync, "source", false))
	cfg.Connections = []config.Connection{}
	raw, err := yaml.Marshal(cfg)
	requireACL(t, err)
	rewriteReloadConfig(t, path, string(raw))
	removed, err := reloadServeConfig(ctx, d)
	requireACL(t, err)
	if removed.syncs != (syncSchedule{canceled: 1}) {
		t.Fatalf("retirement: %+v", removed.syncs)
	}
	page, err := d.st.ListJobsPage(ctx, store.JobPageQuery{Kind: store.JobSync, Status: store.StatusCanceled, Limit: 16})
	requireACL(t, err)
	if len(page.Jobs) != 1 || page.Jobs[0].Target != "source" || page.Jobs[0].Error != "connection removed" {
		t.Fatalf("cancellation history: %+v", page)
	}
	if _, err := d.st.ClaimJob(ctx, store.JobSync, "unexpected"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("obsolete successor: %v", err)
	}
	err = syncJob(ctx, claimed)
	if !store.IsTerminal(err) {
		t.Fatalf("retired sync would retry: %v", err)
	}
	requireACL(t, d.st.SetJobStatus(ctx, claimed, store.StatusFailed, err.Error()))
	if r := reload(final); r.syncs != (syncSchedule{submitted: 1}) {
		t.Fatalf("name reuse: %+v", r.syncs)
	}
	readded := claim(store.JobSync)
	requireACL(t, syncJob(ctx, readded))
	finish(readded)
}
