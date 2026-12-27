package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/focusedindex"
	"github.com/bmeddeb/phebs/internal/store"
)

type bindingStore struct{ *reloadStore }

func (s bindingStore) RepoStatuses(context.Context) ([]store.RepoStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var rows []store.RepoStatus
	for name, owners := range s.claims {
		rows = append(rows, store.RepoStatus{Repo: store.Repo{Name: name}, Connections: slices.Clone(owners)})
	}
	return rows, s.repoErr
}

func connectionFixture(t *testing.T) (*serveDeps, *reloadStore, string) {
	t.Helper()
	t.Setenv("PRIVATE_HOST_TOKEN", "secret-for-host")
	raw := fmt.Sprintf(`server: {data_dir: %q}
connections:
  - {name: pinned, type: git, url: /srv/git/catalog}
managed_connections:
  enabled: true
  sources:
    - {name: local, type: git, url: /srv/git/catalog}
    - {name: second, type: git, url: /srv/git/other}
    - {name: work, type: github, orgs: [team], token: "$PRIVATE_HOST_TOKEN"}
`, t.TempDir())
	d, path := newReloadDeps(t, raw)
	st := reloadStoreOf(d)
	d.st = bindingStore{st}
	if err := d.loadManagedConnections(); err != nil {
		t.Fatal(err)
	}
	d.snapshots = config.NewSnapshots(d.cfg)
	d.retirement = newConnectionRetirement(d.cfg)
	return d, st, path
}

func previewBinding(t *testing.T, d *serveDeps, action string, row config.ManagedConnection) (api.ConnectionEdit, api.ConnectionPreview) {
	t.Helper()
	state, err := d.ListConnections(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(state)
	if err != nil || strings.Contains(string(raw), "secret-for-host") || strings.Contains(string(raw), "PRIVATE_HOST_TOKEN") || !state.Sources[2].Authenticated {
		t.Fatal("invalid public inventory", err)
	}
	edit := api.ConnectionEdit{Action: action, Connection: row, Version: state.Version, EditToken: state.EditToken}
	preview, err := d.PreviewConnection(t.Context(), edit)
	if err != nil || preview.PreviewToken == "" {
		t.Fatal("preview", err)
	}
	edit.PreviewToken = preview.PreviewToken
	return edit, preview
}

func TestManagedConnectionPublication(t *testing.T) {
	d, _, path := connectionFixture(t)
	startEditLoop(t, d)
	ctx := t.Context()
	row := config.ManagedConnection{Name: "catalog", Source: "local", Watch: true}
	edit, preview := previewBinding(t, d, "add", row)
	if preview.Watcher != "start" || !slices.Equal(preview.Discovered, []string{"local/srv/git/catalog"}) {
		t.Fatal(preview)
	}
	for _, change := range []func(*api.ConnectionEdit){
		func(e *api.ConnectionEdit) { e.Connection.Source = "second" },
		func(e *api.ConnectionEdit) { e.Connection.Watch = false },
		func(e *api.ConnectionEdit) {
			e.PreviewToken = d.connections.previewToken(*e, nil, time.Now().Add(-time.Minute).Unix())
		},
		func(e *api.ConnectionEdit) { e.EditToken = "another-process" },
	} {
		bad := edit
		change(&bad)
		if _, err := d.SaveConnection(ctx, bad); !errors.Is(err, api.ErrConnectionConflict) {
			t.Fatal(err)
		}
	}
	var results [2]api.SavedConnection
	var errs [2]error
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { results[i], errs[i] = d.SaveConnection(ctx, edit) })
	}
	wg.Wait()
	winner := 0
	if errs[0] != nil {
		winner = 1
	}
	if errs[winner] != nil || !errors.Is(errs[1-winner], api.ErrConnectionConflict) || results[winner].Scheduling != "scheduled" || results[winner].Version != 2 {
		t.Fatal(results, errs)
	}
	file := filepath.Join(d.cfg.Server.DataDir, config.ManagedConnectionsFile)
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("not private", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != string(d.rawConfig) {
		t.Fatal("operator YAML changed", err)
	}
	noop, _ := previewBinding(t, d, "edit", row)
	if res, err := d.SaveConnection(ctx, noop); err != nil || res.Version != 2 || res.Scheduling != "unchanged" {
		t.Fatal(res, err)
	}
	rewriteReloadConfig(t, path, string(raw)+"\n# signal\n")
	if _, err := reloadServeConfig(ctx, d); err != nil || !connectionNamed(d.snapshots.Current().Config, "catalog").Watch {
		t.Fatal("lost browser settings on reload", err)
	}
	if _, err := d.SaveConnection(ctx, noop); !errors.Is(err, api.ErrConnectionConflict) {
		t.Fatal("accepted stale generation", err)
	}
	for _, replacement := range []string{
		strings.Replace(string(raw), "name: pinned", "name: catalog", 1),
		strings.Replace(string(raw), "enabled: true", "enabled: false", 1),
		strings.Replace(string(raw), "/srv/git/other", "/srv/git/changed", 1),
	} {
		rewriteReloadConfig(t, path, replacement)
		if _, err := reloadServeConfig(ctx, d); err == nil || d.snapshots.Current().Generation != 3 {
			t.Fatal("accepted conflicting ownership or policy change", err)
		}
	}
}

