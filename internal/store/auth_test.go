package store_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
)

func TestAuthUsersAndOIDCIdentity(t *testing.T) {
	checkAuthUsersAndOIDCIdentity(t, newTestStore(t))
}

func checkAuthUsersAndOIDCIdentity(t *testing.T, s store.AuthStore) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)

	admin, err := s.CreateFirstUser(ctx, store.User{
		ID: "admin", Email: "Admin@example.com", NormalizedEmail: "admin@example.com",
		DisplayName: "Admin", PasswordHash: "$argon2id$redacted", CreatedAt: now,
	})
	if err != nil {
		t.Fatalf("CreateFirstUser: %v", err)
	}
	if !admin.IsAdmin || admin.PasswordHash == "" {
		t.Fatalf("first user: admin=%t password set=%t", admin.IsAdmin, admin.PasswordHash != "")
	}
	if _, err := s.CreateFirstUser(ctx, store.User{
		ID: "other", Email: "other@example.com", NormalizedEmail: "other@example.com",
		PasswordHash: "hash", CreatedAt: now,
	}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("second CreateFirstUser err = %v, want ErrConflict", err)
	}

	stats, err := s.AuthStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Users != 1 || stats.PasswordUsers != 1 {
		t.Fatalf("AuthStats = %+v, want 1 user/password user", stats)
	}

	if _, err := s.UpsertOIDCUser(ctx, "https://idp.example", "subject-1",
		"Admin@example.com", "admin@example.com", "OIDC Admin", true); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("OIDC email collision err = %v, want ErrConflict", err)
	}
	stillLocal, err := s.GetUserByID(ctx, admin.ID)
	if err != nil || stillLocal.OIDCIssuer != "" || stillLocal.OIDCSubject != "" {
		t.Fatalf("after OIDC collision: local user found=%t, has binding=%t", stillLocal != nil, stillLocal != nil && (stillLocal.OIDCIssuer != "" || stillLocal.OIDCSubject != ""))
	}
	if _, err := s.UpsertOIDCUser(ctx, "https://idp.example", "subject-2",
		"Admin@example.com", "admin@example.com", "Attacker", true); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("conflicting subject err = %v, want ErrConflict", err)
	}
	if _, err := s.UpsertOIDCUser(ctx, "https://idp.example", "subject-3",
		"new@example.com", "new@example.com", "New User", false); err == nil {
		t.Fatal("unverified OIDC email unexpectedly accepted")
	}
	newUser, err := s.UpsertOIDCUser(ctx, "https://idp.example", "subject-3",
		"new@example.com", "new@example.com", "New User", true)
	if err != nil {
		t.Fatalf("create OIDC user: %v", err)
	}
	if newUser.IsAdmin {
		t.Fatal("second user unexpectedly became admin")
	}
	repeated, err := s.UpsertOIDCUser(ctx, "https://idp.example", "subject-3",
		"new@example.com", "new@example.com", "Updated Name", true)
	if err != nil || repeated.ID != newUser.ID || repeated.DisplayName != "Updated Name" {
		t.Fatal("repeat OIDC login did not refresh the same account")
	}
	for _, identity := range [][2]string{{"https://IDP.example", "subject-3"}, {"https://idp.example", "Subject-3"}} {
		if _, err := s.GetUserByOIDCIdentity(ctx, identity[0], identity[1]); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("inexact issuer or subject resolved")
		}
		if _, err := s.UpsertOIDCUser(ctx, identity[0], identity[1], "new@example.com", "new@example.com", "Other", true); !errors.Is(err, store.ErrConflict) {
			t.Fatal("OIDC email collision did not fail closed")
		}
	}
}

func TestAuthMultipleLocalUsersDoNotCollideOnEmptyOIDCIdentity(t *testing.T) {
	checkAuthMultipleLocalUsersDoNotCollideOnEmptyOIDCIdentity(t, newTestStore(t))
}

