//go:build postgresintegration

package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
)

// Exercise both recorders behind the real MCP credential boundary. The
// fixture emits an audit action explicitly. Read-only MCP calls in production
// still do not create per-request audit rows.
func TestPostgresEventBearer(t *testing.T) {
	for _, backend := range []string{"surrealkv", "postgresql"} {
		t.Run(backend, func(t *testing.T) {
			ctx := t.Context()
			st := authFixture(t, backend, "phebs_event_bearer")().(interface {
				store.AuthStore
				store.AuditStore
				store.AnalyticsStore
			})
			issuer, _, sign := newBearerIDP(t)
			const email = "bearer@example.invalid"
			user, err := st.UpsertOIDCUser(ctx, issuer, "42", email, email, "agent", true)
			if err != nil {
				t.Fatal(err)
			}
			cfg := config.Auth{OIDC: config.OIDC{
				IssuerURL: issuer, ClientID: "bbc-test", ClientSecret: "client-secret",
				RedirectURL: "http://127.0.0.1/callback", AcceptBearerTokens: true, BearerAudiences: []string{"bbc-test"},
			}}
			svc, err := New(ctx, Options{Store: st, Config: cfg})
			if err != nil {
				t.Fatal(err)
			}
			token := sign("42", []string{"bbc-test"}, time.Now().Add(time.Hour))
			record, usage := AuditRecorder(st), UsageRecorder(st)
			handler := svc.RequireMCP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				record(r.Context(), store.AuditEvent{Action: "fixture.mcp", Status: http.StatusOK})
				usage(r.Context(), store.UsageEvent{Kind: "search", FileCount: 1, MatchCount: 2})
				w.WriteHeader(http.StatusOK)
			}))
			before := time.Now().UTC()
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, bearerRequest("Bearer "+token))
			if w.Code != http.StatusOK {
				t.Fatalf("verified bearer: HTTP %d", w.Code)
			}
			w = httptest.NewRecorder()
			handler.ServeHTTP(w, bearerRequest("Bearer "+token+"-invalid"))
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("invalid bearer: HTTP %d", w.Code)
			}
			a, err := st.ListAuditEvents(ctx, 0, 10)
			if err != nil || len(a) != 1 || a[0].ActorID != user.ID || a[0].ActorEmail != email || a[0].APIKeyID != "" ||
				a[0].AuthMethod != "oidc_token" || a[0].Action != "fixture.mcp" || a[0].Status != 200 || a[0].CreatedAt.Before(before) || a[0].CreatedAt.After(time.Now()) {
				t.Fatal("bearer audit attribution or outcome mismatch")
			}
			u, err := st.ListUsageEvents(ctx, time.Time{})
			if err != nil || len(u) != 1 || u[0].ActorID != user.ID || u[0].APIKeyID != "" || u[0].MatchCount != 2 {
				t.Fatal("bearer usage mismatch")
			}
			raw, err := json.Marshal([]any{a, u})
			if err != nil || strings.Contains(string(raw), token) || strings.Contains(string(raw), cfg.OIDC.ClientSecret) {
				t.Fatal("unsafe event payload")
			}
		})
	}
}
