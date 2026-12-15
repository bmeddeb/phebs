package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/bmeddeb/phebs/internal/config"
)

func TestServeConfigSourceLoadsFileLikeStartup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "phebs.yaml")
	contents := "server:\n  addr: 127.0.0.1:3071\n"
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, raw, err := (serveConfigSource{path: path}).load()
	if err != nil {
		t.Fatalf("load() error = %v", err)
	}
	if string(raw) != contents {
		t.Errorf("load() raw = %q, want the file bytes", raw)
	}
	want, err := config.Parse([]byte(contents))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("load() config differs from a direct Parse of the same bytes")
	}
}

func TestServeConfigSourceWithoutConfigUsesDefaults(t *testing.T) {
	cfg, raw, err := (serveConfigSource{}).load()
	if err != nil {
		t.Fatalf("load() error = %v", err)
	}
	if string(raw) != "{}" {
		t.Errorf("load() raw = %q, want the empty-config bytes", raw)
	}
	want, err := config.Parse([]byte("{}"))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("load() config differs from the defaults")
	}
}

func TestServeConfigSourceRefusesInsecurePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "phebs.yaml")
	if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := (serveConfigSource{path: path}).load(); err == nil {
		t.Fatal("load() = nil error, want a permission refusal")
	}
	if _, _, err := (serveConfigSource{path: path, allowInsecurePerms: true}).load(); err != nil {
		t.Fatalf("load() with allowInsecurePerms error = %v", err)
	}
}

func TestServeConfigSourceAppliesAddrOverride(t *testing.T) {
	cfg, _, err := (serveConfigSource{addr: "127.0.0.1:9999"}).load()
	if err != nil {
		t.Fatalf("load() error = %v", err)
	}
	if cfg.Server.Addr != "127.0.0.1:9999" {
		t.Errorf("Server.Addr = %q, want the -addr override", cfg.Server.Addr)
	}
}

func TestServeConfigSourceRejectsBadCohort(t *testing.T) {
	t.Setenv("PHEBS_DEV_COHORT", "bogus")
	if _, _, err := (serveConfigSource{}).load(); err == nil {
		t.Fatal("load() = nil error, want a cohort refusal")
	}
}

func TestServeConfigSourcePrefixesPathInParseErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "phebs.yaml")
	if err := os.WriteFile(path, []byte("nope: {"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := (serveConfigSource{path: path}).load()
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("load() error = %v, want it to name %s", err, path)
	}
}
