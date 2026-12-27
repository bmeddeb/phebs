//go:build postgresintegration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/analysisunit"
	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/focusedindex"
	"github.com/bmeddeb/phebs/internal/indexer"
	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/store"
	reposync "github.com/bmeddeb/phebs/internal/sync"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"gopkg.in/yaml.v3"
)

// The index worker calls this after the filesystem publication, while the
// real marker still protects the pending database change. Keep the database
// worker's lease check on stores that support it.
type continuityPublisher struct {
	store.Store
	beforeCommit func(string)
}

func (p continuityPublisher) IndexJobContext(ctx context.Context, job store.Job) (context.Context, error) {
	if s, ok := p.Store.(interface {
		IndexJobContext(context.Context, store.Job) (context.Context, error)
	}); ok {
		return s.IndexJobContext(ctx, job)
	}
	return ctx, nil
}

func (p continuityPublisher) SetRepoIndexedState(ctx context.Context, name, head string, revs []store.IndexedRevision, unit *analysisunit.State, at time.Time) error {
	p.beforeCommit(name)
	return p.Store.SetRepoIndexedState(ctx, name, head, revs, unit, at)
}

func TestPostgresSearchContinuity(t *testing.T) {
	for _, backend := range []string{"surrealdb", "postgresql"} {
		for _, edit := range []string{"signal", "browser", "head"} {
			t.Run(backend+"/"+edit, func(t *testing.T) {
				checkSearchContinuity(t, backend, edit)
			})
		}
	}
}

const continuityRef = "refs/heads/release/1"
const continuityQuery = "releaseOnlyNeedle rev:stable"

