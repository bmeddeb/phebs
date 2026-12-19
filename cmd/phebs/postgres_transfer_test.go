//go:build postgresintegration

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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
	now := time.Now().UTC()
	_, err = db.CreateFirstUser(ctx, store.User{ID: "admin", Email: "fixture@example.invalid", NormalizedEmail: "fixture@example.invalid", PasswordHash: "private-hash", CreatedAt: now})
	must(err)
	_, err = db.UpsertOIDCUser(ctx, "https://issuer.invalid", "private-subject", "reader@example.invalid", "reader@example.invalid", "reader", true)
	must(err)
	_, err = db.CreateAPIKey(ctx, store.APIKey{ID: "key", UserID: "admin", Name: "fixture", Prefix: "private", Hash: "private-key-hash", CreatedAt: now})
	must(err)
	_, err = db.CreateAPIKey(ctx, store.APIKey{ID: "retired", UserID: "admin", Name: "retired", Prefix: "old", Hash: "private-old-hash", CreatedAt: now})
	must(err)
	must(db.RevokeAPIKey(ctx, "retired", "admin", now))
	must(db.CommitAuthSession(ctx, "private-session", []byte{0, 1, 255}, now.Add(time.Hour)))
	must(db.AppendAuditEvent(ctx, store.AuditEvent{Action: "login", ActorID: "admin", CreatedAt: now}))
	must(db.RecordUsageEvent(ctx, store.UsageEvent{Kind: "search", Repos: []string{repo}, CreatedAt: now}))
	must(db.SetRepoConnections(ctx, "fixture", []string{repo}))
	grants := make([]string, 300)
	for i := range grants {
		grants[i] = fmt.Sprintf("group-%03d", i)
	}
	must(db.SetRepoPermissions(ctx, repo, grants))
	_, err = db.CreateJob(ctx, store.JobIndex, repo)
	must(err)
	_, err = db.ClaimJob(ctx, store.JobIndex, "worker")
	must(err)
	_, err = db.BeginExtractionRun(ctx, store.ExtractionScope{Repository: repo, Commit: strings.Repeat("a", 40), Domain: "proto-contract"}, "fixture")
	must(err)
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
	// Byte-for-byte source custody, including SurrealKV and the child secret.
	fingerprint := func() [32]byte {
		t.Helper()
		h := sha256.New()
		must(filepath.WalkDir(source.Server.DataDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintf(h, "%q %d %d\n", path, info.Mode(), info.Size()); err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			defer func() { _ = f.Close() }()
			_, err = io.Copy(h, f)
			return err
		}))
		return [32]byte(h.Sum(nil))
	}
	before := fingerprint()
	rehearse := func() error {
		output.Reset()
		return preflightPostgresTransfer(ctx, []string{"-config", from, "-target-config", to, "-backup", backupDir, "-rehearse"}, &output)
	}
	assertUnused := func() {
		t.Helper()
		checkID, err := postgres.InspectTransferTarget(ctx, dest.Storage)
		must(err)
		entries, err := os.ReadDir(dest.Server.DataDir)
		must(err)
		if report.Target != checkID || len(entries) != 0 {
			t.Fatal("transfer changed target")
		}
	}
	exec := func(sql string) { t.Helper(); _, err := admin.Exec(ctx, sql); must(err) }
	rejectRehearsal := func(expected string) {
		t.Helper()
		err := rehearse()
		if err == nil || !strings.Contains(err.Error(), expected) || strings.Contains(err.Error(), "private") || output.Len() != 0 {
			t.Fatalf("expected safe failure at %s", expected)
		}
		assertUnused()
	}
	// Reject a partially loaded page, then a silent mutation after COPY.
	exec(`CREATE FUNCTION phebs.reject_page() RETURNS trigger LANGUAGE plpgsql AS $$
    BEGIN IF (SELECT count(*) FROM phebs.repo_permission)>128 THEN RAISE EXCEPTION 'private-trigger'; END IF; RETURN NULL; END $$;
    CREATE TRIGGER reject_page AFTER INSERT ON phebs.repo_permission FOR EACH STATEMENT EXECUTE FUNCTION phebs.reject_page()`)
	rejectRehearsal("repo_permission: copy rejected")
	exec("DROP TRIGGER reject_page ON phebs.repo_permission; DROP FUNCTION phebs.reject_page()")
	exec(`CREATE FUNCTION phebs.change_hash() RETURNS trigger LANGUAGE plpgsql AS $$
    BEGIN IF NEW.id='key' THEN NEW.hash:='private-overwrite'; END IF; RETURN NEW; END $$;
    CREATE TRIGGER change_hash BEFORE INSERT ON phebs.api_key FOR EACH ROW EXECUTE FUNCTION phebs.change_hash()`)
	rejectRehearsal("api_key: mismatched hash")
	exec("DROP TRIGGER change_hash ON phebs.api_key; DROP FUNCTION phebs.change_hash()")
	// Independent check of the source-to-target mapping before rollback.
	exec(`CREATE FUNCTION phebs.verify_transfer() RETURNS trigger LANGUAGE plpgsql AS $$
    BEGIN IF NEW.status<>'canceled' OR NEW.lease<>'' OR NEW.finished_at IS NULL
    OR NOT EXISTS(SELECT FROM phebs.auth_user WHERE id='admin' AND password_hash='private-hash' AND is_admin)
    OR NOT EXISTS(SELECT FROM phebs.auth_user WHERE oidc_issuer='https://issuer.invalid' AND oidc_subject='private-subject')
    OR NOT EXISTS(SELECT FROM phebs.api_key WHERE id='key' AND user_id='admin' AND hash='private-key-hash')
    OR NOT EXISTS(SELECT FROM phebs.api_key WHERE id='retired' AND revoked_at IS NOT NULL)
    OR NOT EXISTS(SELECT FROM phebs.auth_session WHERE token_hash='private-session' AND data=decode('0001ff','hex') AND expiry[1]>0)
    OR (SELECT count(*) FROM phebs.repo_permission)<>300
    THEN RAISE EXCEPTION 'bad transfer'; END IF; RETURN NEW; END $$;
    CREATE TRIGGER verify_transfer BEFORE INSERT ON phebs.job FOR EACH ROW EXECUTE FUNCTION phebs.verify_transfer()`)
	must(rehearse())
	assertUnused()
	first := output.String()
	must(rehearse())
	if output.String() != first {
		t.Fatal("unstable rehearsal report")
	}
	exec("DROP TRIGGER verify_transfer ON phebs.job; DROP FUNCTION phebs.verify_transfer()")
	t.Log("second grant page failure and silent key mutation rolled back, identical retry verified OIDC, credentials, sessions and retired lease")
	var result transferPreflight
	must(json.Unmarshal(output.Bytes(), &result))
	if result.TransferReport == nil || result.Rewrites != (postgres.TransferRewrites{JobsCanceled: 1, RunsAborted: 1, AttemptsAborted: 1}) {
		t.Fatalf("missing or incorrect transfer rewrites: %+v", result.TransferReport)
	}
	if result.Operation != "rehearse-rollback" || len(result.Owners) != 29 || len(result.Pending) == 0 || len(result.Excluded) == 0 {
		t.Fatal("missing owner report")
	}
	for _, name := range []string{"auth_setup", "auth_user", "auth_session", "api_key", "repo", "repo_connection", "repo_permission", "audit_event", "usage_event", "job"} {
		total := result.Owners[name]
		rows, pages := int64(1), int64(1)
		if name == "auth_user" || name == "api_key" {
			rows = 2
		}
		if name == "repo_permission" {
			rows, pages = 300, 3
		}
		if total.Rows != rows || total.Pages != pages || len(total.SHA256) != 71 {
			t.Fatalf("wrong transfer totals for %s", name)
		}
	}
	for _, secret := range []string{"private", "reader@example.invalid", "issuer.invalid", repo, "group-", "fixture", source.Server.DataDir} {
		if strings.Contains(output.String(), secret) {
			t.Fatal("leaked transfer data")
		}
	}
	if before != fingerprint() {
		t.Fatal("source bytes or permissions changed")
	}
	t.Log("source bytes and permissions unchanged across failure and success")
	t.Log("rollback report", output.String())
	assertUnused()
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
	key, err := db.GetAPIKey(ctx, "key")
	must(err)
	if key.Hash != "private-key-hash" {
		t.Fatal("source key changed")
	}
	session, ok, err := db.FindAuthSession(ctx, "private-session", now)
	must(err)
	if !ok || !bytes.Equal(session, []byte{0, 1, 255}) {
		t.Fatal("source session changed")
	}
	exec("DELETE FROM phebs.job WHERE target='existing'")
	must(db.SetRepoPermissions(ctx, repo, []string{"later"}))
	must(db.Close(ctx))
	db = nil
	if err := rehearse(); err == nil || !strings.Contains(err.Error(), "differs from backup") || output.Len() != 0 {
		t.Fatalf("stale backup: %v", err)
	}
	assertUnused()
	t.Log("source reopened with original credentials and session, later ACL change invalidated backup")
}
