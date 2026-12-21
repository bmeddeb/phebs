//go:build postgresintegration

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/focusedindex"
	"github.com/bmeddeb/phebs/internal/recovery"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"
)

func reloadPostgresStorage(t *testing.T, database string) config.Storage {
	t.Helper()
	port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
	requireACL(t, err)
	storage := config.Storage{Backend: "postgresql", Postgres: &config.Postgres{Host: os.Getenv("PHEBS_TEST_SOCKET"), Database: database, Port: uint16(port), MaxConns: 6}}
	requireACL(t, postgres.Migrate(t.Context(), storage))
	return storage
}

// Exercise the real signal handler and the independent backup client. A successful
// backup with the new bytes must not be possible just because the file changed.
func TestPostgresReloadBackup(t *testing.T) {
	for _, backend := range []string{"postgresql", "surrealdb"} {
		t.Run(backend, func(t *testing.T) { checkReloadBackup(t, backend) })
	}
}

func checkReloadBackup(t *testing.T, backend string) {
	cfg := config.Config{Auth: config.Auth{BootstrapUser: config.BootstrapUser{Email: profileEmail, Password: "integration-password", DisplayName: "Operator"}}}
	cfg.Server.DataDir = t.TempDir()
	pg := backend == "postgresql"
	if pg {
		cfg.Storage = reloadPostgresStorage(t, "phebs_reload")
	}
	srv := startProfile(t, cfg)
	original, err := os.ReadFile(srv.configPath)
	requireACL(t, err)
	requireACL(t, yaml.Unmarshal(original, &cfg))
	save := func(raw []byte) error {
		t.Helper()
		path := filepath.Join(t.TempDir(), "backup.yaml")
		requireACL(t, os.WriteFile(path, raw, 0600))
		return backup(t.Context(), []string{"-config", path, "-output", filepath.Join(t.TempDir(), "archive")})
	}
	refuse := func(raw []byte) {
		t.Helper()
		err := save(raw)
		if errors.Is(err, postgres.ErrIdentity) && pg {
			return
		}
		if !pg && err != nil && strings.Contains(err.Error(), "config digest differs") {
			return
		}
		t.Fatalf("expected backup identity mismatch, got %v", err)
	}

	cfg.Connections = []config.Connection{{Name: "extra", Type: "git", URL: permissionOrigin(t, "ReloadMarker")}}
	cfg.Revisions = config.RevisionAllowlist{"git.example.com/team/api": {"release-1": "refs/heads/release/1"}}
	candidate, err := yaml.Marshal(cfg)
	requireACL(t, err)
	requireACL(t, save(original))
	refuse(candidate)
	srv.reloadConfig(t, candidate, "connections: added extra")
	if !strings.Contains(srv.logs(), "revisions: added git.example.com/team/api") {
		t.Fatal("missing revision change")
	}
	refuse(original)
	requireACL(t, save(candidate))

	section := "sync"
	if pg {
		cfg.Storage.Postgres.MaxConns++
		section = "storage"
	} else {
		cfg.Sync.PollInterval = "3s"
	}
	rejected, err := yaml.Marshal(cfg)
	requireACL(t, err)
	srv.reloadConfig(t, rejected, "config reload rejected: restart-bound sections changed: "+section)
	refuse(rejected)
	requireACL(t, save(candidate))
	if pg {
		disconnectProfileOwner(t, srv, cfg.Storage)
		if err := save(candidate); !errors.Is(err, postgres.ErrIdentity) {
			t.Fatalf("backup after loss: %v", err)
		}
		var recovered config.Config
		requireACL(t, yaml.Unmarshal(candidate, &recovered))
		again := startProfile(t, recovered)
		current, err := os.ReadFile(again.configPath)
		requireACL(t, err)
		requireACL(t, save(current))
		again.stop(t, false)
	} else {
		srv.stop(t, false)
	}
}

