//go:build postgresintegration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/config"
	"gopkg.in/yaml.v3"
)

// Exercise the signal loop and both authenticated transports in a real server.
func TestPostgresReloadStatus(t *testing.T) {
	for _, backend := range []string{"postgresql", "surrealdb"} {
		t.Run(backend, func(t *testing.T) {
			secure := false
			cfg := config.Config{Auth: config.Auth{CookieSecure: &secure, BootstrapUser: config.BootstrapUser{Email: profileEmail, Password: "integration-password", DisplayName: "Operator"}}}
			cfg.Server.DataDir = t.TempDir()
			if backend == "postgresql" {
				cfg.Storage = reloadPostgresStorage(t, "phebs_reload_status")
			}
			srv := startProfile(t, cfg)
			url := srv.base + api.ReloadStatusPath
			assertStatus(t, http.DefaultClient, http.MethodGet, url, "", nil, http.StatusUnauthorized, "")
			browser, key, _ := loginWithKey(t, srv.base, profileEmail)
			read := func(c *http.Client) api.ReloadStatus {
				t.Helper()
				body := assertStatus(t, c, http.MethodGet, url, "", nil, http.StatusOK, "active_generation")
				if len(body) > 1024 || bytes.Contains(body, []byte("private-example-value")) || bytes.Contains(body, []byte(cfg.Server.DataDir)) || bytes.Contains(body, []byte("integration-password")) || bytes.Contains(body, []byte("private-ref")) || bytes.Contains(body, []byte("private.example")) {
					t.Fatal("unbounded or private reload status")
				}
				var status api.ReloadStatus
				requireACL(t, json.Unmarshal(body, &status))
				if status.InProgress {
					t.Fatal("reload still in progress after outcome log")
				}
				return status
			}
			original, err := os.ReadFile(srv.configPath)
			requireACL(t, err)
			if s := read(browser); s.ActiveGeneration != 1 || s.LastAttempt != nil || s.LastRevisionChange != nil || s.Reconciliation == nil || s.Reconciliation.Generation != 1 {
				t.Fatal("unexpected startup status")
			}
			requireACL(t, yaml.Unmarshal(original, &cfg))
			cfg.Revisions = config.RevisionAllowlist{"private.example/team/api": {"stable": "refs/heads/private-ref"}, "private.example/team/other": {"next": "refs/heads/main"}}
			edit, err := yaml.Marshal(cfg)
			requireACL(t, err)
			srv.reloadConfig(t, edit, "config reload accepted gen=2")
			s := read(key)
			if rev := s.LastRevisionChange; rev == nil || rev.Generation != 2 || rev.ChangedRepositories != 2 || rev.Scheduling != "unreachable" {
				t.Fatalf("missing revision change: %+v", rev)
			}
			if a := s.LastAttempt; s.ActiveGeneration != 2 || a == nil || a.Generation != 2 || a.Outcome != "accepted" || a.Drain != "complete" || a.CompletedAt.IsZero() {
				t.Fatalf("accepted status: %+v", a)
			}
			srv.reloadConfig(t, []byte("connections: private-example-value\n"), "config reload rejected: load:")
			s = read(browser)
			if a := s.LastAttempt; s.ActiveGeneration != 2 || a == nil || a.Outcome != "rejected" || a.Reason != "invalid_config" || a.Generation != 0 || a.Drain != "" {
				t.Fatalf("invalid configuration status: %+v", a)
			}
			if rev := s.LastRevisionChange; rev == nil || rev.Generation != 2 {
				t.Fatal("rejection erased revision report")
			}
			srv.reloadConfig(t, append(edit, '#', 'x', '\n'), "config reload accepted gen=3")
			if next := read(key); next.ActiveGeneration != 3 || next.LastRevisionChange == nil || *next.LastRevisionChange != *s.LastRevisionChange {
				t.Fatal("unrelated reload lost revision report")
			}
			delete(cfg.Revisions, "private.example/team/other")
			removal, err := yaml.Marshal(cfg)
			requireACL(t, err)
			srv.reloadConfig(t, removal, "config reload accepted gen=4")
			if rev := read(browser).LastRevisionChange; rev == nil || rev.Generation != 4 || rev.ChangedRepositories != 1 {
				t.Fatal("removal did not update revision report")
			}
			cfg.Sync.PollInterval = "7s"
			changed, err := yaml.Marshal(cfg)
			requireACL(t, err)
			srv.reloadConfig(t, changed, "config reload rejected: restart-bound")
			s = read(key)
			if a := s.LastAttempt; s.ActiveGeneration != 4 || a == nil || a.Outcome != "rejected" || a.Reason != "restart_required" {
				t.Fatalf("restart status: %+v", a)
			}
			// Keep authenticated reads active until the real process stops. The
			// shutdown boundary may close the transport or refuse a new request.
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			first := make(chan struct{})
			done := make(chan struct{})
			go func() {
				defer close(done)
				started := false
				for ctx.Err() == nil {
					req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
					if err != nil {
						return
					}
					res, err := key.Do(req)
					if err != nil {
						return
					}
					var status api.ReloadStatus
					err = json.NewDecoder(res.Body).Decode(&status)
					_ = res.Body.Close()
					if res.StatusCode != http.StatusOK || err != nil {
						return
					}
					if status.ActiveGeneration != 4 || status.Reconciliation == nil || status.Reconciliation.Generation != 4 {
						t.Error("inconsistent generation during shutdown")
						return
					}
					if !started {
						close(first)
						started = true
					}
				}
			}()
			select {
			case <-first:
			case <-done:
				t.Fatal("status reader stopped before shutdown")
			}
			srv.stop(t, false)
			cancel()
			<-done
		})
	}
}
