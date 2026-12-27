//go:build postgresintegration

package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/search"
)

type continuityHit struct {
	repo, path, ref, needle string
}

// Issue the unfiltered search with access to both repositories first. In
// particular, no readiness poll should warm the reader for the idle probe.
func probeContinuity(t *testing.T, phase string, both, onlyB permissionClient, b continuityHit, forbidden ...string) {
	t.Helper()
	for _, user := range []struct {
		name   string
		client permissionClient
	}{{"both", both}, {"onlyB", onlyB}} {
		t.Run(phase+"/"+user.name+"/unfiltered", func(t *testing.T) {
			probeSearch(t, user.client, b.needle, b)
		})
		t.Run(phase+"/"+user.name+"/filtered", func(t *testing.T) {
			probeSearch(t, user.client, b.needle+" repo:^"+regexp.QuoteMeta(b.repo)+"$", b)
		})
	}
	for _, needle := range forbidden {
		t.Run(phase+"/hidden", func(t *testing.T) { probeSearch(t, onlyB, needle) })
	}
}

// Each transport gets one attempt. A warm-up retry here would hide the
// outage. The fixtures have a single match per expected repository.
func probeSearch(t *testing.T, c permissionClient, query string, want ...continuityHit) {
	t.Helper()
	for _, transport := range []string{"HTTP", "MCP"} {
		t.Run(transport, func(t *testing.T) {
			start := time.Now()
			defer func() { t.Logf("query=%q elapsed=%s", query, time.Since(start)) }()
			var raw []byte
			if transport == "HTTP" {
				raw = assertStatus(t, c.browser, http.MethodGet, c.base+"/api/search?q="+url.QueryEscape(query), "", nil, http.StatusOK, "")
			} else {
				raw = c.tool(t, "search_code", map[string]any{"query": query}, true)
			}
			var got search.Result
			requireACL(t, json.Unmarshal(raw, &got))
			n := len(want)
			if len(got.Files) != n || got.Stats.FileCount != n || got.Stats.MatchCount != n ||
				got.Scope == nil || got.Scope.Kind != search.ScopeAllCode || len(got.Scope.Revisions) != n {
				t.Fatalf("expected %d matches and revisions, got %s", n, raw)
			}
			for _, hit := range want {
				rev := search.ScopeRevision{Repository: hit.repo, Commit: hit.ref}
				if !slices.Contains(got.Scope.Revisions, rev) || !slices.ContainsFunc(got.Files, func(f search.FileResult) bool {
					return f.Repo == hit.repo && f.Path == hit.path && f.Ref == hit.ref &&
						len(f.Chunks) == 1 && strings.Contains(f.Chunks[0].Content, hit.needle)
				}) {
					t.Fatalf("expected %+v, got %s", hit, raw)
				}
			}
		})
	}
}
