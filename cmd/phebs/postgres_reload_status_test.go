//go:build postgresintegration

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"testing"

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
				if len(body) > 1024 || bytes.Contains(body, []byte("private-example-value")) || bytes.Contains(body, []byte(cfg.Server.DataDir)) || bytes.Contains(body, []byte("integration-password")) {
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
			if s := read(browser); s.ActiveGeneration != 1 || s.LastAttempt != nil {
				t.Fatal("unexpected startup status")
			}
			srv.reloadConfig(t, append(original, '#', 'x', '\n'), "config reload accepted gen=2")
			s := read(key)
			if a := s.LastAttempt; s.ActiveGeneration != 2 || a == nil || a.Generation != 2 || a.Outcome != "accepted" || a.Drain != "complete" || a.CompletedAt.IsZero() {
				t.Fatalf("accepted status: %+v", a)
			}
			srv.reloadConfig(t, []byte("connections: private-example-value\n"), "config reload rejected: load:")
			s = read(browser)
			if a := s.LastAttempt; s.ActiveGeneration != 2 || a == nil || a.Outcome != "rejected" || a.Reason != "invalid_config" || a.Generation != 0 || a.Drain != "" {
				t.Fatalf("invalid configuration status: %+v", a)
			}
			requireACL(t, yaml.Unmarshal(original, &cfg))
			cfg.Sync.PollInterval = "7s"
			changed, err := yaml.Marshal(cfg)
			requireACL(t, err)
			srv.reloadConfig(t, changed, "config reload rejected: restart-bound")
			s = read(key)
			if a := s.LastAttempt; s.ActiveGeneration != 2 || a == nil || a.Outcome != "rejected" || a.Reason != "restart_required" {
				t.Fatalf("restart status: %+v", a)
			}
			srv.stop(t, false)
		})
	}
}