func checkSearchContinuity(t *testing.T, backend, edit string) {
	ctx := t.Context()
	origin := revisionOrigin(t)
	aURL, bURL := "file://"+origin, permissionOrigin(t, "betaOnly")
	a, err := reposync.RepoName(aURL)
	requireACL(t, err)
	b, err := reposync.RepoName(bURL)
	requireACL(t, err)
	secure := false
	cfg := config.Config{
		Auth: config.Auth{CookieSecure: &secure, BootstrapUser: config.BootstrapUser{
			Email: profileEmail, Password: "integration-password", DisplayName: "Operator",
		}},
		Connections: []config.Connection{{Name: "alpha", Type: "git", URL: aURL}, {Name: "beta", Type: "git", URL: bURL}},
		Permissions: &config.Permissions{Users: map[string][]string{
			"both@example.com": {"host:both"}, "limited@example.com": {"host:limited"},
		}},
	}
	cfg.Server.DataDir = t.TempDir()
	if edit == "browser" {
		cfg.ManagedRevisions = []string{a}
	}
	if backend == "postgresql" {
		cfg.Storage = reloadPostgresStorage(t, "phebs_continuity_"+edit)
	}
	d, path := openRetirementStore(t, cfg)
	d.ctx, d.cancel = context.WithCancel(ctx)
	d.exact = &serveExact{}
	d.searchGenerationPins = &focusedindex.SearchGenerationPins{}
	newServeBackground(d)
	t.Cleanup(func() {
		d.runDeferred(new(error))
		requireACL(t, d.st.Close(context.Background()))
	})
	requireACL(t, d.loadManagedRevisions())
	d.snapshots = config.NewSnapshots(d.cfg)
	bin, err := indexer.FindBinary()
	requireACL(t, err)
	ix := &indexer.Indexer{DataDir: cfg.Server.DataDir, Bin: bin, Store: d.st, Snapshots: d.snapshots}
	drain := func() {
		t.Helper()
		if failures := revisionDrain(t, ctx, d.st, ix, d); len(failures) != 0 {
			t.Fatalf("revision queue failed: %v", failures)
		}
	}
	requireACL(t, reposync.EnqueueMissing(ctx, d.st, d.cfg))
	drain()
	alpha, err := d.st.GetRepo(ctx, a)
	requireACL(t, err)
	beta, err := d.st.GetRepo(ctx, b)
	requireACL(t, err)
	head := continuityHit{a, "main.go", alpha.IndexedCommitHash, "defaultOnlyNeedle"}
	unrelated := continuityHit{b, "shared.txt", beta.IndexedCommitHash, "betaOnly"}
	commit, err := reposync.ResolveCommit(ctx, origin, continuityRef)
	requireACL(t, err)
	release := continuityHit{a, "release.go", commit, "releaseOnlyNeedle"}

	requireACL(t, d.st.SetRepoPermissions(ctx, a, []string{"host:both"}))
	requireACL(t, d.st.SetRepoPermissions(ctx, b, []string{"host:both", "host:limited"}))
	requireACL(t, newServeAuth(d))
	newServeVisibility(d)
	requireACL(t, openServeSearcher(d))
	search.SetContinuityDeadline(d.searcher)
	ix.BeginRevisionChange = d.searcher.BeginRevisionChange
	opts, err := newServeAPIOptions(d)
	requireACL(t, err)
	handler, err := newServeHTTPHandlers(d, opts, t421ExactFinalAuthorityRead{}, t421ExactFinalAuthorityRead{})
	requireACL(t, err)
	startServeReload(d)
	srv := httptest.NewServer(d.admitStoreRequests(handler))
	t.Cleanup(srv.Close)
	admin, err := d.st.GetUserByEmail(ctx, profileEmail)
	requireACL(t, err)
	user := func(name string) permissionClient {
		email := name + "@example.com"
		now := time.Now().UTC()
		_, err := d.st.CreateUser(ctx, store.User{ID: name, Email: email, NormalizedEmail: email, PasswordHash: admin.PasswordHash, CreatedAt: now, UpdatedAt: now})
		requireACL(t, err)
		return loginPermissionClient(t, srv.URL, email)
	}
	both, limited := user("both"), user("limited")
	if edit == "head" {
		checkChangingHead(t, d, ix, origin, both, limited, head, unrelated)
		return
	}
	browser, _, csrf := loginWithKey(t, srv.URL, profileEmail)
	check := func(phase string) {
		probeContinuity(t, phase, both, limited, unrelated, head.needle)
		t.Run(phase+"/HEAD", func(t *testing.T) { probeSearch(t, both, head.needle, head) })
	}
	check("initial")
	for _, action := range []string{"add", "retire"} {
		add := action == "add"
		start := time.Now()
		if edit == "browser" {
			saveContinuitySelector(t, browser, srv.URL, csrf, a, add)
		} else {
			cfg.Revisions = nil
			if add {
				cfg.Revisions = config.RevisionAllowlist{a: {"stable": continuityRef}}
			}
			raw, err := yaml.Marshal(cfg)
			requireACL(t, err)
			rewriteReloadConfig(t, path, string(raw))
			prior := d.reloadStatusSnapshot().LastAttempt
			requireACL(t, syscall.Kill(os.Getpid(), syscall.SIGHUP))
			for d.reloadStatusSnapshot().LastAttempt == prior {
				if time.Since(start) > 5*time.Second {
					t.Fatal("SIGHUP timed out")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if attempt := d.reloadStatusSnapshot().LastAttempt; attempt.Outcome != "accepted" {
				t.Fatalf("SIGHUP failed: %+v", attempt)
			}
		}
		if change := d.reloadStatusSnapshot().LastRevisionChange; change == nil || change.Scheduling != "scheduled" || change.Generation != d.snapshots.Current().Generation {
			t.Fatalf("expected scheduled revision change: %+v", change)
		}
		check(action + "/accepted-queued")
		resume := holdContinuityPublication(t, d, ix, a, func() { check(action + "/publishing") })
		published := time.Now()
		row, err := d.st.GetRepo(ctx, a)
		requireACL(t, err)
		if row.IndexedCommitHash != head.ref {
			t.Fatal("expected completed publication with unchanged HEAD")
		}
		if add && (len(row.IndexedRevisions) != 2 || row.IndexedRevisions[1].Commit != commit) || !add && len(row.IndexedRevisions) != 1 {
			t.Fatalf("wrong revision set: %+v", row.IndexedRevisions)
		}
		// No query or readiness poll between publication and this first
		// search. The load admission barrier keeps the interval deterministic.
		time.Sleep(100 * time.Millisecond)
		check(action + "/idle-held")
		assertSelectorHidden(t, limited)
		if !add {
			assertSelectorHidden(t, both)
		}
		ready := time.Now()
		resume()
		if add {
			t.Run("first-current", func(t *testing.T) { probeSearch(t, both, continuityQuery, release) })
			t.Logf("first current HTTP and MCP hits from edit=%s publication=%s release=%s", time.Since(start), time.Since(published), time.Since(ready))
		} else {
			assertSelectorHidden(t, both)
		}
		search.WaitForRevisionReader(t, d.searcher, a)
		check(action + "/ready")
	}
}

func holdContinuityPublication(t *testing.T, d *serveDeps, ix *indexer.Indexer, repo string, publishing func()) func() {
	t.Helper()
	var resume func()
	ix.Store = continuityPublisher{d.st, func(name string) {
		if name != repo || resume != nil || !focusedindex.IsPublishing(d.indexDir, repo) {
			t.Fatalf("unexpected publication of %q", name)
		}
		publishing()
		resume = search.HoldWholeLoads(t, d.searcher)
	}}
	if failures := revisionDrain(t, t.Context(), d.st, ix, d); len(failures) != 0 {
		t.Fatalf("revision queue failed: %v", failures)
	}
	if resume == nil || focusedindex.IsPublishing(d.indexDir, repo) {
		t.Fatal("expected completed publication")
	}
	return resume
}

// Change a value on the same line so a result that labels old bytes with
// the new commit (or vice versa) fails even if the match count is correct.
func checkChangingHead(t *testing.T, d *serveDeps, ix *indexer.Indexer, origin string, both, limited permissionClient, a, b continuityHit) {
	ctx := t.Context()
	query := a.needle + " repo:^" + regexp.QuoteMeta(a.repo) + "$"
	check := func(phase string, want continuityHit) {
		probeContinuity(t, phase, both, limited, b, a.needle)
		t.Run(phase+"/HEAD", func(t *testing.T) { probeSearch(t, both, query, want) })
		t.Run(phase+"/combined", func(t *testing.T) { probeSearch(t, both, a.needle+" or "+b.needle, want, b) })
	}
	prior := a
	prior.needle += " = true"
	check("initial", prior)
	for _, action := range []string{"advance", "return"} {
		next := a
		if action == "advance" {
			requireACL(t, os.WriteFile(filepath.Join(origin, a.path), []byte("package main\nvar defaultOnlyNeedle = false\n"), 0o644))
			revisionGit(t, origin, "commit", "-am", "advance HEAD")
			var err error
			next.ref, err = reposync.Head(ctx, origin)
			requireACL(t, err)
			next.needle += " = false"
		} else {
			// Return to the original commit via prior-generation reactivation.
			revisionGit(t, origin, "reset", "--hard", a.ref)
			next.needle += " = true"
		}
		start := time.Now()
		requireACL(t, store.EnqueuePending(ctx, d.st, store.JobFetch, a.repo, false))
		check(action+"/queued", prior)
		resume := holdContinuityPublication(t, d, ix, a.repo, func() { check(action+"/publishing", prior) })
		published := time.Now()
		row, err := d.st.GetRepo(ctx, a.repo)
		requireACL(t, err)
		if next.ref == prior.ref || row.IndexedCommitHash != next.ref {
			t.Fatalf("expected HEAD change from %s to %s, got %s", prior.ref, next.ref, row.IndexedCommitHash)
		}
		// No search or readiness poll between the store commit and the
		// unfiltered idle probe. Both transports must still see prior.
		time.Sleep(100 * time.Millisecond)
		check(action+"/idle-held", prior)
		ready := time.Now()
		resume()
		search.WaitForRevisionReader(t, d.searcher, a.repo)
		t.Run(action+"/first-current", func(t *testing.T) { probeSearch(t, both, query, next) })
		t.Logf("first current HTTP and MCP hits from edit=%s publication=%s release=%s", time.Since(start), time.Since(published), time.Since(ready))
		check(action+"/ready", next)
		prior = next
	}
}

func saveContinuitySelector(t *testing.T, browser *http.Client, base, csrf, repo string, add bool) {
	t.Helper()
	path := base + api.RepoRevisionsPath
	raw := assertStatus(t, browser, http.MethodGet, path+"?repo="+url.QueryEscape(repo), "", nil, http.StatusOK, "edit_token")
	var state api.RepoRevisions
	requireACL(t, json.Unmarshal(raw, &state))
	rows := []api.RevisionMapping{}
	if add {
		rows = append(rows, api.RevisionMapping{Selector: "stable", Ref: continuityRef})
	}
	body, err := json.Marshal(api.RevisionSaveRequest{Repo: repo, Version: state.Version, EditToken: state.EditToken, Revisions: rows})
	requireACL(t, err)
	headers := http.Header{"Content-Type": {"application/json"}, "X-CSRF-Token": {csrf}}
	var saved api.SavedRepoRevisions
	requireACL(t, json.Unmarshal(assertStatus(t, browser, http.MethodPost, path+"/save", string(body), headers, http.StatusOK, ""), &saved))
	if saved.Version != state.Version+1 || saved.DurabilityUncertain || saved.Scheduling != "scheduled" {
		t.Fatalf("unexpected revision save: %+v", saved)
	}
}

func assertSelectorHidden(t *testing.T, client permissionClient) {
	t.Helper()
	result, err := client.mcp.CallTool(t.Context(), &sdk.CallToolParams{Name: "search_code", Arguments: map[string]any{"query": continuityQuery}})
	requireACL(t, err)
	if !result.IsError || result.StructuredContent != nil || len(result.Content) != 1 {
		t.Fatal("unexpected visible release")
	}
	if text, ok := result.Content[0].(*sdk.TextContent); !ok || text.Text != `revision "stable" is not indexed in any visible repository` {
		t.Fatalf("unexpected revision denial: %+v", result.Content[0])
	}
}
