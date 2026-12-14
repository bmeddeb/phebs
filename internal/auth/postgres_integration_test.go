//go:build postgresintegration

package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
)

type persistedAuth interface {
	store.AuthStore
	Close(context.Context) error
}

// Reopen the actual store and data directory, including PostgreSQL migration
// reconciliation. A fresh service alone wouldn't test disk persistence.
func authFixture(t *testing.T, backend, database string) func() store.AuthStore {
	t.Helper()
	dir := t.TempDir()
	var active persistedAuth
	closeStore := func() {
		if active != nil {
			if err := active.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
			active = nil
		}
	}
	t.Cleanup(closeStore)
	return func() store.AuthStore {
		closeStore()
		ctx := t.Context()
		if backend == "surrealkv" {
			db, err := store.OpenLocal(ctx, dir)
			if err != nil {
				t.Fatal(err)
			}
			active = db
		} else {
			port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
			if err != nil {
				t.Fatal("run make ci-postgres")
			}
			cfg := config.Storage{Backend: "postgresql", Postgres: &config.Postgres{
				Host: os.Getenv("PHEBS_TEST_SOCKET"), Port: uint16(port), Database: database, MaxConns: 4,
			}}
			if err := postgres.Migrate(ctx, cfg); err != nil {
				t.Fatal(err)
			}
			db, err := postgres.Open(ctx, cfg, dir)
			if err != nil {
				t.Fatal(err)
			}
			active = db
		}
		return active
	}
}

func TestPostgresAuthHTTP(t *testing.T) {
	for _, backend := range []string{"surrealkv", "postgresql"} {
		t.Run(backend+"/password-session-keys", func(t *testing.T) {
			open := authFixture(t, backend, "phebs_credentials")
			checkSetupLoginSessionAPIKeyAndCSRF(t, open(), open)
		})
		t.Run(backend+"/oidc-browser", func(t *testing.T) {
			open := authFixture(t, backend, "phebs_browser")
			checkOIDCLoginBridgesToSession(t, open())
		})
		t.Run(backend+"/bearer", func(t *testing.T) {
			open := authFixture(t, backend, "phebs_bearer")
			checkPersistedBearers(t, open)
		})
	}
}

func checkPersistedBearers(t *testing.T, open func() store.AuthStore) {
	ctx := t.Context()
	issuer, key, sign := newBearerIDP(t)
	st := open()
	u, err := st.UpsertOIDCUser(ctx, issuer, "42", "agent@example.com", "agent@example.com", "Agent", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetUserByOIDCIdentity(ctx, issuer+"/", "42"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("issuer mismatch")
	}
	now := time.Now().UTC().Truncate(time.Second)
	expiry := now.Add(time.Hour)
	const named = "phebs_reader.private-test-value"
	const legacy = "phebs_legacy-shaped.token"
	_, err = st.CreateAPIKey(ctx, store.APIKey{ID: "reader", UserID: u.ID, Name: "reader", Prefix: "phebs_reader", Hash: bearerHash(named), CreatedAt: now, ExpiresAt: &expiry})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Auth{CookieSecure: insecureCookieConfig(), APIKey: legacy, OIDC: config.OIDC{
		IssuerURL: issuer, ClientID: "bbc-test", ClientSecret: "client-secret", RedirectURL: "http://127.0.0.1/callback",
		AcceptBearerTokens: true, BearerAudiences: []string{"bbc-test"},
	}}
	newService := func(ctx context.Context) *Service {
		svc, err := New(ctx, Options{Store: st, Config: cfg, Now: func() time.Time { return now }})
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	first, cancel := context.WithCancel(ctx)
	defer cancel()
	svc := newService(first)
	authenticate := func(token string) (Principal, error) { return svc.AuthenticateMCP(bearerRequest("Bearer " + token)) }
	if p, err := authenticate(legacy); err != nil || !p.IsAdmin || p.User != nil {
		t.Fatal("legacy key rejected")
	}
	if k, err := st.GetAPIKey(ctx, legacyKeyID); err != nil || k.Hash != bearerHash(legacy) || k.UserID != store.LegacyAPIKeyUserID {
		t.Fatal("legacy key storage mismatch")
	}
	if err := st.RevokeAPIKey(ctx, legacyKeyID, store.LegacyAPIKeyUserID, now); err != nil {
		t.Fatal(err)
	}
	if p, err := authenticate(named); err != nil || p.User == nil || p.User.ID != u.ID {
		t.Fatal("named key rejected")
	}
	if k, err := st.GetAPIKey(ctx, "reader"); err != nil || k.LastUsedAt == nil || !k.LastUsedAt.Equal(now) {
		t.Fatal("last use missing")
	}
	cancel()
	st = open()
	svc = newService(ctx)
	if _, err := authenticate(legacy); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("legacy revocation lost")
	}
	const rotated = "rotated-legacy-key"
	if err := st.SetLegacyAPIKey(ctx, bearerHash(rotated), now); err != nil {
		t.Fatal(err)
	}
	if _, err := authenticate(rotated); err != nil {
		t.Fatal("rotated key rejected")
	}
	if err := st.SetLegacyAPIKey(ctx, "", now); err != nil {
		t.Fatal(err)
	}
	if _, err := authenticate(rotated); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("removed key accepted")
	}
	now = expiry.Add(-time.Second)
	if _, err := authenticate(named); err != nil {
		t.Fatal("premature key expiry")
	}
	now = expiry
	if _, err := authenticate(named); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("key accepted at expiry")
	}
	token := sign("42", []string{"bbc-test"}, time.Now().Add(time.Hour))
	if p, err := authenticate(token); err != nil || p.User == nil || p.User.ID != u.ID || p.AuthMethod != "oidc_token" {
		t.Fatal("binding lost across restart")
	}
	checkBearerRefusals(t, svc, issuer, key, sign)
	if stats, err := st.AuthStats(ctx); err != nil || stats.Users != 1 || stats.PasswordUsers != 0 || !stats.SetupComplete {
		t.Fatalf("after bearer requests: users=%d password users=%d complete=%t err=%v", stats.Users, stats.PasswordUsers, stats.SetupComplete, err)
	}
	// Exercise the real closed pool with otherwise valid credentials. A storage
	// fault is an unavailable service, never an authenticated or anonymous call.
	if db, ok := st.(*postgres.Store); ok {
		now = expiry.Add(-time.Minute)
		if err := db.Close(ctx); err != nil {
			t.Fatal(err)
		}
		for _, credential := range []string{token, named} {
			w := httptest.NewRecorder()
			svc.RequireMCP(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("granted access after store failure") })).ServeHTTP(w, bearerRequest("Bearer "+credential))
			if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), credential) || strings.Contains(w.Body.String(), cfg.OIDC.ClientSecret) {
				t.Fatalf("storage error: HTTP %d credential leaked=%t client secret leaked=%t", w.Code, strings.Contains(w.Body.String(), credential), strings.Contains(w.Body.String(), cfg.OIDC.ClientSecret))
			}
		}
	}
}
