package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	ManagedConnectionsFile     = "managed-connections.json"
	MaxManagedConnectionsBytes = 4 << 20
	MaxManagedConnections      = 256
)

// Each source is one operator-owned capability. The host, discovery scope,
// local path and credentials travel together. A binding can only narrow it.
type ManagedConnectionPolicy struct {
	Enabled  bool                `yaml:"enabled"`
	Sources  []Connection        `yaml:"sources"`
	Bindings []ManagedConnection `yaml:"bindings,omitempty"`
	// Browser-owned entries form the final suffix of Config.Connections.
	entries []ManagedConnection
}

// ManagedConnection is also the entire on-disk and browser input vocabulary.
// Raw connection structs (which may carry secrets) never cross this boundary.
type ManagedConnection struct {
	Name            string   `json:"name" yaml:"name"`
	Source          string   `json:"source" yaml:"source"`
	Watch           bool     `json:"watch,omitempty" yaml:"watch,omitempty"`
	ExcludeArchived bool     `json:"exclude_archived,omitempty" yaml:"exclude_archived,omitempty"`
	ExcludeForks    bool     `json:"exclude_forks,omitempty" yaml:"exclude_forks,omitempty"`
	ExcludeRepos    []string `json:"exclude_repos,omitempty" yaml:"exclude_repos,omitempty"`
}

func (p *ManagedConnectionPolicy) operatorPolicy() *ManagedConnectionPolicy {
	if p == nil {
		return nil
	}
	policy := *p
	policy.entries = nil
	return &policy
}

func (p *ManagedConnectionPolicy) Entries() []ManagedConnection {
	if p == nil {
		return nil
	}
	return p.entries
}

func (c *Config) ManagesConnections() bool {
	return c.ManagedConnections != nil && c.ManagedConnections.Enabled
}

func (c *Config) prepareConnectionPolicy(expand bool) error {
	p := c.ManagedConnections
	if p == nil {
		return nil
	}
	if len(p.Sources) > MaxManagedConnections || (p.Enabled && len(p.Sources) == 0) {
		return errors.New("managed_connections requires 1 to 256 approved sources when enabled")
	}
	var invalid error
	validateConnections(p.Sources, func(i int, _ string, _ ...any) {
		invalid = fmt.Errorf("managed_connections.sources[%d] is invalid", i)
	})
	if invalid != nil {
		return invalid
	}
	for i, source := range p.Sources {
		if !approvedSource(source) {
			return fmt.Errorf("managed_connections.sources[%d] requires an exact local repository or HTTPS origin and a fixed discovery scope", i)
		}
	}
	if expand {
		if err := expandConnectionSecrets("managed_connections.sources", p.Sources); err != nil {
			return err
		}
	}
	// Bindings in the operator file stay YAML-owned even with editing enabled.
	combined, err := p.resolve(c.Connections, p.Bindings)
	if err != nil {
		return err
	}
	c.Connections = combined
	return nil
}

