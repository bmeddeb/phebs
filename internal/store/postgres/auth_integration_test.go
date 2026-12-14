//go:build postgresintegration

package postgres

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

func TestPostgresAuthUpgrade(t *testing.T) {
	ctx := t.Context()
	cfg := ownerConfig(t, "phebs_auth_upgrade")
	if err := migrate(ctx, cfg, migrations[:6]); err != nil {
		t.Fatal(err)
	}
	if db, err := openPool(ctx, cfg); db != nil || !errors.Is(err, errSchema) {
		t.Fatal("old schema accepted")
	}
	if err := Migrate(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	db := openOwner(t, cfg, dir)
	const marker = "private-marker"
	const email = "collision-canary@example.org"
	user := store.User{ID: "ok", Email: email, NormalizedEmail: email, PasswordHash: marker}
	for _, invalid := range []store.User{
		{ID: "bad", OIDCIssuer: marker, PasswordHash: marker},
		{ID: "bad", OIDCSubject: marker, PasswordHash: marker},
	} {
		if u, err := db.CreateFirstUser(ctx, invalid); u != nil || !errors.Is(err, errAuth) || strings.Contains(err.Error(), marker) {
			t.Fatalf("incomplete binding: user returned=%t, validation error=%t", u != nil, errors.Is(err, errAuth))
		}
	}

	// Exercise an actual transactional failure after the guard is claimed,
	// independently of validation. Only this disposable database is affected.
	c, err := poolConfig(cfg, migrator)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.ConnectConfig(ctx, c.ConnConfig)
	if err != nil {
		t.Fatal("cannot connect to migration fixture")
	}
	defer closeSession(admin)
	if _, err = admin.Exec(ctx, "REVOKE INSERT ON phebs.auth_user FROM phebs_runtime"); err != nil {
		t.Fatal(err)
	}
	if u, err := db.CreateFirstUser(ctx, user); u != nil || !errors.Is(err, errAuth) {
		t.Fatalf("failed insert: user returned=%t, expected storage error=%t", u != nil, errors.Is(err, errAuth))
	}
	if stats, err := db.AuthStats(ctx); err != nil || stats.SetupComplete || stats.Users != 0 {
		t.Fatalf("after failed setup: users=%d complete=%t err=%v", stats.Users, stats.SetupComplete, err)
	}
	if _, err = admin.Exec(ctx, "GRANT INSERT ON phebs.auth_user TO phebs_runtime"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateFirstUser(ctx, user); err != nil {
		t.Fatal(err)
	}
	user.ID = "duplicate"
	if u, err := db.CreateUser(ctx, user); u != nil || !errors.Is(err, store.ErrConflict) {
		t.Fatalf("local collision: user returned=%t conflict=%t", u != nil, errors.Is(err, store.ErrConflict))
	}
	if u, err := db.UpsertOIDCUser(ctx, "https://issuer.example", "other", email, email, "", true); u != nil || !errors.Is(err, store.ErrConflict) {
		t.Fatalf("OIDC collision: user returned=%t conflict=%t", u != nil, errors.Is(err, store.ErrConflict))
	}
	expiry := time.Date(2026, 12, 14, 1, 1, 1, 123456789, time.UTC)
	if err := db.CommitAuthSession(ctx, "session-digest", []byte(marker), expiry); err != nil {
		t.Fatal(err)
	}
	key := store.APIKey{ID: "k", UserID: "ok", Hash: "duplicate-fixture-digest", CreatedAt: expiry.Add(-time.Hour), ExpiresAt: &expiry}
	if _, err := db.CreateAPIKey(ctx, key); err != nil {
		t.Fatal(err)
	}
	key.ID = "duplicate"
	if got, err := db.CreateAPIKey(ctx, key); got != nil || !errors.Is(err, store.ErrConflict) || strings.Contains(err.Error(), key.Hash) {
		t.Fatal("duplicate hash accepted or disclosed")
	}
	if err := db.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	db = openOwner(t, cfg, dir)
	if k, err := db.GetAPIKey(ctx, "k"); err != nil || k.ExpiresAt == nil || !k.ExpiresAt.Equal(expiry) {
		t.Fatal("expiry rounded across reopen")
	}
	before := expiry.Add(-time.Nanosecond)
	if n, err := db.DeleteExpiredAuthSessions(ctx, before); err != nil || n != 0 {
		t.Fatalf("before expiry: deleted=%d err=%v", n, err)
	}
	if data, found, err := db.FindAuthSession(ctx, "session-digest", before); err != nil || !found || string(data) != marker {
		t.Fatalf("before expiry: found=%t size=%d err=%v", found, len(data), err)
	}
	if data, found, err := db.FindAuthSession(ctx, "session-digest", expiry); err != nil || found || data != nil {
		t.Fatalf("at expiry: found=%t size=%d err=%v", found, len(data), err)
	}
	if n, err := db.DeleteExpiredAuthSessions(ctx, expiry); err != nil || n != 1 {
		t.Fatalf("at expiry: deleted=%d err=%v", n, err)
	}
	if err := db.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if data, found, err := db.FindAuthSession(ctx, "session-digest", before); err == nil || found || data != nil {
		t.Fatal("closed store reported a session result")
	}
}
