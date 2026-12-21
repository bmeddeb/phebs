//go:build postgresintegration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/config"
	sc "github.com/bmeddeb/phebs/internal/servicecatalog"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
	reposync "github.com/bmeddeb/phebs/internal/sync"
	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"
)

const profileEmail = "operator@example.invalid"

func TestPostgresServerHelper(t *testing.T) {
	path := os.Getenv("PHEBS_PROFILE_TEST_CONFIG")
	if path == "" {
		return
	}
	if os.Getenv("PHEBS_TEST_NO_SURREAL") == "1" {
		if _, err := exec.LookPath("surreal"); err == nil {
			t.Fatal("unexpected surreal executable")
		}
	}
	code, err := runPhebs([]string{"serve", "-config", path})
	if errors.Is(err, postgres.ErrOwnerLost) && code != 0 {
		fmt.Println("owner lost, server stopped")
		os.Exit(42)
	}
	if err != nil || code != 0 {
		t.Fatalf("serve exit %d: %v", code, err)
	}
}

type profileServer struct {
	cmd        *exec.Cmd
	base       string
	configPath string
	logPath    string
	done       chan struct{}
	err        error
}

func (s *profileServer) logs() string {
	b, _ := os.ReadFile(s.logPath)
	if len(b) > 2600 {
		b = b[len(b)-2600:]
	}
	return string(b)
}

func (s *profileServer) stop(t *testing.T, lost bool) {
	t.Helper()
	if !lost {
		requireACL(t, s.cmd.Process.Signal(syscall.SIGTERM))
	}
	select {
	case <-s.done:
	case <-time.After(12 * time.Second):
		t.Fatalf("shutdown hung: %s", s.logs())
	}
	if lost {
		var exit *exec.ExitError
		if !errors.As(s.err, &exit) || exit.ExitCode() != 42 {
			t.Fatalf("expected ownership failure: %v %s", s.err, s.logs())
		}
	} else if s.err != nil {
		t.Fatalf("shutdown: %v %s", s.err, s.logs())
	}
	if strings.Contains(s.logs(), "integration-password") {
		t.Fatal("credential in diagnostics")
	}
}

func (s *profileServer) wait(t *testing.T, client *http.Client, path, contains string) []byte {
	t.Helper()
	return s.until(t, client, path, func(raw []byte) bool { return bytes.Contains(raw, []byte(contains)) })
}
func (s *profileServer) until(t *testing.T, client *http.Client, path string, accept func([]byte) bool) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var last []byte
	var status int
	for {
		req, err := http.NewRequestWithContext(ctx, "GET", s.base+path, nil)
		requireACL(t, err)
		res, err := client.Do(req)
		if err == nil {
			last, err = io.ReadAll(io.LimitReader(res.Body, 1<<20))
			_ = res.Body.Close()
			status = res.StatusCode
			if err == nil && status == 200 && accept(last) {
				return last
			}
		}
		select {
		case <-s.done:
			t.Fatalf("server exited: %s", s.logs())
		case <-ctx.Done():
			t.Fatalf("wait for %s: %d %.360s; %s", path, status, last, s.logs())
		case <-time.After(120 * time.Millisecond):
		}
	}
}

