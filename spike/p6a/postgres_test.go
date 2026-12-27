//go:build postgresintegration

package p6a

import (
	"os"
	"strconv"
	"testing"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store/postgres"
)

func TestPostgresP6A(t *testing.T) { checkRecovery(t, postgresFixture(t, "phebs_p6a")) }

func TestPostgresP6B(t *testing.T) { checkMonoRecovery(t, postgresFixture(t, "phebs_p6b")) }

func postgresFixture(t *testing.T, database string) func(testing.TB, string) Catalog {
	t.Helper()
	port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
	must(t, err)
	cfg := config.Storage{Backend: "postgresql", Postgres: &config.Postgres{Host: os.Getenv("PHEBS_TEST_SOCKET"), Database: database, Port: uint16(port), MaxConns: 6}}
	must(t, postgres.Migrate(t.Context(), cfg))
	return func(t testing.TB, root string) Catalog {
		st, err := postgres.Open(t.Context(), cfg, root)
		must(t, err)
		return st
	}
}
