//go:build postgresintegration

package store_test

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store/postgres"
)

// The two real factories share lifecycle checks before the PostgreSQL
// repository and queue methods are available.
func TestPostgresStoreLifecycle(t *testing.T) {
	type closer interface{ Close(context.Context) error }
	check := func(t *testing.T, open func(context.Context) (closer, error)) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if s, err := open(ctx); err == nil || s != nil {
			t.Fatal("cancelled open returned a store")
		}
		for range 2 {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			s, err := open(ctx)
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			err = s.Close(ctx)
			cancel()
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	forEachStore(t, func(t *testing.T, open contractOpen) {
		check(t, func(ctx context.Context) (closer, error) { return open(ctx) })
	})
	t.Run("postgresql", func(t *testing.T) {
		port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
		if err != nil {
			t.Fatal("run make ci-postgres")
		}
		s := config.Storage{Backend: "postgresql", Postgres: &config.Postgres{
			Host: os.Getenv("PHEBS_TEST_SOCKET"), Port: uint16(port), Database: "phebs_contract", MaxConns: 2,
		}}
		if err := postgres.Migrate(t.Context(), s); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		check(t, func(ctx context.Context) (closer, error) {
			db, err := postgres.Open(ctx, s, dir)
			if err != nil {
				return nil, err
			}
			return db, nil
		})
	})
}
