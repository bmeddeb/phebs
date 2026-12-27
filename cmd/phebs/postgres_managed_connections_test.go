//go:build postgresintegration

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
	reposync "github.com/bmeddeb/phebs/internal/sync"
)

// Start without connections or a watcher. The browser's first save must
// create both, and a later removal must preserve the second claimant.
func TestPostgresManagedConnections(t *testing.T) {
	for _, backend := range []string{"postgresql", "surrealdb"} {
		t.Run(backend, func(t *testing.T) {
			origin := permissionOrigin(t, "ConnectionStart")
			repo, err := reposync.RepoName(origin)
			requireACL(t, err)
			secure := false
			cfg := config.Config{
				Auth: config.Auth{CookieSecure: &secure, BootstrapUser: config.BootstrapUser{Email: profileEmail, Password: "integration-password", DisplayName: "Operator"}},
				Sync: config.Sync{PollInterval: "250ms", ResyncInterval: "0", CleanupOrphans: true},
				ManagedConnections: &config.ManagedConnectionPolicy{Enabled: true, Sources: []config.Connection{
					{Name: "local", Type: "git", URL: origin},
					{Name: "private", Type: "github", Token: "fixture-credential", Orgs: []string{"example"}},
				}},
			}
			cfg.Server.DataDir = t.TempDir()
			if backend == "postgresql" {
				cfg.Storage = reloadPostgresStorage(t, "phebs_managed_connections")
			}
			srv := startProfile(t, cfg)
			browser, _, csrf := loginWithKey(t, srv.base, profileEmail)
			initial, err := os.ReadFile(srv.configPath)
			requireACL(t, err)
			read := func() api.ConnectionAdmin {
				t.Helper()
				raw := srv.wait(t, browser, api.ConnectionsPath, "edit_token")
				if bytes.Contains(raw, []byte("fixture-credential")) {
					t.Fatal("credential in connections response")
				}
				var current api.ConnectionAdmin
				requireACL(t, json.Unmarshal(raw, &current))
				return current
			}
			post := func(path string, edit api.ConnectionEdit, status int) []byte {
				t.Helper()
				raw, err := json.Marshal(edit)
				requireACL(t, err)
				return assertStatus(t, browser, http.MethodPost, srv.base+api.ConnectionsPath+path, string(raw),
					http.Header{"Content-Type": {"application/json"}, "X-CSRF-Token": {csrf}}, status, "")
			}
			change := func(action string, row config.ManagedConnection, watcher string) api.ConnectionEdit {
				t.Helper()
				current := read()
				edit := api.ConnectionEdit{Version: current.Version, EditToken: current.EditToken, Action: action, Connection: row}
				var preview api.ConnectionPreview
				requireACL(t, json.Unmarshal(post("/preview", edit, 200), &preview))
				if preview.Watcher != watcher || preview.PreviewToken == "" {
					t.Fatalf("unexpected preview for %s", action)
				}
				edit.PreviewToken = preview.PreviewToken
				if action == "remove" {
					if !slices.Equal(preview.Shared, []string{repo}) || len(preview.Released) != 0 {
						t.Fatal("shared ownership missing")
					}
					post("/save", edit, 422)
					edit.ConfirmRemove = row.Name
				} else if !slices.Equal(preview.Discovered, []string{repo}) {
					t.Fatal("incorrect discovery preview")
				}
				var saved api.SavedConnection
				requireACL(t, json.Unmarshal(post("/save", edit, 200), &saved))
				if saved.Version != current.Version+1 || saved.DurabilityUncertain || (saved.Scheduling != "scheduled" && saved.Scheduling != "retiring") {
					t.Fatalf("unexpected save %+v", saved)
				}
				return edit
			}
			first := config.ManagedConnection{Name: "checkout", Source: "local", Watch: true}
			old := change("add", first, "start")
			post("/save", old, 409)
			srv.wait(t, browser, "/api/search?q=SharedNeedle", "ConnectionStart")
			dir := strings.TrimPrefix(origin, "file://")
			requireACL(t, os.WriteFile(filepath.Join(dir, "shared.txt"), []byte("SharedNeedle ConnectionAdvance\n"), 0600))
			requireACL(t, exec.CommandContext(t.Context(), "git", "-C", dir, "-c", "user.name=test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-am", "advance").Run())
			srv.wait(t, browser, "/api/search?q=SharedNeedle", "ConnectionAdvance")
			first.Watch = false
			change("edit", first, "stop")
			change("add", config.ManagedConnection{Name: "second", Source: "local"}, "unchanged")
			claims := func(want ...string) {
				t.Helper()
				srv.until(t, browser, "/api/repo-status", func(b []byte) bool {
					var rows []store.RepoStatus
					requireACL(t, json.Unmarshal(b, &rows))
					if len(rows) != 1 || rows[0].Name != repo {
						return false
					}
					slices.Sort(rows[0].Connections)
					return slices.Equal(rows[0].Connections, want)
				})
			}
			claims("checkout", "second")
			change("remove", first, "unchanged")
			claims("second")
			after, err := os.ReadFile(srv.configPath)
			requireACL(t, err)
			if !bytes.Equal(initial, after) {
				t.Fatal("connection edits changed operator YAML")
			}
			srv.stop(t, false)
			srv = startProfile(t, cfg)
			browser, _, csrf = loginWithKey(t, srv.base, profileEmail)
			current := read()
			if len(current.Connections) != 1 || current.Connections[0].Name != "second" || !strings.Contains(current.YAML, "second") {
				t.Fatal("binding or YAML export lost at restart")
			}
			post("/save", old, 409)
			claims("second")
			srv.wait(t, browser, "/api/search?q=SharedNeedle", "ConnectionAdvance")
			srv.stop(t, false)
		})
	}
}