func TestManagedConnectionRemovalRechecksClaims(t *testing.T) {
	d, st, _ := connectionFixture(t)
	startEditLoop(t, d)
	ctx := t.Context()
	row := config.ManagedConnection{Name: "catalog", Source: "local", Watch: true}
	edit, _ := previewBinding(t, d, "add", row)
	if _, err := d.SaveConnection(ctx, edit); err != nil {
		t.Fatal(err)
	}
	const repo = "local/srv/git/catalog"
	st.claims = map[string][]string{repo: {"catalog", "pinned"}}
	edit, p := previewBinding(t, d, "remove", row)
	if p.Watcher != "stop" || !slices.Equal(p.Shared, []string{repo}) || len(p.Released) != 0 {
		t.Fatal(p)
	}
	if _, err := d.SaveConnection(ctx, edit); !errors.Is(err, api.ErrConnectionInvalid) {
		t.Fatal("missing confirmation accepted", err)
	}
	edit.ConfirmRemove = row.Name
	st.claims[repo] = []string{"catalog", "retired"}
	if _, err := d.SaveConnection(ctx, edit); !errors.Is(err, api.ErrConnectionConflict) {
		t.Fatal("stale ownership accepted", err)
	}
	edit, p = previewBinding(t, d, "remove", row)
	if !slices.Equal(p.Released, []string{repo}) || len(p.Shared) != 0 {
		t.Fatal(p)
	}
	edit.ConfirmRemove = row.Name
	if result, err := d.SaveConnection(ctx, edit); err != nil || result.Scheduling != "retiring" || !slices.Equal(st.removals, []string{row.Name}) {
		t.Fatal(result, err)
	}
}

func TestManagedConnectionBackupAndRetry(t *testing.T) {
	d, st, _ := connectionFixture(t)
	var attempts atomic.Int32
	st.submit = func(context.Context, string) error {
		if attempts.Add(1) == 1 {
			return errors.New("temporarily unavailable")
		}
		return nil
	}
	startEditLoop(t, d)
	ctx := t.Context()
	row := config.ManagedConnection{Name: "catalog", Source: "local"}
	edit, _ := previewBinding(t, d, "add", row)
	dir := d.cfg.Server.DataDir
	release, err := focusedindex.AcquireBackupLock(ctx, filepath.Join(dir, "index"))
	if err != nil {
		t.Fatal(err)
	}
	work, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	_, err = d.SaveConnection(work, edit)
	cancel()
	release()
	if err == nil || d.snapshots.Current().Generation != 1 {
		t.Fatal("published during backup")
	}
	result, err := d.SaveConnection(ctx, edit)
	if err != nil || result.Scheduling != "deferred" || result.Version != 2 {
		t.Fatal(result, err)
	}
	deadline := time.Now().Add(3 * syncRetryInterval)
	for attempts.Load() < 2 || d.reloadStatusSnapshot().PendingSyncRetries != 0 {
		if time.Now().After(deadline) {
			t.Fatal("sync submission not retried")
		}
		time.Sleep(25 * time.Millisecond)
	}
	row.Source = "second"
	edit, _ = previewBinding(t, d, "edit", row)
	file := filepath.Join(dir, config.ManagedConnectionsFile)
	if err := os.WriteFile(file, []byte("foreign"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SaveConnection(ctx, edit); err == nil || d.snapshots.Current().Generation != 2 {
		t.Fatal("overwrote foreign content")
	}
	if raw, err := os.ReadFile(file); err != nil || string(raw) != "foreign" {
		t.Fatal("foreign content changed", err)
	}
}