func startProfile(t *testing.T, cfg config.Config) *profileServer {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	requireACL(t, err)
	cfg.Server.Addr = listener.Addr().String()
	requireACL(t, listener.Close())
	raw, err := yaml.Marshal(cfg)
	requireACL(t, err)
	path := filepath.Join(t.TempDir(), "profile.yaml")
	requireACL(t, os.WriteFile(path, raw, 0600))
	srv := &profileServer{configPath: path, base: "http://" + cfg.Server.Addr, done: make(chan struct{}), logPath: path + ".log"}
	log, err := os.OpenFile(srv.logPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	requireACL(t, err)
	defer func() { _ = log.Close() }()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestPostgresServerHelper$")
	srv.cmd = cmd
	cmd.Env = append(os.Environ(), "PHEBS_PROFILE_TEST_CONFIG="+path)
	if cfg.Storage.Postgres != nil {
		bin := t.TempDir()
		git, err := exec.LookPath("git")
		requireACL(t, err)
		requireACL(t, os.Symlink(git, filepath.Join(bin, "git")))
		cmd.Env = append(cmd.Env, "PATH="+bin, "PHEBS_TEST_NO_SURREAL=1")
	}
	cmd.Stdout, cmd.Stderr = log, log
	requireACL(t, cmd.Start())
	go func() { srv.err = cmd.Wait(); close(srv.done) }()
	t.Cleanup(func() {
		select {
		case <-srv.done:
		default:
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-srv.done:
			case <-time.After(8 * time.Second):
				_ = cmd.Process.Kill()
				<-srv.done
			}
		}
	})
	srv.wait(t, http.DefaultClient, "/readyz", "")
	if cfg.Storage.Postgres != nil {
		// Read the entire startup log. The diagnostic tail may have
		// dropped the storage selection message by the time we are ready.
		startup, err := os.ReadFile(srv.logPath)
		requireACL(t, err)
		if bytes.Contains(startup, []byte("experimental PostgreSQL storage")) {
			t.Fatal("PostgreSQL startup still emits the experimental storage warning")
		}
	}
	return srv
}

func profileFixture(t *testing.T) (config.Config, string) {
	t.Helper()
	origin := permissionOrigin(t, "ProfileMarker")
	dir := strings.TrimPrefix(origin, "file://")
	requireACL(t, os.WriteFile(filepath.Join(dir, "example.proto"), []byte(`syntax = "proto3";
package profiles;
message Item { string name = 1; }
service Inventory { rpc Read(Item) returns (Item); }
`), 0600))
	for _, args := range [][]string{{"add", "example.proto"}, {"commit", "-m", "contract"}} {
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir, "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		requireACL(t, cmd.Run())
	}
	repo, err := reposync.RepoName(origin)
	requireACL(t, err)
	catalog := sc.Catalog{Schema: sc.Schema, Authority: sc.Authority{Kind: sc.AuthorityOperator, ID: "inventory", Version: "v1"},
		Services:    []sc.Service{{Key: "inventory", DisplayName: "Inventory", Disposition: sc.DispositionAccepted, Origin: sc.OriginBase}},
		Memberships: []sc.Membership{{ServiceKey: "inventory", Path: "example.proto", Role: sc.RolePrimary, Origin: sc.OriginBase}}}
	for _, path := range []string{"lib/rocket.go", "use/use.go", "index.scip", "shared.txt"} {
		catalog.Unowned = append(catalog.Unowned, sc.UnownedPlacement{Path: path, Origin: sc.OriginBase})
	}
	cat, err := sc.Canonical(catalog)
	requireACL(t, err)
	path := filepath.Join(t.TempDir(), "catalog.json")
	requireACL(t, os.WriteFile(path, cat, 0600))
	insecure := false
	return config.Config{
		Auth:            config.Auth{CookieSecure: &insecure, BootstrapUser: config.BootstrapUser{Email: profileEmail, Password: "integration-password", DisplayName: "Operator"}},
		Sync:            config.Sync{PollInterval: "250ms", ResyncInterval: "0"},
		Diagnostics:     config.Diagnostics{Jobs: true, Candidates: true, Extraction: true},
		Experimental:    config.Experimental{ProvisionalProtoExtraction: true},
		Connections:     []config.Connection{{Name: "profile", Type: "git", URL: origin}},
		ServiceCatalogs: map[string]config.ServiceCatalog{repo: {Kind: sc.AuthorityOperator, ID: catalog.Authority.ID, Version: catalog.Authority.Version, Path: path, Runtime: config.ServiceCatalogRuntimeV3}},
	}, repo
}

