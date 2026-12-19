//go:build postgresintegration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/recovery"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"
)

func TestPostgresTransferPreflight(t *testing.T) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var source config.Config
	source.Server.DataDir = t.TempDir()
	source.Auth.BootstrapUser = config.BootstrapUser{Email: "fixture@example.invalid", Password: "private-marker"}
	configFile := func(c config.Config) string {
		t.Helper()
		data, err := yaml.Marshal(c)
		must(err)
		path := filepath.Join(t.TempDir(), "config.yaml")
		must(os.WriteFile(path, data, 0600))
		return path
	}
	from := configFile(source)
	raw, err := os.ReadFile(from)
	must(err)
	db, err := store.OpenLocalWithConfig(ctx, source.Server.DataDir, recovery.ConfigDigest(raw))
	must(err)
	defer func() {
		if db != nil {
			_ = db.Close(context.Background())
		}
	}()
	const repo = "example.invalid/offline-source"
	must(db.UpsertRepo(ctx, store.Repo{Name: repo}))
	backupDir := filepath.Join(t.TempDir(), "snapshot")
	m, err := recovery.Create(ctx, recovery.BackupOptions{Options: recovery.Options{DataDir: source.Server.DataDir, Config: raw, PhebsVersion: version}, Output: backupDir})
	must(err)

	port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
	must(err)
	dest := source
	dest.Server.DataDir = t.TempDir()
	must(os.Chmod(dest.Server.DataDir, 0700))
	dest.Storage = config.Storage{Backend: "postgresql", Postgres: &config.Postgres{Host: os.Getenv("PHEBS_TEST_SOCKET"), Database: "phebs_transfer", Port: uint16(port), MaxConns: 3}}
	to := configFile(dest)
	var output bytes.Buffer
	check := func(ctx context.Context, target string) error {
		output.Reset()
		return preflightPostgresTransfer(ctx, []string{"-config", from, "-target-config", target, "-backup", backupDir}, &output)
	}
	refuse := func(name, target string) {
		t.Helper()
		if err := check(ctx, target); err == nil || output.Len() != 0 || strings.Contains(err.Error(), "private-marker") {
			t.Fatalf("%s: unsafe preflight", name)
		}
	}
	if release, err := store.LockOfflineSource(source.Server.DataDir); err == nil {
		release()
		t.Fatal("locked running source")
	}
	refuse("live source", to)
	must(db.Close(ctx))
	db = nil
	refuse("unmigrated database", to)
	must(postgres.Migrate(ctx, dest.Storage))
	release, err := store.LockOfflineSource(source.Server.DataDir)
	must(err)
	refuse("source already locked", to)
	release()
	descriptor := filepath.Join(source.Server.DataDir, ".surreal-runtime.json")
	must(os.WriteFile(descriptor, []byte("private-marker"), 0600))
	refuse("stale runtime descriptor", to)
	must(os.Remove(descriptor))
	refuse("wrong backend", from)
	changed := dest
	changed.Sync.PollInterval = "37s"
	refuse("operator policy", configFile(changed))
	changed = dest
	changed.Server.DataDir = filepath.Join(source.Server.DataDir, "nested")
	must(os.Mkdir(changed.Server.DataDir, 0700))
	refuse("nested target", configFile(changed))
	must(os.Remove(changed.Server.DataDir))
	must(os.Chmod(dest.Server.DataDir, 0755))
	refuse("insecure target", to)
	must(os.Chmod(dest.Server.DataDir, 0700))
	file := filepath.Join(dest.Server.DataDir, "occupied")
	must(os.WriteFile(file, []byte("keep"), 0600))
	refuse("occupied target", to)
	must(os.Remove(file))
	item := filepath.Join(backupDir, recovery.DatabaseName)
	must(os.Rename(item, item+".missing"))
	refuse("missing archive", to)
	must(os.Rename(item+".missing", item))
	canceled, stop := context.WithCancel(ctx)
	stop()
	if err := check(canceled, to); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation")
	}
	must(check(ctx, to))
	var report transferPreflight
	must(json.Unmarshal(output.Bytes(), &report))
	if report.Operation != "preflight" || report.Manifest != m.ManifestSHA256 || report.Database != m.Inventory[0].SHA256 || report.Artifacts != 6 || report.Target.SchemaVersion != 19 || report.Target.Installation == "" {
		t.Fatal("missing identity in preflight")
	}
	for _, secret := range []string{"private-marker", source.Server.DataDir, dest.Storage.Postgres.Host, dest.Storage.Postgres.Database, repo} {
		if strings.Contains(output.String(), secret) {
			t.Fatal("preflight leaked private data")
		}
	}
	t.Log("verified six source artifacts against an empty schema 19 target")
	admin, err := pgx.Connect(ctx, fmt.Sprintf("host=%s port=%d dbname=phebs_transfer user=phebs_migrator sslmode=disable", dest.Storage.Postgres.Host, port))
	must(err)
	defer func() { _ = admin.Close(context.Background()) }()
	var clean bool
	must(admin.QueryRow(ctx, `SELECT identity::text=$1 AND epoch=0 AND to_regclass('phebs.restore_pending') IS NULL AND NOT EXISTS(SELECT FROM phebs.repo) FROM phebs.installation`, report.Target.Installation).Scan(&clean))
	entries, err := os.ReadDir(dest.Server.DataDir)
	must(err)
	if !clean || len(entries) != 0 {
		t.Fatal("preflight modified destination")
	}
	_, err = admin.Exec(ctx, "CREATE TABLE phebs.restore_pending(singleton boolean PRIMARY KEY)")
	must(err)
	if err := check(ctx, to); !errors.Is(err, postgres.ErrRestorePending) {
		t.Fatalf("quarantine: %v", err)
	}
	_, err = admin.Exec(ctx, "DROP TABLE phebs.restore_pending; INSERT INTO phebs.job(kind,target,created_at) VALUES('indexing_job','existing',ARRAY[1,0])")
	must(err)
	refuse("populated database", to)
	db, err = store.OpenLocal(ctx, source.Server.DataDir)
	must(err)
	got, err := db.GetRepo(ctx, repo)
	must(err)
	if got == nil || got.Name != repo {
		t.Fatal("lost source repo")
	}
	t.Log("refused live, incompatible, incomplete, quarantined and populated inputs; source reopened, destination stayed unused")
}
