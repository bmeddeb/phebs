//go:build postgresintegration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/scip-code/scip/bindings/go/scip"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/bmeddeb/phebs/internal/analysisunit"
	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/auth"
	"github.com/bmeddeb/phebs/internal/codenav"
	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/focusedindex"
	"github.com/bmeddeb/phebs/internal/indexer"
	phebsmcp "github.com/bmeddeb/phebs/internal/mcp"
	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
	reposync "github.com/bmeddeb/phebs/internal/sync"
)

type requestBackend interface {
	store.Store
	store.AuthStore
	store.AuditStore
	store.AnalyticsStore
	store.PermissionStore
}

func requireACL(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func requestDB(t *testing.T, backend, dir, database string) requestBackend {
	t.Helper()
	ctx := t.Context()
	if backend == "surrealkv" {
		db, err := store.OpenLocal(ctx, dir)
		requireACL(t, err)
		return db
	}
	port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
	requireACL(t, err)
	cfg := config.Storage{Backend: backend, Postgres: &config.Postgres{
		Host: os.Getenv("PHEBS_TEST_SOCKET"), Database: database, Port: uint16(port), MaxConns: 4,
	}}
	requireACL(t, postgres.Migrate(ctx, cfg))
	if os.Getenv("PHEBS_MEASURE_PATHS") == "1" {
		postgres.IntegrationTransport(t, cfg)
	}
	db, err := postgres.Open(ctx, cfg, dir)
	requireACL(t, err)
	return db
}

// Build both mirrors from the same commits for both database profiles.
// Each private repo contains one shared match and a unique snippet.
func permissionOrigin(t *testing.T, marker string) string {
	t.Helper()
	dir := t.TempDir()
	fixture := filepath.Join("..", "..", "internal", "codenav", "testdata")
	for _, path := range []string{"lib/rocket.go", "use/use.go"} {
		data, err := os.ReadFile(filepath.Join(fixture, "repo", path))
		requireACL(t, err)
		requireACL(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, path)), 0700))
		requireACL(t, os.WriteFile(filepath.Join(dir, path), data, 0600))
	}
	raw, err := os.ReadFile(filepath.Join(fixture, "index.scip.json"))
	requireACL(t, err)
	var index scip.Index
	requireACL(t, protojson.Unmarshal(raw, &index))
	data, err := proto.Marshal(&index)
	requireACL(t, err)
	requireACL(t, os.WriteFile(filepath.Join(dir, codenav.DefaultIndexPath), data, 0600))
	requireACL(t, os.WriteFile(filepath.Join(dir, "shared.txt"), []byte("SharedNeedle "+marker+"\n"), 0600))
	for _, args := range [][]string{{"init", "-b", "main"}, {"add", "."}, {"commit", "-m", "fixture"}} {
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir, "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("create fixture: %v %s", err, out)
		}
	}
	return "file://" + dir
}

func indexPermissionRepo(t *testing.T, db requestBackend, dir, name, origin string, focused bool) {
	t.Helper()
	ctx := t.Context()
	requireACL(t, reposync.Mirror(ctx, origin, reposync.RepoDir(dir, name)))
	requireACL(t, db.UpsertRepo(ctx, store.Repo{Name: name, CloneURL: origin, DefaultBranch: "main"}))
	requireACL(t, store.EnqueuePending(ctx, db, store.JobIndex, name, false))
	job, err := db.ClaimJob(ctx, store.JobIndex, "acl-worker")
	requireACL(t, err)
	requireACL(t, db.SetJobStatus(ctx, *job, store.StatusRunning, ""))
	bin, err := indexer.FindBinary()
	requireACL(t, err)
	ix := indexer.Indexer{Snapshots: config.NewSnapshots(&config.Config{}), Store: db, DataDir: dir, Bin: bin}
	if focused {
		ix.FocusedBin, err = focusedindex.FindBinary()
		requireACL(t, err)
		ix.AnalysisUnits = map[string]analysisunit.Scope{
			name: {Repository: name, Name: "shared", Primary: []string{"shared.txt"}},
		}
	}
	requireACL(t, ix.Handle(ctx, *job))
	requireACL(t, db.SetJobStatus(ctx, *job, store.StatusDone, ""))
}