func checkAuthMultipleLocalUsersDoNotCollideOnEmptyOIDCIdentity(t *testing.T, s store.AuthStore) {
	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := s.CreateFirstUser(ctx, store.User{
		ID: "local-1", Email: "one@example.com", NormalizedEmail: "one@example.com",
		PasswordHash: "hash-1", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	second, err := s.CreateUser(ctx, store.User{
		ID: "local-2", Email: "two@example.com", NormalizedEmail: "two@example.com",
		PasswordHash: "hash-2", CreatedAt: now,
	})
	if err != nil {
		t.Fatalf("second local user collided on absent OIDC fields: %v", err)
	}
	if second.IsAdmin || second.OIDCIssuer != "" || second.OIDCSubject != "" {
		t.Fatalf("second local user: admin=%t issuer set=%t subject set=%t", second.IsAdmin, second.OIDCIssuer != "", second.OIDCSubject != "")
	}
	if _, err := s.CreateUser(ctx, store.User{
		ID: "local-3", Email: "duplicate@example.com", NormalizedEmail: "two@example.com",
		PasswordHash: "hash-3", CreatedAt: now,
	}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate normalized email err = %v, want ErrConflict", err)
	}
}

const authContenders = 16

func TestAuthCreateFirstUserIsAtomic(t *testing.T) {
	checkAuthCreateFirstUserIsAtomic(t, newTestStore(t))
}

func checkAuthCreateFirstUserIsAtomic(t *testing.T, s store.AuthStore) int {
	ctx := context.Background()
	var wg sync.WaitGroup
	results := make(chan error, authContenders)
	for i := range authContenders {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := s.CreateFirstUser(ctx, store.User{
				ID: fmt.Sprintf("candidate-%d", i), Email: fmt.Sprintf("user-%d@example.com", i),
				NormalizedEmail: fmt.Sprintf("user-%d@example.com", i), PasswordHash: "hash",
				CreatedAt: time.Now().UTC(),
			})
			results <- err
		}(i)
	}
	wg.Wait()
	close(results)
	successes, conflicts := 0, 0
	for err := range results {
		if err == nil {
			successes++
		} else if errors.Is(err, store.ErrConflict) {
			conflicts++
		}
	}
	stats, err := s.AuthStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if successes != 1 || stats.Users != 1 {
		t.Fatalf("concurrent setup: successes=%d conflicts=%d stats=%+v, want one user", successes, conflicts, stats)
	}
	return conflicts
}

func TestAuthOIDCFirstAdminIsAtomic(t *testing.T) {
	checkAuthOIDCFirstAdminIsAtomic(t, newTestStore(t))
}

func checkAuthOIDCFirstAdminIsAtomic(t *testing.T, s store.AuthStore) int {
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := range authContenders {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			email := fmt.Sprintf("oidc-%d@example.com", i)
			_, _ = s.UpsertOIDCUser(ctx, "https://idp.example", fmt.Sprintf("subject-%d", i),
				email, email, fmt.Sprintf("OIDC %d", i), true)
		}(i)
	}
	wg.Wait()
	users, admins := 0, 0
	for i := range authContenders {
		email := fmt.Sprintf("oidc-%d@example.com", i)
		user, err := s.GetUserByEmail(ctx, email)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		users++
		if user.IsAdmin {
			admins++
		}
	}
	if users == 0 || admins != 1 {
		t.Fatalf("concurrent OIDC creation produced users=%d admins=%d, want users>0 and exactly one admin", users, admins)
	}
	return users
}

func TestAuthAPIKeysAndSessions(t *testing.T) {
	checkAuthAPIKeysAndSessions(t, newTestStore(t))
}