// A queued export must recheck its configuration after publication. Conversely,
// an export already capturing files must keep its original identity until it
// finishes. Keep a reader across the swap to check that drain does not retain
// backup exclusion and that a stale revision cannot publish.
func TestPostgresReloadOverlap(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	dir := t.TempDir()
	storage := reloadPostgresStorage(t, "phebs_reload_overlap")
	base := config.Config{Storage: storage}
	base.Server.DataDir = dir
	header, err := yaml.Marshal(base)
	requireACL(t, err)
	d, path := newReloadDeps(t, string(header))
	old, releaseReader := d.snapshots.Acquire()
	defer releaseReader()
	digest := recovery.ConfigDigest(header)
	db, err := postgres.OpenServer(ctx, storage, dir, digest)
	requireACL(t, err)
	defer func() { _ = db.Close(context.Background()) }()
	d.st = db
	cfg := base
	cfg.Connections = []config.Connection{{Name: "fresh", Type: "github", Token: "fixture", Orgs: []string{"acme"}}}
	const repo = "git.example.com/team/api"
	cfg.Revisions = config.RevisionAllowlist{repo: {"release": "refs/heads/release"}}
	next, err := yaml.Marshal(cfg)
	requireACL(t, err)
	rewriteReloadConfig(t, path, string(next))
	validate := func(postgres.ArchiveView, []store.ServiceRuntimeSelector) error { return nil }
	capture := func([]store.ServiceRuntimeSelector) error {
		wait, stop := context.WithTimeout(ctx, 150*time.Millisecond)
		defer stop()
		_, err := reloadServeConfig(wait, d)
		if err == nil || !errors.Is(wait.Err(), context.DeadlineExceeded) || d.snapshots.Current() != old {
			return errors.New("reload crossed an active backup")
		}
		return nil
	}
	_, err = postgres.ExportArchive(ctx, storage, dir, digest, io.Discard, validate, capture)
	requireACL(t, err)

	release, err := focusedindex.AcquireMutationLock(ctx, filepath.Join(dir, "index"))
	requireACL(t, err)
	defer func() {
		if release != nil {
			release()
		}
	}()
	parent := t.TempDir()
	output := filepath.Join(parent, "archive")
	save := func(raw []byte) error {
		_, err := recovery.CreatePostgres(ctx, recovery.BackupOptions{
			Options: recovery.Options{DataDir: dir, Config: raw, PhebsVersion: "test"}, Output: output,
		}, storage)
		return err
	}
	queued := make(chan error, 1)
	go func() { queued <- save(header) }()
	for {
		staged, err := filepath.Glob(filepath.Join(parent, ".phebs-backup-*"))
		requireACL(t, err)
		if len(staged) != 0 {
			break
		}
		select {
		case err := <-queued:
			t.Fatalf("backup returned before publication: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	reloadCtx, stop := context.WithCancel(ctx)
	defer stop()
	finished := make(chan error, 1)
	go func() {
		r, err := reloadServeConfig(reloadCtx, d)
		if err == nil && (r.Generation != 2 || r.Drain != "interrupted") {
			err = fmt.Errorf("unexpected drain: %+v", r)
		}
		finished <- err
	}()
	for d.snapshots.Current() == old {
		select {
		case err := <-finished:
			t.Fatalf("reload failed before publication: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	if ok, err := d.snapshots.WithRevisions(old, repo, func() error { return errors.New("stale revision published") }); ok || err != nil {
		t.Fatal("superseded revision remained publishable")
	}
	waitForActivatedSync(t, ctx, d, db, "fresh")
	release()
	release = nil
	if err := <-queued; !errors.Is(err, postgres.ErrIdentity) {
		t.Fatalf("stale backup: %v", err)
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatal("stale backup published output")
	}
	requireACL(t, save(next))
	stop()
	requireACL(t, <-finished)
	if d.snapshots.Current().Generation != 2 || len(old.Config.Connections) != 0 {
		t.Fatal("shutdown changed a published snapshot")
	}
	releaseReader()

	// Terminate the actual lock holder after validation but immediately
	// before the owner is asked to publish. Even a comment-only edit must
	// leave both generation and backup authority fenced after session loss.
	current := d.snapshots.Current()
	rewriteReloadConfig(t, path, string(next)+"# owner changed\n")
	p := storage.Postgres
	conn, err := pgx.Connect(ctx, fmt.Sprintf("host=%s port=%d dbname=%s user=phebs_runtime sslmode=disable", p.Host, p.Port, p.Database))
	requireACL(t, err)
	defer func() { _ = conn.Close(context.Background()) }()
	called := false
	d.st = &losingReloadOwner{Store: db, before: func() { called = true; terminateProfileOwner(t, conn) }}
	if _, err := reloadServeConfig(ctx, d); err == nil || !called || d.snapshots.Current() != current {
		t.Fatalf("owner loss failed to fence publication: %v", err)
	}
	if err := db.Ready(ctx); !errors.Is(err, postgres.ErrOwnerLost) {
		t.Fatalf("lost owner admitted work: %v", err)
	}
}

type losingReloadOwner struct {
	*postgres.Store
	before func()
}

func (s *losingReloadOwner) UpdateServerConfigDigest(ctx context.Context, digest string) error {
	s.before()
	return s.Store.UpdateServerConfigDigest(ctx, digest)
}

func (srv *profileServer) reloadConfig(t *testing.T, raw []byte, want string) {
	t.Helper()
	requireACL(t, os.WriteFile(srv.configPath+".new", raw, 0600))
	requireACL(t, os.Rename(srv.configPath+".new", srv.configPath))
	prior, err := os.Stat(srv.logPath)
	requireACL(t, err)
	requireACL(t, srv.cmd.Process.Signal(syscall.SIGHUP))
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); {
		log, err := os.ReadFile(srv.logPath)
		requireACL(t, err)
		got := string(log[prior.Size():])
		if strings.Contains(got, want) && strings.HasSuffix(got, "\n") {
			return
		}
		if strings.HasSuffix(got, "\n") && (strings.Contains(got, "config reload rejected:") || strings.Contains(got, "config reload accepted gen=")) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected %q after SIGHUP", want)
}

// A server with no startup watch must discover a newly watched local checkout
// through its running workers. Keep periodic resync off throughout the test.
func TestPostgresReloadFirstWatch(t *testing.T) {
	for _, backend := range []string{"postgresql", "surrealdb"} {
		t.Run(backend, func(t *testing.T) {
			origin := permissionOrigin(t, "FirstWatchMarker")
			secure := false
			cfg := config.Config{
				Auth: config.Auth{CookieSecure: &secure, BootstrapUser: config.BootstrapUser{Email: profileEmail, Password: "integration-password", DisplayName: "Operator"}},
				Sync: config.Sync{PollInterval: "250ms", ResyncInterval: "0"},
			}
			cfg.Server.DataDir = t.TempDir()
			if backend == "postgresql" {
				cfg.Storage = reloadPostgresStorage(t, "phebs_first_watch")
			}
			srv := startProfile(t, cfg)
			_, client, _ := loginWithKey(t, srv.base, profileEmail)
			original, err := os.ReadFile(srv.configPath)
			requireACL(t, err)
			requireACL(t, yaml.Unmarshal(original, &cfg))
			cfg.Connections = []config.Connection{{Name: "checkout", Type: "git", URL: origin, Watch: true}}
			raw, err := yaml.Marshal(cfg)
			requireACL(t, err)
			srv.reloadConfig(t, raw, "connections: added checkout")
			srv.wait(t, client, "/api/search?q=SharedNeedle", "FirstWatchMarker")
			// The initial sync could have come from reload alone. Advance
			// HEAD without another signal to require a real watcher tick.
			dir := strings.TrimPrefix(origin, "file://")
			requireACL(t, os.WriteFile(filepath.Join(dir, "shared.txt"), []byte("SharedNeedle WatchedAdvance\n"), 0600))
			cmd := exec.CommandContext(t.Context(), "git", "-C", dir, "-c", "user.name=test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-am", "advance")
			requireACL(t, cmd.Run())
			srv.wait(t, client, "/api/search?q=SharedNeedle", "WatchedAdvance")
			srv.stop(t, false)
		})
	}
}
