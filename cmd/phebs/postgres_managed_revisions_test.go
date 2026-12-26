//go:build postgresintegration

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"testing"

	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/config"
	reposync "github.com/bmeddeb/phebs/internal/sync"
)

// Exercise the same session, worker and search path on both stores. The old
// editor must be refused even when a fresh process starts at generation one.
func TestPostgresManagedRevisions(t *testing.T) {
	for _, backend := range []string{"postgresql", "surrealdb"} {
		t.Run(backend, func(t *testing.T) {
			origin := "file://" + revisionOrigin(t)
			repo, err := reposync.RepoName(origin)
			requireACL(t, err)
			insecure := false
			cfg := config.Config{
				Auth:             config.Auth{CookieSecure: &insecure, BootstrapUser: config.BootstrapUser{Email: profileEmail, Password: "integration-password", DisplayName: "Operator"}},
				Sync:             config.Sync{PollInterval: "250ms", ResyncInterval: "0"},
				Connections:      []config.Connection{{Name: "source", Type: "git", URL: origin}},
				ManagedRevisions: []string{repo},
			}
			cfg.Server.DataDir = t.TempDir()
			if backend == "postgresql" {
				cfg.Storage = reloadPostgresStorage(t, "phebs_managed_revisions")
			}
			srv := startProfile(t, cfg)
			browser, _, csrf := loginWithKey(t, srv.base, profileEmail)
			srv.wait(t, browser, "/api/search?q=defaultOnlyNeedle", "main.go")
			initial, err := os.ReadFile(srv.configPath)
			requireACL(t, err)
			read := func() api.RepoRevisions {
				t.Helper()
				var active api.RepoRevisions
				requireACL(t, json.Unmarshal(srv.wait(t, browser, api.RepoRevisionsPath+"?repo="+url.QueryEscape(repo), "edit_token"), &active))
				if active.EditToken == "" || active.Repo != repo {
					t.Fatal("missing managed editor")
				}
				return active
			}
			post := func(draft api.RepoRevisions, status int) []byte {
				t.Helper()
				body, err := json.Marshal(api.RevisionSaveRequest{Repo: repo, Version: draft.Version, EditToken: draft.EditToken, Revisions: draft.Revisions})
				requireACL(t, err)
				return assertStatus(t, browser, http.MethodPost, srv.base+api.RepoRevisionsPath+"/save", string(body), http.Header{"Content-Type": {"application/json"}, "X-CSRF-Token": {csrf}}, status, "")
			}
			draft := read()
			draft.Revisions = []api.RevisionMapping{{Selector: "stable", Ref: "refs/heads/release/1"}}
			var saved api.SavedRepoRevisions
			requireACL(t, json.Unmarshal(post(draft, 200), &saved))
			if saved.Version != draft.Version+1 || saved.Scheduling != "scheduled" || saved.DurabilityUncertain {
				t.Fatalf("unexpected save %d %q", saved.Version, saved.Scheduling)
			}
			query := "/api/search?q=" + url.QueryEscape("releaseOnlyNeedle rev:stable")
			srv.wait(t, browser, query, "release.go")
			post(draft, 409)
			after, err := os.ReadFile(srv.configPath)
			requireACL(t, err)
			if !bytes.Equal(initial, after) {
				t.Fatal("save changed YAML")
			}
			srv.stop(t, false)
			srv = startProfile(t, cfg)
			browser, _, csrf = loginWithKey(t, srv.base, profileEmail)
			next := read()
			if next.Version != draft.Version || next.EditToken == draft.EditToken || len(next.Revisions) != 1 || next.Revisions[0] != draft.Revisions[0] {
				t.Fatal("restart lost edit or reused token")
			}
			post(draft, 409)
			srv.wait(t, browser, query, "release.go")
			next.Revisions = []api.RevisionMapping{}
			post(next, 200)
			srv.until(t, browser, "/api/repo-status", func(b []byte) bool {
				return bytes.Contains(b, []byte(`"selector":"HEAD"`)) && !bytes.Contains(b, []byte(`"selector":"stable"`))
			})
			srv.wait(t, browser, "/api/search?q=defaultOnlyNeedle", "main.go")
			srv.stop(t, false)
		})
	}
}