// Compare the entire payload including nested raw JSON details. HTTP adds
// a schema link, and the MCP SDK reorders object keys. Preserve numeric precision.
func compareProfilePage(t *testing.T, name string, httpBody, mcpBody []byte) {
	t.Helper()
	decode := func(raw []byte) map[string]any {
		t.Helper()
		var obj map[string]any
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		requireACL(t, dec.Decode(&obj))
		return obj
	}
	a, b := decode(httpBody), decode(mcpBody)
	delete(a, "$schema")
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("HTTP and MCP %s differ", name)
	}
	t.Logf("%s HTTP and MCP match", name)
}

func checkProfile(t *testing.T, s *profileServer, repo, backend string) api.ProofBundleEnvelope {
	t.Helper()
	assertStatus(t, http.DefaultClient, "GET", s.base+"/api/health", "", nil, 200, `"status":"ok"`)
	assertStatus(t, http.DefaultClient, "GET", s.base+"/api/repos", "", nil, 401, "")
	assertStatus(t, http.DefaultClient, "GET", s.base+"/metrics", "", nil, 401, "")
	c := loginPermissionClient(t, s.base, profileEmail)
	defer func() { _ = c.mcp.Close() }()
	s.wait(t, c.key, "/api/search?q=SharedNeedle", "ProfileMarker")
	c.search(t, repo, "ProfileMarker")
	c.navigate(t, repo, "ProfileMarker", true)
	if !bytes.Contains(c.tool(t, "list_repos", map[string]any{}, true), []byte(repo)) {
		t.Fatal("repository unavailable through MCP")
	}
	s.until(t, c.key, "/api/repo-status", func(body []byte) bool {
		var jobs []store.RepoStatus
		requireACL(t, json.Unmarshal(body, &jobs))
		if len(jobs) != 1 || jobs[0].Name != repo || jobs[0].LastIndexJob == nil {
			return false
		}
		j := jobs[0].LastIndexJob
		if j.Error != "" {
			t.Fatal(j.Error)
		}
		return j.Status == store.StatusDone
	})
	data := s.wait(t, c.key, "/metrics", `phebs_storage_info{backend="`+backend+`"} 1`)
	if bytes.Contains(data, []byte("integration-password")) || bytes.Contains(data, []byte("phebs_profiles")) {
		t.Fatal("sensitive metrics")
	}
	if !bytes.Contains(data, []byte("phebs_job_queue_delay_seconds_count")) {
		t.Fatal("missing queue delay")
	}
	for _, metric := range []string{"phebs_postgres_pool_limit 6", "phebs_postgres_pool_acquired ", "phebs_postgres_pool_wait_seconds_total ", "phebs_postgres_pool_canceled_total ", "phebs_postgres_failed_transactions_total "} {
		if bytes.Contains(data, []byte(metric)) != (backend == "postgresql") {
			t.Fatalf("incorrect %s metrics for %s", metric, backend)
		}
	}
	q := "?repository=" + url.QueryEscape(repo)
	filter := map[string]any{"repository": repo}
	compareProfilePage(t, "services", s.wait(t, c.key, "/api/services"+q, `"key":"inventory"`), c.tool(t, "list_services", filter, true))
	rawAtlas := s.wait(t, c.key, "/api/contract_atlas"+q, "/profiles.Inventory/Read")
	compareProfilePage(t, "Atlas", rawAtlas, c.tool(t, "search_contract_operations", filter, true))
	var atlas api.ContractCatalogList
	requireACL(t, json.Unmarshal(rawAtlas, &atlas))
	var op api.ContractCatalogItem
	for _, entry := range atlas.Items {
		if entry.Kind == "operation" {
			op = entry
		}
	}
	if op.Operation != "/profiles.Inventory/Read" {
		t.Fatal("missing operation")
	}
	args := url.Values{"repository": {repo}, "operation": {op.Operation}, "lineage": {op.Lineage}, "protocol": {op.Protocol}}
	body := s.wait(t, c.key, "/api/contract_callers?"+args.Encode(), op.Operation)
	mcp := c.tool(t, "list_operation_callers", map[string]any{"repository": repo, "operation": op.Operation, "declaration_lineage": op.Lineage, "protocol": op.Protocol}, true)
	compareProfilePage(t, "Caller Map", body, mcp)
	var proof api.ProofBundleEnvelope
	requireACL(t, json.Unmarshal(s.wait(t, c.key, "/api/get_extraction_coverage?domains=proto-contract", "proto-contract"), &proof))
	if proof.ID == "" {
		t.Fatal("missing proof")
	}
	s.wait(t, c.key, "/api/proof_bundles/"+url.PathEscape(proof.ID), proof.ID)
	if proof.Bundle.Coverage.Digest == "" || !bytes.Contains(c.tool(t, "get_extraction_coverage", map[string]any{"domains": []string{"proto-contract"}}, true), []byte(proof.Bundle.Coverage.Digest)) {
		t.Fatal("missing MCP coverage")
	}
	t.Log("sync and job completion, search, navigation and proof coverage verified")
	return proof
}