func approvedSource(c Connection) bool {
	if len(c.Name) > 64 || c.Watch || !safeConnectionText(c.URL) {
		return false
	}
	if c.Type == "git" && IsLocalURL(c.URL) {
		local := strings.TrimPrefix(c.URL, "file://")
		return filepath.IsAbs(local) && local != "/" && filepath.Clean(local) == local && !strings.ContainsAny(local, "*?[\\#%")
	}
	if c.URL != "" {
		u, err := url.Parse(c.URL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(c.URL, "?#%\\") ||
			(c.Type == "git" && strings.Trim(u.Path, "/") == "") || (u.Path != "" && path.Clean(u.Path) != u.Path && path.Clean(u.Path)+"/" != u.Path) {
			return false
		}
	}
	for _, values := range [][]string{c.Orgs, c.Groups, c.Users, c.Repos, c.Exclude.Repos} {
		for _, s := range values {
			if !safeSelectorText(s) {
				return false
			}
		}
	}
	return true
}

func safeSelectorText(s string) bool {
	return safeConnectionText(s) && strings.TrimSpace(s) != "" && !strings.Contains(s, "://") && !strings.Contains(s, "@")
}
func safeConnectionText(s string) bool {
	return utf8.ValidString(s) && !strings.Contains(s, "$") && strings.IndexFunc(s, unicode.IsControl) < 0
}

func validateBindings(rows []ManagedConnection) error {
	if len(rows) > MaxManagedConnections {
		return errors.New("too many connection bindings")
	}
	names := make(map[string]bool, len(rows))
	for _, row := range rows {
		if len(row.Name) > 64 || !nameRE.MatchString(row.Name) || names[row.Name] || len(row.Source) > 64 || !nameRE.MatchString(row.Source) {
			return errors.New("invalid or duplicate connection name or source alias")
		}
		names[row.Name] = true
		if len(row.ExcludeRepos) > 32 {
			return errors.New("too many repository exclusions")
		}
		for _, pat := range row.ExcludeRepos {
			if _, err := path.Match(pat, "org/repo"); err != nil || len(pat) > 256 || !safeSelectorText(pat) {
				return errors.New("invalid repository exclusion")
			}
		}
	}
	return nil
}

func (p *ManagedConnectionPolicy) resolve(base []Connection, entries []ManagedConnection) ([]Connection, error) {
	if len(entries) == 0 {
		return base, nil
	}
	if err := validateBindings(entries); err != nil {
		return nil, err
	}
	sources := make(map[string]Connection, len(p.Sources))
	for _, source := range p.Sources {
		sources[source.Name] = source
	}
	owned := make(map[string]bool, len(base))
	for _, c := range base {
		owned[c.Name] = true
	}
	out := slices.Clip(base)
	for _, row := range entries {
		conn, ok := sources[row.Source]
		if !ok || owned[row.Name] {
			return nil, errors.New("unknown source or conflicting connection ownership")
		}
		if row.Watch && (conn.Type != "git" || !IsLocalURL(conn.URL)) {
			return nil, errors.New("watch requires local Git")
		}
		if conn.Type == "git" && (row.ExcludeArchived || row.ExcludeForks || len(row.ExcludeRepos) > 0) {
			return nil, errors.New("exclusions require a code host")
		}
		conn.Name, conn.Watch = row.Name, row.Watch
		conn.Exclude.Archived = conn.Exclude.Archived || row.ExcludeArchived
		conn.Exclude.Forks = conn.Exclude.Forks || row.ExcludeForks
		conn.Exclude.Repos = append(slices.Clip(conn.Exclude.Repos), row.ExcludeRepos...)
		out = append(out, conn)
	}
	return out, nil
}

// WithManagedConnections builds an immutable replacement for the delegated
// suffix. Signal reloads call it on a fresh configuration with no suffix.
func (c *Config) WithManagedConnections(entries []ManagedConnection) (*Config, error) {
	if !c.ManagesConnections() {
		return nil, errors.New("managed connections disabled")
	}
	p := c.ManagedConnections
	base := c.Connections[:len(c.Connections)-len(p.entries)]
	combined, err := p.resolve(base, entries)
	if err != nil {
		return nil, err
	}
	candidate := *c
	candidate.ManagedConnections = p.operatorPolicy()
	candidate.ManagedConnections.entries = entries
	candidate.Connections = combined
	return &candidate, nil
}

type connectionDocument struct {
	Version     int                 `json:"version"`
	Connections []ManagedConnection `json:"connections"`
}

func EncodeManagedConnections(entries []ManagedConnection) ([]byte, error) {
	if err := validateBindings(entries); err != nil {
		return nil, err
	}
	if entries == nil {
		entries = []ManagedConnection{}
	}
	raw, err := json.Marshal(connectionDocument{Version: 1, Connections: entries})
	if err != nil || len(raw) > MaxManagedConnectionsBytes {
		return nil, errors.New("managed connections exceed the installation limit")
	}
	return raw, nil
}

func ReadManagedConnectionBytes(dir string) ([]byte, error) {
	raw, _, err := ReadManagedConnections(dir)
	return raw, err
}

func ReadManagedConnections(dir string) ([]byte, []ManagedConnection, error) {
	raw, err := readManagedFile(dir, ManagedConnectionsFile, MaxManagedConnectionsBytes)
	if err != nil || raw == nil {
		return nil, nil, err
	}
	var doc connectionDocument
	if json.Unmarshal(raw, &doc) != nil || doc.Version != 1 || doc.Connections == nil {
		return nil, nil, errors.New("invalid managed connection document")
	}
	want, err := EncodeManagedConnections(doc.Connections)
	if err != nil || !bytes.Equal(raw, want) {
		return nil, nil, errors.New("invalid managed connection bindings")
	}
	return raw, doc.Connections, nil
}
