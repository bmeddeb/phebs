//go:build postgresintegration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/auth"
	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/store"
)

func TestPostgresEventHTTP(t *testing.T) {
	for _, backend := range []string{"surrealkv", "postgresql"} {
		t.Run(backend, func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			db := requestDB(t, backend, dir, "phebs_event_http")
			t.Cleanup(func() { requireACL(t, db.Close(context.Background())) })
			secure := false
			const email = "admin@example.com"
			record := auth.AuditRecorder(db)
			svc, err := auth.New(ctx, auth.Options{Store: db, Audit: record, Config: config.Auth{
				CookieSecure: &secure, BootstrapUser: config.BootstrapUser{Email: email, Password: "integration-password"},
			}})
			requireACL(t, err)
			t.Cleanup(svc.WaitCleanup)
			admin, err := db.GetUserByEmail(ctx, email)
			requireACL(t, err)
			now := time.Now().UTC()
			const memberEmail = "member@example.com"
			member, err := db.CreateUser(ctx, store.User{ID: "member", Email: memberEmail, NormalizedEmail: memberEmail,
				PasswordHash: admin.PasswordHash, CreatedAt: now, UpdatedAt: now})
			requireACL(t, err)
			requireACL(t, os.MkdirAll(filepath.Join(dir, "index"), 0700))
			engine, err := search.Open(filepath.Join(dir, "index"), db)
			requireACL(t, err)
			t.Cleanup(engine.Close)
			engine.Usage = auth.UsageRecorder(db)
			handler := api.New(api.Options{Version: "test", Store: db, DataDir: dir, Search: engine,
				ReloadStatusSource: func() api.ReloadStatus { return api.ReloadStatus{ActiveGeneration: 1} },
				AuditRecord:        record, AuditLog: db, Analytics: db, IsAdmin: func(ctx context.Context) bool {
					p, ok := auth.PrincipalFromContext(ctx)
					return ok && p.IsAdmin
				},
			})
			noRoute := http.NotFoundHandler()
			server := httptest.NewServer(newHTTPHandler(svc, handler, noRoute, noRoute, noRoute, config.Server{}))
			t.Cleanup(server.Close)
			base := server.URL
			browser, key, csrf := loginWithKey(t, base, email)
			limited, limitedKey, memberCSRF := loginWithKey(t, base, memberEmail)
			for _, path := range []string{"/api/audit", "/api/analytics", api.ReloadStatusPath} {
				for _, client := range []*http.Client{browser, key} {
					assertStatus(t, client, "GET", base+path, "", nil, http.StatusOK, "")
				}
				for _, client := range []*http.Client{limited, limitedKey} {
					assertStatus(t, client, "GET", base+path, "", nil, http.StatusForbidden, "")
				}
				assertStatus(t, server.Client(), "GET", base+path, "", nil, http.StatusUnauthorized, "")
			}
			checkUsageDashboard(t, db, browser, base)
			// Compare the same mutation through both real credential paths.
			reindex := func(client *http.Client, csrfToken string, status int) {
				h := http.Header{"Content-Type": {"application/json"}}
				if csrfToken != "" {
					h.Set("X-CSRF-Token", csrfToken)
				}
				assertStatus(t, client, "POST", base+"/api/reindex", `{"repo":"example.com/missing"}`, h, status, "")
			}
			reindex(browser, csrf, http.StatusNotFound)
			reindex(limitedKey, "", http.StatusForbidden)
			events, err := db.ListAuditEvents(ctx, 0, 100)
			requireACL(t, err)
			if len(events) != 6 {
				t.Fatalf("expected two logins, two key creations and two mutations, got %d", len(events))
			}
			keyParts := func(client *http.Client) (string, string) {
				t.Helper()
				value := client.Transport.(mcpBearerTransport).token
				id, secret, ok := strings.Cut(strings.TrimPrefix(value, "phebs_"), ".")
				if !ok || id == "" || secret == "" {
					t.Fatal("invalid key fixture")
				}
				return id, secret
			}
			adminID, adminSecret := keyParts(key)
			id, keySecret := keyParts(limitedKey)
			type outcome struct {
				actor, email, method, keyID, action, target string
				status                                      int
			}
			want := map[outcome]bool{
				{admin.ID, email, "session", "", "auth.login", "", 200}:                          true,
				{member.ID, memberEmail, "session", "", "auth.login", "", 200}:                   true,
				{admin.ID, email, "session", "", "auth.key.create", adminID, 201}:                true,
				{member.ID, memberEmail, "session", "", "auth.key.create", id, 201}:              true,
				{admin.ID, email, "session", "", "post-api-reindex", "example.com/missing", 404}: true,
				{member.ID, memberEmail, "api_key", id, "post-api-reindex", "", 403}:             true,
			}
			for _, e := range events {
				if e.ID == "" || e.CreatedAt.Before(now) || e.CreatedAt.After(time.Now()) || e.SourceIP == "" {
					t.Fatal("missing audit identity, time or source")
				}
				actual := outcome{e.ActorID, e.ActorEmail, e.AuthMethod, e.APIKeyID, e.Action, e.Target, e.Status}
				if !want[actual] {
					t.Fatal("unexpected or duplicate audit outcome")
				}
				delete(want, actual)
			}
			page := struct {
				Events []store.AuditEvent `json:"events"`
				More   bool               `json:"has_more"`
			}{}
			requireACL(t, json.Unmarshal(assertStatus(t, browser, "GET", base+"/api/audit?limit=2&offset=1", "", nil, 200, ""), &page))
			if !page.More || len(page.Events) != 2 || page.Events[0].ID != events[1].ID || page.Events[1].ID != events[2].ID {
				t.Fatal("incorrect audit page")
			}
			const query = "NeverPersistThisSearch"
			for _, client := range []*http.Client{limited, limitedKey} {
				assertStatus(t, client, "GET", base+"/api/search?q="+query, "", nil, http.StatusOK, "")
			}
			usage, err := db.ListUsageEvents(ctx, now)
			requireACL(t, err)
			if len(usage) != 2 {
				t.Fatalf("expected two live searches, got %d", len(usage))
			}
			var sessionSearch, keySearch bool
			for _, u := range usage {
				if u.ActorID != member.ID || u.Kind != "search" {
					t.Fatal("search actor mismatch")
				}
				sessionSearch = sessionSearch || u.APIKeyID == ""
				keySearch = keySearch || u.APIKeyID == id
			}
			if !sessionSearch || !keySearch {
				t.Fatal("search credentials misattributed")
			}
			raw, err := json.Marshal([]any{events, usage})
			requireACL(t, err)
			check := []string{"integration-password", csrf, memberCSRF, keySecret, adminSecret, query}
			endpoint, err := url.Parse(base + "/api/audit")
			requireACL(t, err)
			for _, client := range []*http.Client{browser, limited} {
				for _, cookie := range client.Jar.Cookies(endpoint) {
					check = append(check, cookie.Value)
				}
			}
			for _, value := range check {
				if value == "" || strings.Contains(string(raw), value) {
					t.Fatal("credential or search text in history")
				}
			}
		})
	}
}

