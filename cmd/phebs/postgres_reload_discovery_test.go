//go:build postgresintegration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/config"
	reposync "github.com/bmeddeb/phebs/internal/sync"
	"gopkg.in/yaml.v3"
)

// Use the real serve process and Git transport on loopback. Only the code
// host listing responses are synthetic. No periodic resync or local watcher
// can make a missed reload or webhook appear to have worked.
func TestPostgresReloadDiscovery(t *testing.T) {
	for _, backend := range []string{"postgresql", "surrealdb"} {
		t.Run(backend, func(t *testing.T) { checkReloadDiscovery(t, backend) })
	}
}

func checkReloadDiscovery(t *testing.T, backend string) {
	const old = "fixture-before-rotation"
	const fresh = "fixture-after-rotation"
	const secret = "fixture-webhook"
	root := t.TempDir()
	origin := strings.TrimPrefix(permissionOrigin(t, "DiscoveryMarker"), "file://")
	bare := filepath.Join(root, "team", "api.git")
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("fixture git: %v %.200s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("clone", "--bare", origin, bare)
	publish := func(marker string) {
		t.Helper()
		requireACL(t, os.WriteFile(filepath.Join(origin, "shared.txt"), []byte("SharedNeedle "+marker+"\n"), 0600))
		git("-C", origin, "-c", "user.name=test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-am", "advance")
		git("-C", origin, "push", bare, "main")
	}

	transport := &cgi.Handler{Path: filepath.Join(git("--exec-path"), "git-http-backend"), Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	events := make(chan string, 32)
	record := func(name string) {
		select {
		case events <- name:
		default:
			t.Error("unexpected discovery loop")
		}
	}
	listing, releaseListing := context.WithCancel(t.Context())
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/repos/team/api":
			switch r.Header.Get("Authorization") {
			case "token " + old:
				record("list-old")
				select {
				case <-listing.Done():
				case <-r.Context().Done():
					return
				}
			case "token " + fresh:
				record("list-new")
			default:
				t.Error("unexpected listing credential")
				w.WriteHeader(401)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":7,"full_name":"team/api","clone_url":"http://%s/team/api.git","default_branch":"main"}`, r.Host)
		case "/api/v4/groups/other/projects":
			if r.Header.Get("Authorization") != "Bearer "+fresh {
				t.Error("unexpected group credential")
			}
			record("group")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("[]"))
		case "/team/api.git/info/refs", "/team/api.git/git-upload-pack":
			user, pass, ok := r.BasicAuth()
			if !ok || pass != "" || (user != old && user != fresh) {
				t.Error("unexpected mirror credential")
				w.WriteHeader(401)
				return
			}
			if r.URL.Path == "/team/api.git/info/refs" {
				if user == old {
					record("git-old")
				} else {
					record("git-new")
				}
			}
			transport.ServeHTTP(w, r)
		default:
			t.Errorf("unexpected fixture path %q", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer host.Close()
	defer releaseListing()
	insecure := false
	cfg := config.Config{
		Auth:    config.Auth{CookieSecure: &insecure, BootstrapUser: config.BootstrapUser{Email: profileEmail, Password: "integration-password", DisplayName: "Operator"}},
		Sync:    config.Sync{PollInterval: "250ms", ResyncInterval: "0"},
		Webhook: config.Webhook{Secret: secret},
	}
	cfg.Server.DataDir = t.TempDir()
	if backend == "postgresql" {
		cfg.Storage = reloadPostgresStorage(t, "phebs_discovery")
	}
	srv := startProfile(t, cfg)
	_, client, _ := loginWithKey(t, srv.base, profileEmail)
	original, err := os.ReadFile(srv.configPath)
	requireACL(t, err)
	requireACL(t, yaml.Unmarshal(original, &cfg))
	reload := func() {
		t.Helper()
		raw, err := yaml.Marshal(cfg)
		requireACL(t, err)
		srv.reloadConfig(t, raw, "config reload accepted gen=")
	}
	expect := func(want ...string) {
		t.Helper()
		for _, name := range want {
			select {
			case got := <-events:
				if got != name {
					t.Fatalf("request %q, want %q", got, name)
				}
			case <-time.After(12 * time.Second):
				t.Fatalf("no %s request", name)
			}
		}
	}
	webhook := func(event, body string) {
		t.Helper()
		headers := http.Header{}
		headers.Set("X-GitHub-Event", event)
		headers.Set("X-Hub-Signature-256", webhookSignature([]byte(body), secret))
		assertStatus(t, http.DefaultClient, http.MethodPost, srv.base+"/api/webhook", body, headers, 202, "enqueued")
	}
	cfg.Connections = []config.Connection{{Name: "team", Type: "gitea", URL: host.URL, Repos: []string{"team/api"}, Token: old}}
	reload()
	expect("list-old")
	progress := func(generation uint64, pending int, running bool, cleanup string) {
		t.Helper()
		srv.until(t, client, api.ReloadStatusPath, func(raw []byte) bool {
			var s api.ReloadStatus
			requireACL(t, json.Unmarshal(raw, &s))
			if bytes.Contains(raw, []byte(old)) || bytes.Contains(raw, []byte(fresh)) || bytes.Contains(raw, []byte("team/api")) {
				t.Fatal("private discovery details in status")
			}
			p := s.Reconciliation
			return s.ActiveGeneration == generation && p != nil && p.Generation == generation && p.PendingDiscovery == pending && p.DiscoveryRunning == running && p.FailedDiscovery == 0 && p.Cleanup == cleanup && (running || p.Retirement == "idle")
		})
	}
	// The listing holds discovery. Status must not queue behind it.
	progress(2, 1, true, "disabled")
	releaseListing()
	expect("git-old")
	progress(2, 0, false, "disabled")
	srv.wait(t, client, "/api/search?q=SharedNeedle", "DiscoveryMarker")
	publish("RotationMarker")
	cfg.Connections[0].Token = fresh
	reload()
	expect("list-new", "git-new")
	srv.wait(t, client, "/api/search?q=SharedNeedle", "RotationMarker")
	// A push fetches one repository, without another host listing.
	publish("PushMarker")
	webhook("push", fmt.Sprintf(`{"repository":{"clone_url":%q}}`, host.URL+"/team/api.git"))
	expect("git-new")
	srv.wait(t, client, "/api/search?q=SharedNeedle", "PushMarker")
	webhook("repository", "{}")
	expect("list-new", "git-new")
	// Replace the remote target. Both discovery and a subsequent membership
	// event must now reach GitLab and never the removed Gitea connection.
	cfg.Connections = []config.Connection{{Name: "lab", Type: "gitlab", URL: host.URL, Groups: []string{"other"}, Token: fresh}}
	reload()
	expect("group")
	webhook("installation_repositories", "{}")
	expect("group")
	// Cleanup is disabled. The old claim disappears while authenticated
	// search continues to see the checkout and its last publication.
	srv.wait(t, client, "/api/repo-status", `"orphaned":true`)
	srv.wait(t, client, "/api/search?q=SharedNeedle", "PushMarker")
	srv.stop(t, false)
	logs, err := os.ReadFile(srv.logPath)
	requireACL(t, err)
	if bytes.Contains(logs, []byte(old)) || bytes.Contains(logs, []byte(fresh)) {
		t.Fatal("credential in diagnostics")
	}

	// Restart with cleanup on and a replacement owner. Its discovery must
	// run before retirement, even though no old claim remains on disk.
	cfg.Sync.CleanupOrphans = true
	cfg.Connections = []config.Connection{{Name: "replacement", Type: "gitea", URL: host.URL, Repos: []string{"team/api"}, Token: fresh}}
	srv = startProfile(t, cfg)
	_, client, _ = loginWithKey(t, srv.base, profileEmail)
	original, err = os.ReadFile(srv.configPath)
	requireACL(t, err)
	requireACL(t, yaml.Unmarshal(original, &cfg))
	expect("list-new", "git-new")
	srv.wait(t, client, "/api/repo-status", `"orphaned":false`)
	srv.wait(t, client, "/api/search?q=SharedNeedle", "PushMarker")
	name, err := reposync.RepoName(host.URL + "/team/api.git")
	requireACL(t, err)
	progress(1, 0, false, "idle")
	stage := filepath.Join(cfg.Server.DataDir, "index", ".phebs-build-other-worker")
	requireACL(t, os.Mkdir(stage, 0700))
	// Remove the final connection while a signed push is being processed.
	webhook("push", fmt.Sprintf(`{"repository":{"clone_url":%q}}`, host.URL+"/team/api.git"))
	cfg.Connections = []config.Connection{}
	reload()
	srv.until(t, client, "/api/repo-status", func(raw []byte) bool {
		_, err := os.Stat(reposync.RepoDir(cfg.Server.DataDir, name))
		return os.IsNotExist(err) && !bytes.Contains(raw, []byte(name))
	})
	srv.until(t, client, "/api/search?q=SharedNeedle", func(raw []byte) bool { return !bytes.Contains(raw, []byte("PushMarker")) })
	progress(2, 0, false, "idle")
	_, err = os.Stat(stage)
	requireACL(t, err)
	srv.stop(t, false)
}