// Even if a failing provider returns partial results, discard every grant.
type permissionReader struct {
	store.PermissionStore
	fail atomic.Bool
}

func (r *permissionReader) ListPermittedRepos(ctx context.Context, keys []string) ([]string, error) {
	names, err := r.PermissionStore.ListPermittedRepos(ctx, keys)
	if r.fail.Load() {
		return names, errors.New("fixture permission read failed")
	}
	return names, err
}

type permissionClient struct {
	base    string
	browser *http.Client
	key     *http.Client
	mcp     *sdk.ClientSession
}

func loginWithKey(t *testing.T, base, email string) (browserClient, keyClient *http.Client, csrf string) {
	t.Helper()
	jar, err := cookiejar.New(nil)
	requireACL(t, err)
	browser := &http.Client{Jar: jar}
	headers := http.Header{"Content-Type": {"application/json"}}
	login := assertStatus(t, browser, "POST", base+"/api/auth/login", fmt.Sprintf(`{"email":%q,"password":"integration-password"}`, email), headers, http.StatusOK, "")
	var session struct {
		CSRF string `json:"csrf_token"`
	}
	requireACL(t, json.Unmarshal(login, &session))
	headers.Set("X-CSRF-Token", session.CSRF)
	created := assertStatus(t, browser, "POST", base+"/api/auth/keys", `{"name":"acl"}`, headers, http.StatusCreated, "")
	var key struct{ Token string }
	requireACL(t, json.Unmarshal(created, &key))
	if key.Token == "" {
		t.Fatal("missing key")
	}
	client := &http.Client{Transport: mcpBearerTransport{token: key.Token}}
	return browser, client, session.CSRF
}

func loginPermissionClient(t *testing.T, base, email string) permissionClient {
	t.Helper()
	browser, client, _ := loginWithKey(t, base, email)
	return connectPermissionClient(t, base, browser, client)
}

