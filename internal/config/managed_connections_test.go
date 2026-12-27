package config

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestManagedConnectionAuthority(t *testing.T) {
	t.Setenv("WORK_TOKEN", "test-pat")
	const raw = `
managed_connections:
  enabled: true
  sources:
    - {name: local, type: git, url: /srv/projects/tool}
    - name: work
      type: github
      token: "$WORK_TOKEN"
      orgs: [team]
      exclude: {forks: true, repos: ["team/private-*"]}
  bindings:
    - {name: pinned, source: local, watch: true}
connections:
  - {name: manual, type: git, url: /data/manual}
`
	cfg := mustParse(t, raw)
	if !cfg.ManagesConnections() || len(cfg.Connections) != 2 || !cfg.Connections[1].Watch {
		t.Fatal("operator bindings missing")
	}
	entries := []ManagedConnection{{Name: "narrow", Source: "work", ExcludeArchived: true, ExcludeRepos: []string{"team/old"}}}
	next, err := cfg.WithManagedConnections(entries)
	if err != nil {
		t.Fatal(err)
	}
	c := next.Connections[2]
	if c.Name != "narrow" || c.Token != "test-pat" || !c.Exclude.Archived || !c.Exclude.Forks || !slices.Equal(c.Exclude.Repos, []string{"team/private-*", "team/old"}) {
		t.Fatal("source authority was lost")
	}
	if len(cfg.Connections) != 2 || len(cfg.ManagedConnections.Entries()) != 0 || len(cfg.ManagedConnections.Sources[1].Exclude.Repos) != 1 {
		t.Fatal("snapshot mutated")
	}
	if changes := Diff(cfg, next); len(changes.Restart) != 0 || len(changes.Connections) != 1 || changes.Connections[0].Kind != ChangeAdded {
		t.Fatal(changes)
	}
	disabled := mustParse(t, strings.Replace(raw, "enabled: true", "enabled: false", 1))
	if changes := Diff(cfg, disabled); !slices.Equal(changes.Restart, []string{"managed_connections"}) {
		t.Fatal(changes)
	}
	if _, err := disabled.WithManagedConnections(entries); err == nil {
		t.Fatal("disabled policy accepted browser state")
	}
	if len(disabled.Connections) != 2 {
		t.Fatal("disabled policy dropped YAML bindings")
	}
	for _, row := range []ManagedConnection{
		{Name: "manual", Source: "work"}, {Name: "pinned", Source: "work"}, {Name: "narrow", Source: "missing"},
		{Name: "a", Source: "work", Watch: true}, {Name: "a", Source: "local", ExcludeForks: true},
		{Name: "a", Source: "$OTHER"}, {Name: "a", Source: "/srv/unapproved"},
		{Name: "a", Source: "work", ExcludeRepos: []string{"["}},
		{Name: "a", Source: "work", ExcludeRepos: []string{"$ENV"}},
		{Name: "a", Source: "work", ExcludeRepos: []string{"team/https://user:password@host"}},
		{Name: "a", Source: "work", ExcludeRepos: []string{"team/https://host"}},
		{Name: "a", Source: "work", ExcludeRepos: []string{"user@host"}},
		{Name: "a", Source: "work", ExcludeRepos: []string{"  "}},
		{Name: "a", Source: "work", ExcludeRepos: []string{strings.Repeat("x", 257)}},
		{Name: strings.Repeat("n", 65), Source: "work"},
	} {
		if _, err := cfg.WithManagedConnections([]ManagedConnection{row}); err == nil {
			t.Errorf("allowed %+v", row)
		}
	}
}

func TestManagedConnectionSources(t *testing.T) {
	for _, source := range []string{
		"", "{name: x, type: git, url: /repo, watch: true}", "{name: x, type: git, url: ../repo}",
		"{name: x, type: git, url: /repo/../other}", "{name: x, type: git, url: '/repo/$PATH'}",
		"{name: x, type: git, url: 'file://somehost/root'}", "{name: x, type: git, url: 'https://user:pass@example.com/public'}",
		"{name: x, type: gitea, url: 'http://example.com', orgs: [work]}",
		"{name: x, type: github, token: '$NOT_PRESENT_120', orgs: [work]}",
		"{name: x, type: gitlab, groups: ['$ORG']}",
		"{name: x, type: gitlab, groups: ['https://user:password@example.com/team']}",
		"{name: x, type: gitlab, groups: [team], exclude: {repos: ['   ']}}",
		"{name: x, type: git, url: 'https://example.com/repo?token=x'}",
		"{name: x, type: git, url: /repo}, {name: x, type: git, url: /second}",
	} {
		if _, err := Parse([]byte("managed_connections: {enabled: true, sources: [" + source + "]}")); err == nil {
			t.Errorf("accepted %s", source)
		}
	}
}

func TestManagedConnectionDocument(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, ManagedConnectionsFile)
	if raw, err := ReadManagedConnectionBytes(dir); err != nil || raw != nil {
		t.Fatal("missing file", err)
	}
	row := ManagedConnection{Name: "project", Source: "local", Watch: true}
	good, err := EncodeManagedConnections([]ManagedConnection{row})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EncodeManagedConnections([]ManagedConnection{row, row}); err == nil {
		t.Fatal("duplicate names accepted")
	}
	for _, bad := range []string{"", string(good) + " ", `{"version":1,"connections":null}`, `{"version":1,"connections":[],"connections":[]}`,
		`{"version":1,"connections":[{"name":"x","source":"local","url":"/user/path"}]}`,
		`{"version":1,"connections":[{"name":"x","source":"local","token":"secret"}]}`,
	} {
		if err := os.WriteFile(p, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadManagedConnectionBytes(dir); err == nil {
			t.Fatalf("accepted invalid file %s", bad)
		}
	}
	if err := os.WriteFile(p, good, 0600); err != nil {
		t.Fatal(err)
	}
	if raw, err := ReadManagedConnectionBytes(dir); err != nil || !bytes.Equal(good, raw) {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0640); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadManagedConnectionBytes(dir); err == nil {
		t.Fatal("group permissions accepted")
	}
}
