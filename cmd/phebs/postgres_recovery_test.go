//go:build postgresintegration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/auth"
	"github.com/bmeddeb/phebs/internal/config"
	phebsmcp "github.com/bmeddeb/phebs/internal/mcp"
	"github.com/bmeddeb/phebs/internal/recovery"
	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
	"github.com/jackc/pgx/v5"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"gopkg.in/yaml.v3"
)

func TestPostgresRecoveryRoundTrip(t *testing.T) {
	ctx := t.Context()
	port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
	requireACL(t, err)
	fixture, repo := profileFixture(t)
	// Keep the managed mapping separate from the live indexing fixture.
	const managedRepo = "example.com/team/managed"
	fixture.ManagedRevisions = []string{managedRepo}
	managed, err := config.EncodeManagedRevisions(config.RevisionAllowlist{managedRepo: {"stable": "refs/heads/release/1"}})
	requireACL(t, err)
	// The only source is delegated. Both initial discovery and rebuilding
	// the restored repository depend on the managed connection document.
	approved := fixture.Connections[0]
	binding := config.ManagedConnection{Name: approved.Name, Source: "project"}
	approved.Name = binding.Source
	fixture.Connections = nil
	fixture.ManagedConnections = &config.ManagedConnectionPolicy{Enabled: true, Sources: []config.Connection{approved}}
	connections, err := config.EncodeManagedConnections([]config.ManagedConnection{binding})
	requireACL(t, err)
	checkManaged := func(dir string) {
		t.Helper()
		got, err := config.ReadManagedRevisionBytes(dir)
		requireACL(t, err)
		if !bytes.Equal(got, managed) {
			t.Fatal("managed revisions missing or changed")
		}
		got, err = config.ReadManagedConnectionBytes(dir)
		requireACL(t, err)
		if !bytes.Equal(got, connections) {
			t.Fatal("managed connections missing or changed")
		}
	}
	configured := func(db string) config.Config {
		cfg := fixture
		cfg.Server.DataDir = t.TempDir()
		cfg.Storage = config.Storage{Backend: "postgresql", Postgres: &config.Postgres{Host: os.Getenv("PHEBS_TEST_SOCKET"), Database: db, Port: uint16(port), MaxConns: 6}}
		requireACL(t, postgres.Migrate(ctx, cfg.Storage))
		return cfg
	}
	configFile := func(cfg config.Config) string {
		raw, err := yaml.Marshal(cfg)
		requireACL(t, err)
		path := filepath.Join(t.TempDir(), "config.yaml")
		requireACL(t, os.WriteFile(path, raw, 0600))
		return path
	}
	connect := func(cfg config.Config) *pgx.Conn {
		conn, err := pgx.Connect(ctx, fmt.Sprintf("host=%s port=%d dbname=%s user=phebs_migrator sslmode=disable", cfg.Storage.Postgres.Host, port, cfg.Storage.Postgres.Database))
		requireACL(t, err)
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		return conn
	}
	source := configured("phebs_export")
	requireACL(t, os.WriteFile(filepath.Join(source.Server.DataDir, config.ManagedRevisionsFile), managed, 0600))
	requireACL(t, os.WriteFile(filepath.Join(source.Server.DataDir, config.ManagedConnectionsFile), connections, 0600))
	server := startProfile(t, source)
	proof := checkProfile(t, server, repo, "postgresql")
	browser, key, _ := loginWithKey(t, server.base, profileEmail)
	src := connect(source)
	profile := typedNavigationTestProfile(t, typedNavigationHash("bundle"))
	intent, _, err := store.EncodeTypedProfileInstall(repo, profile, typedNavigationHash("universe"), 3)
	requireACL(t, err)
	intent.Desired = typedNavigationHash("old-request")
	_, err = src.Exec(ctx, "INSERT INTO phebs.typed_index_intent(repo,body) VALUES($1,$2)", repo, typedNavigationJSON(t, intent))
	requireACL(t, err)
	_, err = src.Exec(ctx, `INSERT INTO phebs.repo_permission(repo,identity)
    SELECT $1,'fixture-'||n::text FROM generate_series(1,300) n`, repo)
	requireACL(t, err)
	// Hold completion of a real forced indexing job until the snapshot has
	// captured its lease. This trigger is confined to the disposable source.
	_, err = src.Exec(ctx, `SELECT pg_advisory_lock(94001);
 CREATE FUNCTION phebs.hold_completion() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN PERFORM pg_advisory_xact_lock(94001); RETURN NEW; END $$;
 CREATE TRIGGER hold_completion BEFORE UPDATE ON phebs.job FOR EACH ROW
 WHEN (OLD.kind='indexing_job' AND OLD.force AND OLD.status='running' AND NEW.status='done')
 EXECUTE FUNCTION phebs.hold_completion()`)
	requireACL(t, err)
	out := filepath.Join(t.TempDir(), "backup")
	save := func(path string) error { return backup(ctx, []string{"-config", path, "-output", out}) }
	if err := save(configFile(source)); err == nil {
		t.Fatal("accepted config that did not start the server")
	}
	assertStatus(t, key, "POST", server.base+"/api/reindex", fmt.Sprintf(`{"repo":%q,"force":true}`, repo), http.Header{"Content-Type": {"application/json"}}, 200, "enqueued")
	prior := store.Job{Kind: store.JobIndex, Target: repo}
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		err = src.QueryRow(wait, `SELECT kind||':'||id,claimed_by,lease FROM phebs.job WHERE kind='indexing_job' AND target=$1 AND force AND status='running'`, repo).Scan(&prior.ID, &prior.ClaimedBy, &prior.LeaseToken)
		if !errors.Is(err, pgx.ErrNoRows) {
			requireACL(t, err)
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	identity := func(c *pgx.Conn) string {
		t.Helper()
		var exact string
		requireACL(t, c.QueryRow(ctx, `SELECT jsonb_build_array(
 (SELECT jsonb_agg(u ORDER BY id) FROM phebs.auth_user u),
 (SELECT jsonb_agg(k ORDER BY id) FROM phebs.api_key k),
 (SELECT jsonb_agg(s ORDER BY token_hash) FROM phebs.auth_session s),
 (SELECT jsonb_agg(p ORDER BY repo,identity) FROM phebs.repo_permission p))::text`).Scan(&exact))
		return exact
	}
	expectedIdentity := identity(src)
	requireACL(t, save(server.configPath))
	_, err = src.Exec(ctx, "SELECT pg_advisory_unlock(94001)")
	requireACL(t, err)
	checkManaged(out)
	t.Log("published live backup including managed revisions and connections during forced reindex")
	server.stop(t, false)
	cfg := configured("phebs_interrupted")
	dest := configFile(cfg)
	load := func(destination string, resume bool) error {
		args := []string{"-config", server.configPath, "-backup", out, "-target-config", destination}
		if resume {
			args = append(args, "-resume")
		}
		return restore(ctx, args)
	}
	target := connect(cfg)
	bad := cfg
	bad.Sync.PollInterval = "37s"
	if err := load(configFile(bad), false); err == nil {
		t.Fatal("changed operator policy accepted")
	}
	file := filepath.Join(out, recovery.FocusedIndexName)
	requireACL(t, os.Rename(file, file+".missing"))
	if err := load(dest, false); err == nil {
		t.Fatal("missing artifact accepted")
	}
	requireACL(t, os.Rename(file+".missing", file))
	dbFile := filepath.Join(out, "database.pgdata")
	data, err := os.ReadFile(dbFile)
	requireACL(t, err)
	data[len(data)/2] ^= 1
	requireACL(t, os.WriteFile(dbFile, data, 0600))
	if err := load(dest, false); err == nil {
		t.Fatal("corrupt export accepted")
	}
	data[len(data)/2] ^= 1
	requireACL(t, os.WriteFile(dbFile, data, 0600))
	var clean bool
	requireACL(t, target.QueryRow(ctx, "SELECT to_regclass('phebs.restore_pending') IS NULL AND NOT EXISTS(SELECT FROM phebs.auth_user)").Scan(&clean))
	if !clean {
		t.Fatal("preflight modified database")
	}
	t.Log("incompatible config, missing local artifact and corrupt database refused before import")

	uninterrupted := configured("phebs_restore")
	cleanPath := configFile(uninterrupted)
	requireACL(t, load(cleanPath, false))
	checkManaged(uninterrupted.Server.DataDir)
	if err := load(cleanPath, true); !errors.Is(err, postgres.ErrAlreadyRestored) {
		t.Fatalf("expected completed restore diagnostic: %v", err)
	}
	first, err := postgres.Open(ctx, uninterrupted.Storage, uninterrupted.Server.DataDir)
	requireACL(t, err)
	_, err = first.GetProofBundle(ctx, proof.ID, nil)
	requireACL(t, err)
	requireACL(t, first.Close(ctx))
	t.Log("uninterrupted restore retained proof and rejected replay")

	// Fail in the second grants page. Previously committed rows and the
	// checkpoint must survive, but the target cannot admit a runtime.
	_, err = target.Exec(ctx, `CREATE FUNCTION phebs.stop_restore() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF (SELECT count(*) FROM phebs.repo_permission)>=150 THEN RAISE EXCEPTION 'stop'; END IF; RETURN NEW; END $$;
 CREATE TRIGGER stop_restore BEFORE INSERT ON phebs.repo_permission FOR EACH ROW EXECUTE FUNCTION phebs.stop_restore()`)
	requireACL(t, err)
	fail := load(dest, false)
	if fail == nil {
		t.Fatal("expected interruption")
	}
	var grants int
	requireACL(t, target.QueryRow(ctx, "SELECT count(*) FROM phebs.repo_permission").Scan(&grants))
	if grants != 128 {
		t.Fatalf("committed grants=%d, interruption=%v", grants, fail)
	}
	if st, err := postgres.Open(ctx, cfg.Storage, cfg.Server.DataDir); st != nil || !errors.Is(err, postgres.ErrRestorePending) {
		t.Fatalf("served interrupted restore: %v", err)
	}
	if err := postgres.Migrate(ctx, cfg.Storage); !errors.Is(err, postgres.ErrRestorePending) {
		t.Fatalf("migration bypassed restore: %v", err)
	}
	if err := load(dest, false); !errors.Is(err, postgres.ErrRestorePending) {
		t.Fatalf("implicit retry: %v", err)
	}
	moved := cfg
	moved.Server.DataDir = t.TempDir()
	if err := load(configFile(moved), true); !errors.Is(err, postgres.ErrRestorePending) {
		t.Fatalf("resume at wrong destination: %v", err)
	}
	_, err = target.Exec(ctx, `DROP TRIGGER stop_restore ON phebs.repo_permission; DROP FUNCTION phebs.stop_restore();
 CREATE FUNCTION phebs.stop_commit() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'stop'; END $$;
 CREATE TRIGGER stop_commit BEFORE UPDATE OF epoch ON phebs.installation FOR EACH ROW EXECUTE FUNCTION phebs.stop_commit()`)
	requireACL(t, err)
	if err := load(dest, true); err == nil {
		t.Fatal("expected failure after directory installation")
	}
	_, err = os.Stat(filepath.Join(cfg.Server.DataDir, ".phebs-postgres-id"))
	requireACL(t, err)
	if st, err := postgres.Open(ctx, cfg.Storage, cfg.Server.DataDir); st != nil || !errors.Is(err, postgres.ErrRestorePending) {
		t.Fatalf("served before release: %v", err)
	}
	_, err = target.Exec(ctx, "DROP TRIGGER stop_commit ON phebs.installation; DROP FUNCTION phebs.stop_commit()")
	requireACL(t, err)
	extra := filepath.Join(cfg.Server.DataDir, "unexpected")
	requireACL(t, os.WriteFile(extra, []byte("unexpected"), 0600))
	if err := load(dest, true); err == nil {
		t.Fatal("resumed with changed files")
	}
	t.Log("post-rename rollback stayed quarantined and refused changed files")
	err = os.Remove(extra)
	requireACL(t, err)
	sidecar := filepath.Join(cfg.Server.DataDir, config.ManagedRevisionsFile)
	checkManaged(cfg.Server.DataDir)
	requireACL(t, os.WriteFile(sidecar, bytes.ReplaceAll(managed, []byte("release/1"), []byte("release/2")), 0600))
	if err := load(dest, true); err == nil {
		t.Fatal("resumed with changed managed revisions")
	}
	requireACL(t, os.WriteFile(sidecar, managed, 0600))
	sidecar = filepath.Join(cfg.Server.DataDir, config.ManagedConnectionsFile)
	requireACL(t, os.WriteFile(sidecar, bytes.ReplaceAll(connections, []byte(binding.Name), []byte("changed")), 0600))
	if err := load(dest, true); err == nil {
		t.Fatal("resumed with changed managed connections")
	}
	requireACL(t, os.WriteFile(sidecar, connections, 0600))
	requireACL(t, load(dest, true))
	checkManaged(cfg.Server.DataDir)
	if err := load(dest, true); !errors.Is(err, postgres.ErrAlreadyRestored) {
		t.Fatalf("completion after resume: %v", err)
	}
	requireACL(t, target.QueryRow(ctx, "SELECT count(*) FROM phebs.repo_permission").Scan(&grants))
	if grants != 300 {
		t.Fatal("grants lost on resume")
	}
	if identity(target) != expectedIdentity {
		t.Fatal("identity, key, session or permission mismatch")
	}
	var canceled bool
	requireACL(t, target.QueryRow(ctx, `SELECT status='canceled' AND lease='' AND target=$2 AND force FROM phebs.job WHERE kind||':'||id=$1`, prior.ID, repo).Scan(&canceled))
	if !canceled {
		t.Fatal("lost or active indexing job after restore")
	}
	t.Log("interrupted at 128 grants, rejected serving and migration, resumed to 300 with identical users, key hashes and sessions")
	if err := load(dest, false); err == nil {
		t.Fatal("accepted populated directory")
	}
	fresh := cfg
	fresh.Server.DataDir = t.TempDir()
	if err := load(configFile(fresh), false); err == nil {
		t.Fatal("accepted populated database")
	}
	if err := load(configFile(fresh), true); err == nil || errors.Is(err, postgres.ErrAlreadyRestored) {
		t.Fatalf("matched wrong destination: %v", err)
	}

	db, err := postgres.Open(ctx, cfg.Storage, cfg.Server.DataDir)
	requireACL(t, err)
	if _, err := db.IndexJobContext(ctx, prior); !errors.Is(err, store.ErrLeaseLost) {
		t.Fatalf("prior publication lease accepted: %v", err)
	}
	if err := db.SetJobStatus(ctx, prior, store.StatusDone, ""); !errors.Is(err, store.ErrLeaseLost) {
		t.Fatalf("stale lease: %v", err)
	}
	if _, err := db.GetCandidateManifestPublication(ctx, repo); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("stale publication before rebuild: %v", err)
	}
	if _, err := db.GetProofBundle(ctx, proof.ID, nil); err != nil {
		t.Fatal(err)
	}
	gotIntent, err := db.GetTypedIndexIntent(ctx, repo)
	requireACL(t, err)
	intent.Desired = ""
	intent.RestoreRequired = true
	if gotIntent != intent {
		t.Fatal("typed profile lost or old request still eligible")
	}
	t.Run("before-rebuild", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		svc, err := auth.New(ctx, auth.Options{Store: db, Config: cfg.Auth, JoinCleanup: true})
		requireACL(t, err)
		defer func() { cancel(); svc.WaitCleanup() }()
		engine, err := search.Open(filepath.Join(cfg.Server.DataDir, "index"), db)
		requireACL(t, err)
		defer engine.Close()
		handler := api.New(api.Options{Search: engine, Version: "test", DataDir: cfg.Server.DataDir, Store: db, Evidence: db, ProofBundles: db})
		tools := phebsmcp.NewServer(phebsmcp.Options{Version: "test", DataDir: cfg.Server.DataDir, Store: db, Search: engine})
		mcpHandler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return tools }, &sdk.StreamableHTTPOptions{Stateless: true})
		offline := httptest.NewServer(newHTTPHandler(svc, handler, mcpHandler, http.NotFoundHandler(), http.NotFoundHandler(), cfg.Server))
		defer offline.Close()
		// The verified selected search generation is readable immediately,
		// while the derived candidate pointer is still absent.
		reader := connectPermissionClient(t, offline.URL, browser, key)
		defer func() { _ = reader.mcp.Close() }()
		reader.search(t, repo, "ProfileMarker")
		for _, client := range []*http.Client{browser, key} {
			assertStatus(t, client, "GET", offline.URL+"/api/repos", "", nil, 200, repo)
			assertStatus(t, client, "GET", offline.URL+"/api/proof_bundles/"+url.PathEscape(proof.ID), "", nil, 200, proof.ID)
		}
		assertStatus(t, http.DefaultClient, "GET", offline.URL+"/api/repos", "", nil, 401, "")
	})
	requireACL(t, db.Close(ctx))
	t.Log("authenticated proof and HTTP/MCP search retained, typed intent fenced, old index lease and derived candidate unavailable before rebuild")
	restored := startProfile(t, cfg)
	var admin api.ConnectionAdmin
	requireACL(t, json.Unmarshal(restored.wait(t, browser, api.ConnectionsPath, "edit_token"), &admin))
	if len(admin.Connections) != 1 || admin.Connections[0].Name != binding.Name || admin.Connections[0].Source != binding.Source {
		t.Fatal("restored connection lost its source binding")
	}
	for _, client := range []*http.Client{browser, key} {
		var got api.ProofBundleEnvelope
		requireACL(t, json.Unmarshal(restored.wait(t, client, "/api/proof_bundles/"+url.PathEscape(proof.ID), proof.ID), &got))
		a, err := json.Marshal(proof)
		requireACL(t, err)
		b, err := json.Marshal(got)
		requireACL(t, err)
		if !bytes.Equal(a, b) {
			t.Fatal("restored proof differs")
		}
		restored.wait(t, client, "/api/search?q=SharedNeedle", "ProfileMarker")
	}
	// A selected search generation may already serve while the candidate
	// and the evidence it describes are being replaced. Compare coverage
	// only once the new candidate and its downstream work have settled.
	restored.until(t, key, "/api/repo-status", func(raw []byte) bool {
		var status []store.RepoStatus
		requireACL(t, json.Unmarshal(raw, &status))
		if len(status) != 1 || status[0].LastIndexJob == nil || status[0].LastIndexJob.Status != store.StatusDone {
			return false
		}
		var settled bool
		requireACL(t, target.QueryRow(ctx, `SELECT EXISTS (SELECT FROM phebs.candidate_manifest WHERE repo=$1)
 AND NOT EXISTS (SELECT FROM phebs.job WHERE status IN ('pending','claimed','running'))`, repo).Scan(&settled))
		return settled
	})
	old := connectPermissionClient(t, restored.base, browser, key)
	old.search(t, repo, "ProfileMarker")
	old.navigate(t, repo, "ProfileMarker", true)
	requireACL(t, old.mcp.Close())
	checkProfile(t, restored, repo, "postgresql")
	restored.stop(t, false)
	db, err = postgres.Open(ctx, cfg.Storage, cfg.Server.DataDir)
	requireACL(t, err)
	defer func() { _ = db.Close(context.Background()) }()
	if _, err := db.GetCandidateManifestPublication(ctx, repo); err != nil {
		t.Fatalf("missing rebuilt candidate: %v", err)
	}
	t.Log("existing cookie, named key, proof, search, HTTP/MCP and rebuilt publication verified")
}