func connectPermissionClient(t *testing.T, base string, browser, client *http.Client) permissionClient {
	t.Helper()
	mcpClient := sdk.NewClient(&sdk.Implementation{Name: "permissions", Version: "1"}, nil)
	conn, err := mcpClient.Connect(t.Context(), &sdk.StreamableClientTransport{
		Endpoint: base + "/api/mcp", HTTPClient: client, MaxRetries: -1, DisableStandaloneSSE: true,
	}, nil)
	requireACL(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return permissionClient{base, browser, client, conn}
}

func (c permissionClient) tool(t *testing.T, name string, args map[string]any, allowed bool) []byte {
	t.Helper()
	result, err := c.mcp.CallTool(t.Context(), &sdk.CallToolParams{Name: name, Arguments: args})
	requireACL(t, err)
	if !allowed {
		if !result.IsError || len(result.Content) != 1 || result.StructuredContent != nil {
			t.Fatalf("%s: expected unknown repository", name)
		}
		msg, ok := result.Content[0].(*sdk.TextContent)
		if !ok || !strings.Contains(msg.Text, "unknown repo") {
			t.Fatalf("%s: wrong denial", name)
		}
		return []byte(msg.Text)
	}
	if result.IsError {
		t.Fatalf("%s: unexpected tool error", name)
	}
	raw, err := json.Marshal(result.StructuredContent)
	requireACL(t, err)
	return raw
}

func checkPermissionSearch(t *testing.T, repo, marker string, raw []byte) {
	t.Helper()
	var got search.Result
	requireACL(t, json.Unmarshal(raw, &got))
	n := 0
	if repo != "" {
		n = 1
	}
	if len(got.Files) != n || got.Stats.MatchCount != n || got.Stats.FileCount != n {
		t.Fatalf("search %s: files=%d stats=%+v", repo, len(got.Files), got.Stats)
	}
	if n == 1 {
		f := got.Files[0]
		if f.Repo != repo || f.Path != "shared.txt" || len(f.Chunks) != 1 || strings.TrimSpace(f.Chunks[0].Content) != "SharedNeedle "+marker {
			t.Fatalf("unexpected search result: %+v", f)
		}
	}
}

func (c permissionClient) search(t *testing.T, repo, marker string) {
	t.Helper()
	for _, client := range []*http.Client{c.browser, c.key} {
		checkPermissionSearch(t, repo, marker, assertStatus(t, client, "GET", c.base+"/api/search?q=SharedNeedle", "", nil, http.StatusOK, ""))
	}
	checkPermissionSearch(t, repo, marker, c.tool(t, "search_code", map[string]any{"query": "SharedNeedle"}, true))
}

func (c permissionClient) navigate(t *testing.T, repo, marker string, allowed bool) {
	t.Helper()
	for _, read := range []bool{true, false} {
		request := func(name string, allow bool) (string, string) {
			t.Helper()
			method := "find_definitions"
			path := "/api/find_definitions?path=use/use.go&line=1&character=29"
			args := map[string]any{"repo": name, "path": "use/use.go", "line": 1, "character": 29}
			if read {
				method = "read_file"
				path = "/api/source?path=shared.txt"
				args = map[string]any{"repo": name, "path": "shared.txt"}
			}
			status := http.StatusNotFound
			if allow {
				status = http.StatusOK
			}
			endpoint := c.base + path + "&repo=" + url.QueryEscape(name)
			body := assertStatus(t, c.browser, "GET", endpoint, "", nil, status, "")
			keyed := assertStatus(t, c.key, "GET", endpoint, "", nil, status, "")
			if !bytes.Equal(body, keyed) {
				t.Fatalf("%s: session and named key responses differ", method)
			}
			out := c.tool(t, method, args, allow)
			if allow {
				for _, raw := range [][]byte{body, out} {
					if read {
						var f struct{ Content string }
						requireACL(t, json.Unmarshal(raw, &f))
						if strings.TrimSpace(f.Content) != "SharedNeedle "+marker {
							t.Fatal("wrong source")
						}
					} else {
						var def codenav.DefinitionResult
						requireACL(t, json.Unmarshal(raw, &def))
						if !def.Available || def.Location == nil || def.Location.Repo != name || def.Location.Path != "lib/rocket.go" {
							t.Fatalf("wrong definition: %+v", def)
						}
					}
				}
			}
			return strings.ReplaceAll(string(body), name, "R"), strings.ReplaceAll(string(out), name, "R")
		}
		body, out := request(repo, allowed)
		if !allowed {
			missing, unknown := request("example.com/absent", false)
			if body != missing || out != unknown {
				t.Fatalf("denial differs from missing repo: HTTP %s / %s, MCP %s / %s", body, missing, out, unknown)
			}
		}
	}
}

func TestPostgresPermissionVisibility(t *testing.T) {
	const alpha, beta = "example.com/alpha", "example.com/beta"
	originA, originB := permissionOrigin(t, "alphaOnly"), permissionOrigin(t, "betaOnly")
	for _, backend := range []string{"surrealkv", "postgresql"} {
		t.Run(backend, func(t *testing.T) {
			dir := t.TempDir()
			ctx := t.Context()
			db := requestDB(t, backend, dir, "phebs_visibility")
			t.Cleanup(func() { requireACL(t, db.Close(context.Background())) })
			indexPermissionRepo(t, db, dir, alpha, originA, false)
			indexPermissionRepo(t, db, dir, beta, originB, false)
			requireACL(t, db.SetRepoPermissions(ctx, alpha, []string{" Host:Alice ", "host:alice"}))
			requireACL(t, db.SetRepoPermissions(ctx, beta, []string{"host:bob"}))
			reader := &permissionReader{PermissionStore: db}
			visible := repositoryVisibility(&config.Permissions{Users: map[string][]string{
				"Alice@example.com": {"HOST:ALICE"}, "bob@example.com": {"host:bob"},
			}}, reader)
			engine, err := search.Open(filepath.Join(dir, "index"), db)
			requireACL(t, err)
			t.Cleanup(engine.Close)
			engine.Visible = visible
			nav := codenav.New(codenav.Options{DataDir: dir})
			apiHandler := api.New(api.Options{Version: "test", DataDir: dir, Store: db, Search: engine, CodeNav: nav, Visible: visible})
			tools := phebsmcp.NewServer(phebsmcp.Options{Version: "test", DataDir: dir, Store: db, Search: engine, CodeNav: nav, Visible: visible})
			mcpHandler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return tools }, &sdk.StreamableHTTPOptions{Stateless: true})
			secure := false
			svc, err := auth.New(ctx, auth.Options{Store: db, Config: config.Auth{CookieSecure: &secure, BootstrapUser: config.BootstrapUser{
				Email: "admin@example.com", Password: "integration-password",
			}}})
			requireACL(t, err)
			t.Cleanup(svc.WaitCleanup)
			admin, err := db.GetUserByEmail(ctx, "admin@example.com")
			requireACL(t, err)
			handler := newHTTPHandler(svc, apiHandler, mcpHandler, http.NotFoundHandler(), http.NotFoundHandler(), config.Server{})
			pg, isPostgres := db.(*postgres.Store)
			if isPostgres {
				deps := &serveDeps{ctx: ctx, cfg: &config.Config{}, st: pg}
				handler = deps.admitStoreRequests(handler)
			}
			server := httptest.NewServer(handler)
			t.Cleanup(server.Close)
			user := func(name string) permissionClient {
				email := name + "@example.com"
				now := time.Now().UTC()
				_, err := db.CreateUser(ctx, store.User{ID: name, Email: email, NormalizedEmail: email, PasswordHash: admin.PasswordHash, CreatedAt: now, UpdatedAt: now})
				requireACL(t, err)
				return loginPermissionClient(t, server.URL, email)
			}
			alice, bob := user("alice"), user("bob")
			if isPostgres {
				browser, _, _ := loginWithKey(t, server.URL, "admin@example.com")
				// Keep reauthentication and repository visibility in ordinary CI.
				assertStatus(t, alice.browser, "POST", server.URL+"/api/auth/login",
					`{"email":"alice@example.com","password":"integration-password"}`,
					http.Header{"Content-Type": {"application/json"}}, http.StatusOK, "csrf_token")
				for _, client := range []*http.Client{alice.browser, alice.key, browser} {
					assertStatus(t, client, "GET", server.URL+"/api/repos", "", nil, http.StatusOK, "example.com/alpha")
				}
				if os.Getenv("PHEBS_MEASURE_PATHS") == "1" {
					measureAuthenticatedSearch(t, alice, 15)
					measureGenerationRetry(t, pg)
					return
				}
				if os.Getenv("PHEBS_MEASURE_OWNER") == "1" {
					measureOwnerWork(t, pg, alice, browser)
				}
			}
			t.Run("concurrent folder browsing", func(t *testing.T) {
				target := server.URL + "/api/folder_contents?repo=" + url.QueryEscape(alpha)
				for i := range 12 {
					t.Run(strconv.Itoa(i), func(t *testing.T) {
						t.Parallel()
						data := assertStatus(t, alice.browser, "GET", target, "", nil, http.StatusOK, `"name":"shared.txt"`)
						if !json.Valid(data) {
							t.Fatal("folder response must be a single JSON document")
						}
					})
				}
			})
			t.Run("publication", func(t *testing.T) {
				checkPublicationRetry(t, db, dir, alpha, beta, alice, bob)
			})
			alice.search(t, alpha, "alphaOnly")
			bob.search(t, beta, "betaOnly")
			alice.navigate(t, alpha, "alphaOnly", true)
			alice.navigate(t, beta, "", false)
			bob.navigate(t, beta, "betaOnly", true)
			bob.navigate(t, alpha, "", false)

			// Keep the login cookie, named key and MCP client alive throughout.
			requireACL(t, db.SetRepoPermissions(ctx, alpha, nil))
			alice.search(t, "", "")
			alice.navigate(t, alpha, "", false)
			bob.search(t, beta, "betaOnly")
			reader.fail.Store(true)
			bob.search(t, "", "")
			bob.navigate(t, beta, "", false)
			reader.fail.Store(false)
			bob.search(t, beta, "betaOnly")
			requireACL(t, db.DeleteRepo(ctx, beta))
			requireACL(t, db.UpsertRepo(ctx, store.Repo{Name: beta, CloneURL: originB, DefaultBranch: "main"}))
			names, err := db.ListPermittedRepos(ctx, []string{"host:bob"})
			requireACL(t, err)
			if len(names) != 0 {
				t.Fatal("recreated repo inherited grants")
			}
		})
	}
}

