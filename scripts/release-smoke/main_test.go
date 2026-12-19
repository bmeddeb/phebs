package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLocalRepoNameMatchesGenericGitShape(t *testing.T) {
	root := t.TempDir()
	name, err := localRepoName(filepath.Join(root, "fixture.git"))
	if err != nil {
		t.Fatal(err)
	}
	absolute, err := filepath.Abs(filepath.Join(root, "fixture"))
	if err != nil {
		t.Fatal(err)
	}
	want := "local/" + strings.Trim(filepath.ToSlash(absolute), "/")
	if name != want {
		t.Fatalf("localRepoName() = %q, want %q", name, want)
	}
}

func TestExactServerEnvRemovesFixtureAndChildOverrides(t *testing.T) {
	environ := []string{
		"PATH=/usr/bin",
		"PHEBS_ZOEKT_GIT_INDEX=/workspace/indexer",
		"PHEBS_FOCUSED_INDEX=/workspace/focused",
		"PHEBS_BUF=/workspace/buf",
		"PHEBS_SURREAL=/workspace/surreal",
		"PHEBS_INVESTIGATION_FIXTURES=/workspace/investigations",
		"PHEBS_CONTRACT_ATLAS_FIXTURE=/workspace/contracts.json",
		"SAFE=value",
	}
	got := exactServerEnv(environ, "/bundle", "/prereq/surreal")
	want := []string{
		"PATH=/usr/bin",
		"SAFE=value",
		"PHEBS_ZOEKT_GIT_INDEX=/bundle/bin/zoekt-git-index",
		"PHEBS_FOCUSED_INDEX=/bundle/bin/phebs-focused-index",
		"PHEBS_BUF=/bundle/bin/buf",
		"PHEBS_SURREAL=/prereq/surreal",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("exactServerEnv() = %#v, want %#v", got, want)
	}
}

func TestWriteConfigHasDarkExperimentalPosture(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := writeConfig(path, "/data", "127.0.0.1:1234", "/fixture", nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		`"data_dir": "/data"`,
		`"cookie_secure": false`,
		`"url": "/fixture"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("config missing %s:\n%s", want, text)
		}
	}
	for _, forbidden := range []string{"experimental", "contract_atlas", "storage"} {
		if strings.Contains(text, forbidden) {
			t.Errorf("config contains dark-only key %q:\n%s", forbidden, text)
		}
	}
}

func TestPostgresFixtureIsolation(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PATH", root)
	t.Setenv("PHEBS_TEST_SOCKET", root)
	t.Setenv("PHEBS_TEST_PORT", "5432")
	if _, err := postgresFixture(); err == nil {
		t.Fatal("accepted a socket without a disposable cluster marker")
	}
	if err := os.Mkdir(filepath.Join(root, "db"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "db", "phebs-test-only"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	storage, err := postgresFixture()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "server.yaml")
	if err := writeConfig(path, "/data", "127.0.0.1:1234", "/fixture", storage); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config struct{ Storage smokeStorage }
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	pg := config.Storage.Postgres
	if config.Storage.Backend != "postgresql" || pg.Host != root || pg.Database != "phebs_smoke" || pg.Port != 5432 || pg.MaxConns != 6 {
		t.Fatal("incorrect private PostgreSQL configuration")
	}
	for _, value := range exactServerEnv([]string{"PHEBS_SURREAL=/outside/surreal"}, "/bundle", "") {
		if strings.HasPrefix(value, "PHEBS_SURREAL=") {
			t.Fatal("inherited SurrealDB override")
		}
	}
	if err := os.WriteFile(filepath.Join(root, "surreal"), nil, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := postgresFixture(); err == nil {
		t.Fatal("accepted SurrealDB on PATH")
	}
}

func TestSearchFixtureRetry(t *testing.T) {
	const generation = `{"detail":"search generation is warming; retry"}`
	for _, tc := range []struct {
		status int
		body   string
		retry  bool
	}{
		{http.StatusConflict, generation, true},
		{http.StatusConflict, `{"detail":"search scope unavailable"}`, false},
		{http.StatusConflict, "invalid", false},
		{http.StatusInternalServerError, generation, false},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		found, err := searchFixture(t.Context(), server.Client(), server.URL, "repo", "commit")
		server.Close()
		if found || (err == nil) != tc.retry {
			t.Fatalf("status %d body %s: found=%v err=%v", tc.status, tc.body, found, err)
		}
	}
}