func checkUsageDashboard(t *testing.T, db store.AnalyticsStore, client *http.Client, base string) {
	t.Helper()
	today := time.Now().UTC().Truncate(24 * time.Hour)
	start := today.Add(-24 * time.Hour)
	for _, event := range []store.UsageEvent{
		{Kind: "search", CreatedAt: start.Add(-time.Nanosecond), DurationMS: 100, Repos: []string{"expired"}},
		{Kind: "search", CreatedAt: start, DurationMS: 8, Repos: []string{"a", "a", "b"}},
		{Kind: "search", CreatedAt: today, DurationMS: 12, Repos: []string{"b"}},
		{Kind: "other", CreatedAt: today, DurationMS: 50, Repos: []string{"ignored"}},
	} {
		requireACL(t, db.RecordUsageEvent(t.Context(), event))
	}
	var summary struct {
		Total   int   `json:"total_searches"`
		Average int64 `json:"avg_duration_ms"`
		Daily   []struct {
			Date  string
			Count int
		}
		Top []struct {
			Name  string
			Count int
		} `json:"top_repos"`
	}
	raw := assertStatus(t, client, "GET", base+"/api/analytics?days=2", "", nil, http.StatusOK, "")
	requireACL(t, json.Unmarshal(raw, &summary))
	if summary.Total != 2 || summary.Average != 10 || len(summary.Daily) != 2 || summary.Daily[0].Date != start.Format(time.DateOnly) ||
		summary.Daily[0].Count != 1 || summary.Daily[1].Count != 1 || len(summary.Top) != 2 || summary.Top[0].Name != "b" ||
		summary.Top[0].Count != 2 || summary.Top[1].Name != "a" || summary.Top[1].Count != 1 {
		t.Fatalf("unexpected aggregate: %+v", summary)
	}
}
