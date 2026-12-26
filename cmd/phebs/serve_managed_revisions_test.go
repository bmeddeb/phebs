package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/focusedindex"
)

const editRepo = "example.com/acme/project"

func managedFixture(t *testing.T, dir string) (*serveDeps, string) {
	t.Helper()
	raw := fmt.Sprintf("server: {data_dir: %q}\nmanaged_revisions: [%s]\nconnections:\n  - name: origin\n    type: git\n    url: https://%s\n", dir, editRepo, editRepo)
	d, path := newReloadDeps(t, raw)
	st := reloadStoreOf(d)
	st.claims = map[string][]string{editRepo: {"origin"}}
	if err := d.loadManagedRevisions(); err != nil {
		t.Fatal(err)
	}
	d.snapshots = config.NewSnapshots(d.cfg)
	return d, path
}

func startEditLoop(t *testing.T, d *serveDeps) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	d.ctx = ctx
	done := make(chan struct{})
	go func() {
		defer close(done)
		reloadLoop(ctx, d, nil, reloadServeConfig)
	}()
	t.Cleanup(func() { cancel(); <-done })
}

func TestManagedRevisionsConcurrencyAndReload(t *testing.T) {
	dir := t.TempDir()
	d, path := managedFixture(t, dir)
	startEditLoop(t, d)
	old := d.snapshots.Current()
	token := d.managed.editToken(editRepo, 1)
	if token == "" || d.managed.editToken("other", 1) != "" {
		t.Fatal("unexpected ownership")
	}
	if _, err := d.saveRepoRevisions(t.Context(), "other", 1, token, nil); !errors.Is(err, api.ErrRevisionForbidden) {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var results [2]api.RevisionSaveResult
	var errs [2]error
	for i := range results {
		wg.Go(func() {
			results[i], errs[i] = d.saveRepoRevisions(t.Context(), editRepo, 1, token, map[string]string{"stable": fmt.Sprintf("refs/tags/v%d", i)})
		})
	}
	wg.Wait()
	winner := 0
	if errs[0] != nil {
		winner = 1
	}
	if errs[winner] != nil || !errors.Is(errs[1-winner], api.ErrRevisionConflict) ||
		results[winner] != (api.RevisionSaveResult{Version: 2, Scheduling: "scheduled"}) {
		t.Fatalf("results=%v errors=%v", results, errs)
	}
	active := d.snapshots.Current()
	want := fmt.Sprintf("refs/tags/v%d", winner)
	if old.Config.Revisions[editRepo] != nil || active.Config.Revisions[editRepo]["stable"] != want {
		t.Fatal("snapshot disagreement")
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != string(d.rawConfig) {
		t.Fatal("operator YAML changed")
	}
	if result, err := d.saveRepoRevisions(t.Context(), editRepo, 2, d.managed.editToken(editRepo, 2), active.Config.Revisions[editRepo]); err != nil || result.Scheduling != "unchanged" || result.Version != 2 {
		t.Fatal(result, err)
	}
	if len(reloadStoreOf(d).fetches) != 1 {
		t.Fatal("wrong number of submissions")
	}
	if status := d.reloadStatusSnapshot(); status.LastAttempt != nil || status.LastRevisionChange == nil || status.LastRevisionChange.Scheduling != "scheduled" {
		t.Fatalf("reload monitor %+v", status)
	}
	rewriteReloadConfig(t, path, string(d.rawConfig)+"\n# comment\n")
	if result, err := reloadServeConfig(t.Context(), d); err != nil || !result.Changes.Empty() || d.snapshots.Current().Config.Revisions[editRepo]["stable"] != want {
		t.Fatal(result, err)
	}
	rewriteReloadConfig(t, path, string(d.rawConfig)+"\nrevisions:\n  "+editRepo+": {stable: refs/heads/main}\n")
	if _, err := reloadServeConfig(t.Context(), d); err == nil || d.snapshots.Current().Generation != 3 {
		t.Fatal("inline conflict accepted")
	}
	restarted, _ := managedFixture(t, dir)
	startEditLoop(t, restarted)
	if restarted.snapshots.Current().Config.Revisions[editRepo]["stable"] != want {
		t.Fatal("lost rules on restart")
	}
	if _, err := restarted.saveRepoRevisions(t.Context(), editRepo, 1, token, nil); !errors.Is(err, api.ErrRevisionConflict) {
		t.Fatal("accepted pre-restart version", err)
	}
	res, err := restarted.saveRepoRevisions(t.Context(), editRepo, 1, restarted.managed.editToken(editRepo, 1), nil)
	if err != nil || res.Scheduling != "scheduled" || len(reloadStoreOf(restarted).indexes) != 1 {
		t.Fatal(res, err)
	}
	_, refs, err := config.ReadManagedRevisions(dir)
	if err != nil || len(refs) != 0 {
		t.Fatal(refs, err)
	}
}

func TestManagedRevisionsBackupAndFailedPublication(t *testing.T) {
	dir := t.TempDir()
	d, _ := managedFixture(t, dir)
	startEditLoop(t, d)
	current := d.snapshots.Current()
	release, err := focusedindex.AcquireBackupLock(t.Context(), filepath.Join(dir, "index"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	save := func(ctx context.Context) error {
		_, err := d.saveRepoRevisions(ctx, editRepo, 1, d.managed.editToken(editRepo, 1), map[string]string{"stable": "refs/heads/main"})
		return err
	}
	err = save(ctx)
	release()
	if err == nil || d.snapshots.Current() != current {
		t.Fatal("published across exclusive backup")
	}
	sidecar := filepath.Join(dir, config.ManagedRevisionsFile)
	if err := os.WriteFile(sidecar, []byte("foreign"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := save(t.Context()); err == nil || d.snapshots.Current() != current {
		t.Fatal("overwrote foreign content")
	}
	if data, err := os.ReadFile(sidecar); err != nil || string(data) != "foreign" {
		t.Fatal(err)
	}
}

func TestManagedRevisionsRetry(t *testing.T) {
	d, _ := managedFixture(t, t.TempDir())
	var attempts atomic.Int32
	st := reloadStoreOf(d)
	st.submit = func(context.Context, string) error {
		if attempts.Add(1) == 1 {
			return errors.New("queue unavailable")
		}
		return nil
	}
	startEditLoop(t, d)
	res, err := d.saveRepoRevisions(t.Context(), editRepo, 1, d.managed.editToken(editRepo, 1), map[string]string{"stable": "refs/heads/main"})
	if err != nil || res.Scheduling != "deferred" || d.snapshots.Current().Generation != 2 {
		t.Fatal(res, err)
	}
	deadline := time.Now().Add(3 * syncRetryInterval)
	for time.Now().Before(deadline) {
		status := d.reloadStatusSnapshot()
		if status.PendingRevisionRetries == 0 && status.LastRevisionChange != nil && status.LastRevisionChange.Scheduling == "scheduled" && attempts.Load() == 2 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("failed browser submission was not retried")
}