func TestPostgresServerProfiles(t *testing.T) {
	cfg, repo := profileFixture(t)
	for _, backend := range []string{"postgresql", "surrealdb"} {
		t.Run(backend, func(t *testing.T) {
			cfg := cfg
			cfg.Server.DataDir = t.TempDir()
			ctx := t.Context()
			if backend == "postgresql" {
				port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
				requireACL(t, err)
				cfg.Storage = config.Storage{Backend: backend, Postgres: &config.Postgres{Host: os.Getenv("PHEBS_TEST_SOCKET"), Database: "phebs_profiles", Port: uint16(port), MaxConns: 6}}
				requireACL(t, postgres.Migrate(ctx, cfg.Storage))
			}
			srv := startProfile(t, cfg)
			proof := checkProfile(t, srv, repo, backend)
			if backend == "postgresql" {
				disconnectProfileOwner(t, srv, cfg.Storage)
			} else {
				srv.stop(t, false)
			}
			again := startProfile(t, cfg)
			_, client, _ := loginWithKey(t, again.base, profileEmail)
			var restored api.ProofBundleEnvelope
			requireACL(t, json.Unmarshal(again.wait(t, client, "/api/proof_bundles/"+url.PathEscape(proof.ID), proof.ID), &restored))
			before, err := json.Marshal(proof)
			requireACL(t, err)
			after, err := json.Marshal(restored)
			requireACL(t, err)
			if !bytes.Equal(before, after) {
				t.Fatal("proof changed across restart")
			}
			again.wait(t, client, "/api/search?q=SharedNeedle", "ProfileMarker")
			again.stop(t, false)
			release, err := store.ClaimDataDirectory(cfg.Server.DataDir)
			requireACL(t, err)
			release()
		})
	}
}

func disconnectProfileOwner(t *testing.T, s *profileServer, storage config.Storage) {
	t.Helper()
	ctx := t.Context()
	p := storage.Postgres
	conn, err := pgx.Connect(ctx, fmt.Sprintf("host=%s port=%d dbname=%s user=phebs_runtime sslmode=disable", p.Host, p.Port, p.Database))
	requireACL(t, err)
	defer func() { _ = conn.Close(context.Background()) }()
	start := time.Now()
	terminateProfileOwner(t, conn)
	s.stop(t, true)
	t.Logf("owner disconnect to exit %s", time.Since(start))
	checkReleasedSessions(t, conn)
}

func terminateProfileOwner(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	ctx := t.Context()
	var stopped bool
	requireACL(t, conn.QueryRow(ctx, `SELECT pg_terminate_backend(pid, 5000) FROM pg_locks WHERE locktype='advisory' AND granted AND database=(SELECT oid FROM pg_database WHERE datname=current_database()) AND classid=0 AND objid=72844077 AND objsubid=1`).Scan(&stopped))
	if !stopped {
		t.Fatal("owner disconnect failed")
	}
}

