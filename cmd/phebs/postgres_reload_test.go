//go:build postgresintegration

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store/postgres"
	"gopkg.in/yaml.v3"
)

// Exercise the real signal handler and the independent backup client. A successful
// backup with the new bytes must not be possible just because the file changed.
func TestPostgresReloadBackup(t *testing.T) {
	port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
	requireACL(t, err)
	cfg := config.Config{Auth: config.Auth{BootstrapUser: config.BootstrapUser{Email: profileEmail, Password: "integration-password", DisplayName: "Operator"}}}
	cfg.Server.DataDir = t.TempDir()
	cfg.Storage = config.Storage{Backend: "postgresql", Postgres: &config.Postgres{Host: os.Getenv("PHEBS_TEST_SOCKET"), Database: "phebs_reload", Port: uint16(port), MaxConns: 6}}
	requireACL(t, postgres.Migrate(t.Context(), cfg.Storage))
	srv := startProfile(t, cfg)
	original, err := os.ReadFile(srv.configPath)
	requireACL(t, err)
	requireACL(t, yaml.Unmarshal(original, &cfg))
	save := func(raw []byte) error {
		t.Helper()
		path := filepath.Join(t.TempDir(), "backup.yaml")
		requireACL(t, os.WriteFile(path, raw, 0600))
		return backup(t.Context(), []string{"-config", path, "-output", filepath.Join(t.TempDir(), "archive")})
	}
	reload := func(raw []byte, want string) {
		t.Helper()
		requireACL(t, os.WriteFile(srv.configPath+".new", raw, 0600))
		requireACL(t, os.Rename(srv.configPath+".new", srv.configPath))
		prior, err := os.Stat(srv.logPath)
		requireACL(t, err)
		requireACL(t, srv.cmd.Process.Signal(syscall.SIGHUP))
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); {
			log, err := os.ReadFile(srv.logPath)
			requireACL(t, err)
			got := string(log[prior.Size():])
			if strings.Contains(got, want) {
				return
			}
			if strings.Contains(got, "config reload rejected:") || strings.Contains(got, "config reload accepted gen=") {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("expected %q after SIGHUP", want)
	}

	cfg.Connections = []config.Connection{{Name: "extra", Type: "git", URL: permissionOrigin(t, "ReloadMarker")}}
	cfg.Revisions = config.RevisionAllowlist{"git.example.com/team/api": {"release-1": "refs/heads/release/1"}}
	candidate, err := yaml.Marshal(cfg)
	requireACL(t, err)
	requireACL(t, save(original))
	if err := save(candidate); !errors.Is(err, postgres.ErrIdentity) {
		t.Fatalf("backup with candidate file: want identity mismatch, got %v", err)
	}
	reload(candidate, "connections: added extra")
	if !strings.Contains(srv.logs(), "revisions: added git.example.com/team/api") {
		t.Fatal("missing revision change")
	}
	if err := save(original); !errors.Is(err, postgres.ErrIdentity) {
		t.Fatalf("backup with original file: want identity mismatch, got %v", err)
	}
	requireACL(t, save(candidate))

	cfg.Storage.Postgres.MaxConns++
	rejected, err := yaml.Marshal(cfg)
	requireACL(t, err)
	reload(rejected, "config reload rejected: restart-bound sections changed: storage")
	if err := save(rejected); !errors.Is(err, postgres.ErrIdentity) {
		t.Fatalf("backup with rejected file: want identity mismatch, got %v", err)
	}
	requireACL(t, save(candidate))
	srv.stop(t, false)
}
