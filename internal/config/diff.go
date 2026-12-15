package config

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// ChangeKind classifies one connection or revision-mapping difference.
type ChangeKind string

const (
	ChangeAdded    ChangeKind = "added"
	ChangeRemoved  ChangeKind = "removed"
	ChangeModified ChangeKind = "modified"
)

// ConnectionChange names one connection that differs between the active and
// the candidate configuration. For ChangeModified, Fields lists the yaml
// field paths that differ (sorted). Values — and secret values in
// particular — are never included.
type ConnectionChange struct {
	Name   string
	Kind   ChangeKind
	Fields []string
}

// RevisionChange names one repository whose revision mappings differ.
// Whole-repository additions and removals carry only Repo and Kind. For
// ChangeModified, Added/Removed/Changed list selectors (sorted); a Changed
// selector kept its name but resolves to a different ref.
type RevisionChange struct {
	Repo    string
	Kind    ChangeKind
	Added   []string
	Removed []string
	Changed []string
}

// Changes is the complete difference between the active configuration and a
// candidate loaded from the same file. Empty reports a semantic no-op: only
// comments or formatting changed, and a reload may keep the previous
// configuration — and with it the raw-byte digest online backup and restore
// bind to — untouched.
type Changes struct {
	Connections []ConnectionChange // sorted by Name
	Revisions   []RevisionChange   // sorted by Repo
	// Restart names top-level sections that changed outside the reloadable
	// connections and revisions, sorted. A candidate whose Restart is
	// non-empty must be rejected: those sections need a process restart.
	Restart []string
}

// Diff compares an active configuration with a candidate. Both must have
// passed Parse — validation, defaults and secret expansion — so the diff
// compares the values the process would actually use. It is pure: nothing is
// mutated, and no configuration value is copied into the result.
func Diff(active, candidate *Config) Changes {
	return Changes{
		Connections: diffConnections(active.Connections, candidate.Connections),
		Revisions:   diffRevisions(active.Revisions, candidate.Revisions),
		Restart:     diffRestartSections(active, candidate),
	}
}

// Empty reports whether nothing reloadable changed and nothing requires a
// restart. Only comments or whitespace differ in that case.
func (c Changes) Empty() bool {
	return len(c.Connections) == 0 && len(c.Revisions) == 0 && len(c.Restart) == 0
}

// String renders the change set for reload reporting. It contains only
// names, selectors and field paths — never secret values.
func (c Changes) String() string {
	if c.Empty() {
		return "no changes"
	}
	var sections []string
	if len(c.Connections) > 0 {
		var added, removed, modified []string
		for _, ch := range c.Connections {
			switch ch.Kind {
			case ChangeAdded:
				added = append(added, ch.Name)
			case ChangeRemoved:
				removed = append(removed, ch.Name)
			default:
				modified = append(modified, fmt.Sprintf("%s [%s]", ch.Name, strings.Join(ch.Fields, ", ")))
			}
		}
		sections = append(sections, renderChangeSection("connections", added, removed, modified))
	}
	if len(c.Revisions) > 0 {
		var added, removed, modified []string
		for _, ch := range c.Revisions {
			switch ch.Kind {
			case ChangeAdded:
				added = append(added, ch.Repo)
			case ChangeRemoved:
				removed = append(removed, ch.Repo)
			default:
				var detail []string
				for _, selector := range ch.Added {
					detail = append(detail, "added "+selector)
				}
				for _, selector := range ch.Removed {
					detail = append(detail, "removed "+selector)
				}
				for _, selector := range ch.Changed {
					detail = append(detail, "changed "+selector)
				}
				modified = append(modified, fmt.Sprintf("%s [%s]", ch.Repo, strings.Join(detail, ", ")))
			}
		}
		sections = append(sections, renderChangeSection("revisions", added, removed, modified))
	}
	if len(c.Restart) > 0 {
		sections = append(sections, fmt.Sprintf("restart: %s", strings.Join(c.Restart, ", ")))
	}
	return strings.Join(sections, "; ")
}

func renderChangeSection(name string, added, removed, modified []string) string {
	var parts []string
	if len(added) > 0 {
		parts = append(parts, "added "+strings.Join(added, ", "))
	}
	if len(removed) > 0 {
		parts = append(parts, "removed "+strings.Join(removed, ", "))
	}
	if len(modified) > 0 {
		parts = append(parts, "modified "+strings.Join(modified, ", "))
	}
	return fmt.Sprintf("%s: %s", name, strings.Join(parts, ", "))
}

// diffConnections joins both sides on Name, which validation guarantees is
// present and unique.
func diffConnections(active, candidate []Connection) []ConnectionChange {
	activeByName := make(map[string]Connection, len(active))
	for _, conn := range active {
		activeByName[conn.Name] = conn
	}
	candidateByName := make(map[string]Connection, len(candidate))
	for _, conn := range candidate {
		candidateByName[conn.Name] = conn
	}
	names := make([]string, 0, len(activeByName)+len(candidateByName))
	for name := range activeByName {
		names = append(names, name)
	}
	for name := range candidateByName {
		if _, seen := activeByName[name]; !seen {
			names = append(names, name)
		}
	}
	sort.Strings(names)

	var changes []ConnectionChange
	for _, name := range names {
		_, inActive := activeByName[name]
		cand, inCandidate := candidateByName[name]
		switch {
		case !inActive:
			changes = append(changes, ConnectionChange{Name: name, Kind: ChangeAdded})
		case !inCandidate:
			changes = append(changes, ConnectionChange{Name: name, Kind: ChangeRemoved})
		default:
			if fields := changedConnectionFields(activeByName[name], cand); len(fields) > 0 {
				changes = append(changes, ConnectionChange{Name: name, Kind: ChangeModified, Fields: fields})
			}
		}
	}
	return changes
}