func checkReleasedSessions(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	for {
		var n int
		requireACL(t, conn.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
            WHERE datname=current_database() AND usename='phebs_runtime' AND pid<>pg_backend_pid()`).Scan(&n))
		if n == 0 {
			t.Log("runtime sessions after stop=0")
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%d runtime sessions after stop", n)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func TestPostgresServerUnavailable(t *testing.T) {
	ctx := t.Context()
	port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
	requireACL(t, err)
	dir := t.TempDir()
	cfg := config.Config{Server: config.Server{DataDir: dir}, Storage: config.Storage{Backend: "postgresql", Postgres: &config.Postgres{Host: t.TempDir(), Database: "phebs_server_fault", Port: uint16(port), MaxConns: 2}}}
	// Fail before opening a listener or a local child, both for an unreachable
	// socket and for an empty database that has not been migrated.
	for _, host := range []string{cfg.Storage.Postgres.Host, os.Getenv("PHEBS_TEST_SOCKET")} {
		cfg.Storage.Postgres.Host = host
		raw, err := yaml.Marshal(cfg)
		requireACL(t, err)
		path := filepath.Join(t.TempDir(), "server.yaml")
		requireACL(t, os.WriteFile(path, raw, 0600))
		boot, cancel := context.WithTimeout(ctx, 6*time.Second)
		err = serve(boot, []string{"-config", path})
		cancel()
		if err == nil || !strings.Contains(err.Error(), "postgresql") || strings.Contains(err.Error(), host) || strings.Contains(err.Error(), "phebs_server_fault") {
			t.Fatalf("boot error: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "db")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("local store created")
		}
		release, err := store.ClaimDataDirectory(dir)
		requireACL(t, err)
		release()
	}
	raw, err := yaml.Marshal(cfg)
	requireACL(t, err)
	path := filepath.Join(t.TempDir(), "migrate.yaml")
	requireACL(t, os.WriteFile(path, raw, 0600))
	for range 2 {
		requireACL(t, migratePostgres(ctx, []string{"-config", path}))
	}
	if err := restore(ctx, []string{"-config", path, "-backup", dir}); err == nil {
		t.Fatal("postgresql restore accepted missing target")
	}
	cfg.Auth.APIKey = "integration-profile-key"
	srv := startProfile(t, cfg)
	client := &http.Client{Transport: mcpBearerTransport{token: cfg.Auth.APIKey}, Timeout: 4 * time.Second}
	srv.wait(t, client, "/api/repos", "")
	conn, err := pgx.Connect(ctx, fmt.Sprintf("host=%s port=%d dbname=phebs_server_fault user=phebs_migrator sslmode=disable", cfg.Storage.Postgres.Host, port))
	requireACL(t, err)
	defer func() { _ = conn.Close(context.Background()) }()
	tx, err := conn.Begin(ctx)
	requireACL(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	_, err = tx.Exec(ctx, "LOCK TABLE phebs.installation IN ACCESS EXCLUSIVE MODE")
	requireACL(t, err)
	for _, path := range []string{"/readyz", "/api/health", "/api/repos", "/api/mcp"} {
		method := "GET"
		if path == "/api/mcp" {
			method = "POST"
		}
		start := time.Now()
		assertStatus(t, client, method, srv.base+path, "", nil, 503, "storage unavailable")
		t.Logf("blocked database %s refused after %s", path, time.Since(start))
	}
	requireACL(t, tx.Rollback(ctx))
	srv.wait(t, client, "/readyz", "")
	srv.wait(t, client, "/api/repos", "")
	srv.stop(t, false)
	checkReleasedSessions(t, conn)
	// Switching a bound directory to the default profile must fail closed.
	if db, err := store.OpenLocal(ctx, dir); err == nil {
		_ = db.Close(ctx)
		t.Fatal("mixed data directory")
	}
	if _, err := os.Lstat(filepath.Join(dir, "db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("local state in PostgreSQL directory")
	}
}
