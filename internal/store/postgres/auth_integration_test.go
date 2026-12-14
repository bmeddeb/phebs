//go:build postgresintegration

package postgres

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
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
	// A failed insert after claiming setup must leave setup available.
	const marker = "private-marker"
	if u, err := db.CreateFirstUser(ctx, store.User{ID: "bad", OIDCIssuer: marker, PasswordHash: marker}); u != nil || err == nil || strings.Contains(err.Error(), marker) {
		t.Fatal("invalid identity accepted or disclosed")
	}
	if stats, err := db.AuthStats(ctx); err != nil || stats.SetupComplete || stats.Users != 0 {
		t.Fatal("failed setup not rolled back")
	}
	if _, err := db.CreateFirstUser(ctx, store.User{ID: "ok", Email: "user@example.org", NormalizedEmail: "user@example.org", PasswordHash: marker}); err != nil {
		t.Fatal(err)
	}
	expiry := time.Date(2026, 12, 14, 1, 1, 1, 123456789, time.UTC)
	if err := db.CommitAuthSession(ctx, "session-digest", []byte(marker), expiry); err != nil {
		t.Fatal(err)
	}
	key := store.APIKey{ID: "k", UserID: "ok", Hash: "digest-" + marker, CreatedAt: expiry.Add(-time.Hour), ExpiresAt: &expiry}
	if _, err := db.CreateAPIKey(ctx, key); err != nil {
		t.Fatal(err)
	}
	key.ID = "duplicate"
	if got, err := db.CreateAPIKey(ctx, key); got != nil || !errors.Is(err, store.ErrConflict) || strings.Contains(err.Error(), marker) {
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
		t.Fatal("premature cleanup")
	}
	if data, found, err := db.FindAuthSession(ctx, "session-digest", before); err != nil || !found || string(data) != marker {
		t.Fatal("session lost before expiry")
	}
	if data, found, err := db.FindAuthSession(ctx, "session-digest", expiry); err != nil || found || data != nil {
		t.Fatal("session accepted at expiry")
	}
	if n, err := db.DeleteExpiredAuthSessions(ctx, expiry); err != nil || n != 1 {
		t.Fatal("cleanup missed expiry")
	}
	if err := db.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if data, found, err := db.FindAuthSession(ctx, "session-digest", before); err == nil || found || data != nil {
		t.Fatal("closed store reported a session result")
	}
}
