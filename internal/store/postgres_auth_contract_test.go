//go:build postgresintegration

package store_test

import (
	"testing"

	"github.com/bmeddeb/phebs/internal/store"
)

func TestPostgresAuthContract(t *testing.T) {
	for _, tc := range []struct {
		database string
		check    func(*testing.T, store.AuthStore)
	}{
		{"phebs_users", checkAuthUsersAndOIDCIdentity},
		{"phebs_local", checkAuthMultipleLocalUsersDoNotCollideOnEmptyOIDCIdentity},
		{"phebs_first", func(t *testing.T, db store.AuthStore) {
			if n := checkAuthCreateFirstUserIsAtomic(t, db); n != authContenders-1 {
				t.Fatalf("local setup: got %d conflicts, want %d", n, authContenders-1)
			}
		}},
		{"phebs_oidc", func(t *testing.T, db store.AuthStore) {
			if n := checkAuthOIDCFirstAdminIsAtomic(t, db); n != authContenders {
				t.Fatalf("OIDC contention: got %d users, want %d", n, authContenders)
			}
		}},
		{"phebs_keys", checkAuthAPIKeysAndSessions},
	} {
		t.Run(tc.database, func(t *testing.T) {
			tc.check(t, postgresFixture(t, tc.database)())
		})
	}
}
