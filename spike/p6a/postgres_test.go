//go:build postgresintegration

package p6a

import (
	"os"
	"strconv"
	"testing"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store/postgres"
)

func TestPostgresP6A(t *testing.T) {
	port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
	must(t, err)
	cfg := config.Storage{Backend: "postgresql", Postgres: &config.Postgres{Host: os.Getenv("PHEBS_TEST_SOCKET"), Database: "phebs_p6a", Port: uint16(port), MaxConns: 6}}
	must(t, postgres.Migrate(t.Context(), cfg))
	checkRecovery(t, func(t testing.TB, root string) Catalog {
		st, err := postgres.Open(t.Context(), cfg, root)
		must(t, err)
		return st
	})
}