// changedConnectionFields compares canonical copies of both sides and
// returns the yaml field paths that differ, sorted. Nested blocks
// (app, http_auth, exclude) are reported as their whole path.
func changedConnectionFields(active, candidate Connection) []string {
	a := canonicalConnection(active)
	c := canonicalConnection(candidate)
	va, vc := reflect.ValueOf(a), reflect.ValueOf(c)
	t := va.Type()
	var fields []string
	for i := 0; i < t.NumField(); i++ {
		tag := t.Field(i).Tag.Get("yaml")
		if tag == "" {
			continue
		}
		if !reflect.DeepEqual(va.Field(i).Interface(), vc.Field(i).Interface()) {
			fields = append(fields, tag)
		}
	}
	return fields
}

// canonicalConnection returns a copy of c whose membership lists are sorted:
// orgs, groups, users, repos and exclude.repos are set-like filters whose
// element order carries no meaning.
func canonicalConnection(c Connection) Connection {
	out := c
	out.Orgs = sortedCopy(c.Orgs)
	out.Groups = sortedCopy(c.Groups)
	out.Users = sortedCopy(c.Users)
	out.Repos = sortedCopy(c.Repos)
	out.Exclude.Repos = sortedCopy(c.Exclude.Repos)
	return out
}

func sortedCopy(values []string) []string {
	if values == nil {
		return nil
	}
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

// diffRevisions compares the per-repository allowlists by repo name and then
// by selector.
func diffRevisions(active, candidate RevisionAllowlist) []RevisionChange {
	repos := make([]string, 0, len(active)+len(candidate))
	for repo := range active {
		repos = append(repos, repo)
	}
	for repo := range candidate {
		if _, seen := active[repo]; !seen {
			repos = append(repos, repo)
		}
	}
	sort.Strings(repos)

	var changes []RevisionChange
	for _, repo := range repos {
		inActive := active[repo] != nil
		inCandidate := candidate[repo] != nil
		switch {
		case !inActive:
			changes = append(changes, RevisionChange{Repo: repo, Kind: ChangeAdded})
		case !inCandidate:
			changes = append(changes, RevisionChange{Repo: repo, Kind: ChangeRemoved})
		default:
			change := RevisionChange{Repo: repo, Kind: ChangeModified}
			for _, selector := range sortedMapKeys(candidate[repo]) {
				if _, seen := active[repo][selector]; !seen {
					change.Added = append(change.Added, selector)
				}
			}
			for _, selector := range sortedMapKeys(active[repo]) {
				if _, seen := candidate[repo][selector]; !seen {
					change.Removed = append(change.Removed, selector)
				}
			}
			for _, selector := range sortedMapKeys(candidate[repo]) {
				if ref, seen := active[repo][selector]; seen && ref != candidate[repo][selector] {
					change.Changed = append(change.Changed, selector)
				}
			}
			if len(change.Added)+len(change.Removed)+len(change.Changed) > 0 {
				changes = append(changes, change)
			}
		}
	}
	return changes
}

func sortedMapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// restartSections covers every top-level configuration section outside the
// reloadable connections and revisions. Comparison is syntactic: a section
// whose operator explicitly writes a default value counts as changed, and
// conservatively requires a restart. TestDiffCoversEveryConfigSection keeps
// the list complete when Config grows a section.
var restartSections = []struct {
	name string
	pick func(*Config) any
}{
	{"analysis_units", func(c *Config) any { return c.AnalysisUnits }},
	{"analytics", func(c *Config) any { return c.Analytics }},
	{"audit", func(c *Config) any { return c.Audit }},
	{"auth", func(c *Config) any { return c.Auth }},
	{"contexts", func(c *Config) any { return c.Contexts }},
	{"diagnostics", func(c *Config) any { return c.Diagnostics }},
	{"experimental", func(c *Config) any { return c.Experimental }},
	{"indexing", func(c *Config) any { return c.Indexing }},
	{"lifecycle", func(c *Config) any { return c.Lifecycle }},
	{"managed_scip", func(c *Config) any { return c.ManagedSCIP }},
	{"permissions", func(c *Config) any { return c.Permissions }},
	{"proof_bundles", func(c *Config) any { return c.ProofBundles }},
	{"release_selection", func(c *Config) any { return c.ReleaseSelection }},
	{"server", func(c *Config) any { return c.Server }},
	{"service_catalogs", func(c *Config) any { return c.ServiceCatalogs }},
	{"sync", func(c *Config) any { return c.Sync }},
	{"webhook", func(c *Config) any { return c.Webhook }},
}

// diffRestartSections returns the changed section names in the table's
// sorted order.
func diffRestartSections(active, candidate *Config) []string {
	var changed []string
	for _, section := range restartSections {
		if !reflect.DeepEqual(section.pick(active), section.pick(candidate)) {
			changed = append(changed, section.name)
		}
	}
	return changed
}