func checkAuthAPIKeysAndSessions(t *testing.T, s store.AuthStore) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	key, err := s.CreateAPIKey(ctx, store.APIKey{
		ID: "key1", UserID: "user1", Name: "CI", Prefix: "phebs_key1",
		Hash: "digest-not-plaintext", CreatedAt: now,
	})
	if err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}
	if key.Hash != "digest-not-plaintext" {
		t.Fatalf("unexpected stored digest, length=%d", len(key.Hash))
	}
	if key.Capabilities == nil || len(key.Capabilities) != 0 {
		t.Fatalf("default key capabilities = %#v, want explicit empty set", key.Capabilities)
	}
	_, err = s.CreateAPIKey(ctx, store.APIKey{
		ID: "key2", UserID: "user1", Name: "Investigation agent",
		Prefix: "phebs_key2", Hash: "second-digest",
		Capabilities: []store.APIKeyCapability{"investigation:write"},
		CreatedAt:    now.Add(time.Second),
	})
	if err == nil {
		t.Fatal("retired Investigation write capability was issued")
	}
	for _, test := range []struct {
		name         string
		capabilities []store.APIKeyCapability
	}{
		{"unknown", []store.APIKeyCapability{"repository:admin"}},
		{"future", []store.APIKeyCapability{"investigation:write:v2"}},
		{"malformed", []store.APIKeyCapability{" investigation:write"}},
		{"duplicate", []store.APIKeyCapability{"investigation:write", "investigation:write"}},
	} {
		t.Run("capability_"+test.name, func(t *testing.T) {
			_, createErr := s.CreateAPIKey(ctx, store.APIKey{
				ID: "invalid-" + test.name, UserID: "user1", Name: test.name,
				Prefix: "invalid", Hash: "invalid",
				Capabilities: test.capabilities, CreatedAt: now,
			})
			if createErr == nil {
				t.Fatal("invalid capability set was persisted")
			}
		})
	}
	keys, err := s.ListAPIKeys(ctx, "user1")
	if err != nil || len(keys) != 1 {
		t.Fatalf("ListAPIKeys count=%d err=%v", len(keys), err)
	}
	if err := s.TouchAPIKey(ctx, "key1", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeAPIKey(ctx, "key1", "different-user", now); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("cross-user revoke err = %v, want ErrNotFound", err)
	}
	if err := s.RevokeAPIKey(ctx, "key1", "user1", now); err != nil {
		t.Fatal(err)
	}
	if keys, err := s.ListAPIKeys(ctx, "user1"); err != nil || len(keys) != 0 {
		t.Fatalf("active keys after revoke: count=%d err=%v", len(keys), err)
	}

	payload := []byte("encoded-scs-session")
	if err := s.CommitAuthSession(ctx, "token-digest", payload, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, found, err := s.FindAuthSession(ctx, "token-digest", now)
	if err != nil || !found || !bytes.Equal(got, payload) {
		t.Fatalf("FindAuthSession size=%d found=%t err=%v", len(got), found, err)
	}
	// Overlapping requests can finish in reverse order. A renewal cannot
	// shorten a newer expiry or replace login data with an older snapshot.
	for _, ttl := range []time.Duration{90 * time.Minute, 75 * time.Minute} {
		if err := s.RefreshAuthSession(ctx, "token-digest", now, now.Add(ttl)); err != nil {
			t.Fatal(err)
		}
	}
	if got, found, err := s.FindAuthSession(ctx, "token-digest", now.Add(85*time.Minute)); err != nil || !found || !bytes.Equal(got, payload) {
		t.Fatalf("refreshed session size=%d found=%t err=%v", len(got), found, err)
	}
	// Neither an expired row nor a row removed by logout may be restored.
	if err := s.RefreshAuthSession(ctx, "token-digest", now.Add(90*time.Minute), now.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.FindAuthSession(ctx, "token-digest", now.Add(2*time.Hour)); err != nil || found {
		t.Fatalf("expired FindAuthSession found=%v err=%v", found, err)
	}
	if n, err := s.DeleteExpiredAuthSessions(ctx, now.Add(2*time.Hour)); err != nil || n != 1 {
		t.Fatalf("DeleteExpiredAuthSessions = %d, %v; want 1", n, err)
	}
	if err := s.RefreshAuthSession(ctx, "token-digest", now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.FindAuthSession(ctx, "token-digest", now); err != nil || found {
		t.Fatalf("renewal after deletion found=%v err=%v", found, err)
	}
}

func TestAuthSessionPersistsAcrossReopen(t *testing.T) {
	if _, err := exec.LookPath("surreal"); err != nil {
		t.Skip("surreal binary not installed")
	}
	ctx := context.Background()
	dir := t.TempDir()
	expiry := time.Now().UTC().Add(time.Hour)
	s, err := store.OpenLocal(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CommitAuthSession(ctx, "persisted-token-digest", []byte("persisted"), expiry); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	s, err = store.OpenLocal(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	data, found, err := s.FindAuthSession(ctx, "persisted-token-digest", time.Now().UTC())
	if err != nil || !found || string(data) != "persisted" {
		t.Fatalf("persisted session size=%d found=%t err=%v", len(data), found, err)
	}
}
