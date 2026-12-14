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
		{"phebs_first", checkAuthCreateFirstUserIsAtomic},
		{"phebs_oidc", checkAuthOIDCFirstAdminIsAtomic},
		{"phebs_keys", checkAuthAPIKeysAndSessions},
	} {
		t.Run(tc.database, func(t *testing.T) {
			tc.check(t, postgresFixture(t, tc.database)())
		})
	}
}