// Give Alice two matching repositories so a silent omission would look
// like a successful partial search. Bob cannot see either publication.
func checkPublicationRetry(t *testing.T, db requestBackend, dir, whole, other string, alice, bob permissionClient) {
	t.Helper()
	const focused = "example.com/focused"
	indexPermissionRepo(t, db, dir, focused, permissionOrigin(t, "focusedOnly"), true)
	requireACL(t, db.SetRepoPermissions(t.Context(), focused, []string{"host:alice"}))
	t.Cleanup(func() { requireACL(t, db.SetRepoPermissions(context.Background(), focused, nil)) })
	args := map[string]any{"query": "SharedNeedle"}
	target := alice.base + "/api/search?q=SharedNeedle"
	checkBoth := func() {
		t.Helper()
		for _, body := range [][]byte{
			assertStatus(t, alice.browser, "GET", target, "", nil, http.StatusOK, ""),
			alice.tool(t, "search_code", args, true),
		} {
			var result search.Result
			requireACL(t, json.Unmarshal(body, &result))
			if len(result.Files) != 2 || !bytes.Contains(body, []byte("alphaOnly")) || !bytes.Contains(body, []byte("focusedOnly")) {
				t.Fatalf("expected both matches, got %s", body)
			}
		}
	}
	checkBoth()
	for _, tc := range []struct{ name, repo string }{{"whole", whole}, {"focused", focused}} {
		t.Run(tc.name, func(t *testing.T) {
			repo := tc.repo
			marker := filepath.Join(dir, "index", focusedindex.PublishingName(repo))
			requireACL(t, os.WriteFile(marker, []byte(repo+"\n"), 0600))
			t.Cleanup(func() { requireACL(t, os.Remove(marker)) })
			t.Run("HTTP", func(t *testing.T) {
				for _, client := range []*http.Client{alice.browser, alice.key} {
					body := assertStatus(t, client, "GET", target, "", nil, http.StatusConflict, api.SearchGenerationWarmingDetail)
					var problem struct{ Detail string }
					requireACL(t, json.Unmarshal(body, &problem))
					if problem.Detail != api.SearchGenerationWarmingDetail || bytes.Contains(body, []byte("example.com/")) || bytes.Contains(body, []byte(`"files"`)) {
						t.Fatalf("unsafe retry response: %s", body)
					}
				}
			})
			t.Run("MCP", func(t *testing.T) {
				result, err := alice.mcp.CallTool(t.Context(), &sdk.CallToolParams{Name: "search_code", Arguments: args})
				requireACL(t, err)
				if !result.IsError || result.StructuredContent != nil || len(result.Content) != 1 {
					t.Fatalf("expected only a retry error, got %+v", result)
				}
				msg, ok := result.Content[0].(*sdk.TextContent)
				if !ok || msg.Text != api.SearchGenerationWarmingDetail {
					t.Fatalf("unexpected retry detail: %+v", msg)
				}
			})
			bob.search(t, other, "betaOnly")
		})
		checkBoth()
	}
}
