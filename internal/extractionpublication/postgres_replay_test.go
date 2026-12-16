//go:build postgresintegration

package extractionpublication_test

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store/postgres"
)

func TestPostgresPartitionReplay(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
	if err != nil {
		t.Fatal("run make ci-postgres")
	}
	cfg := config.Storage{Backend: "postgresql", Postgres: &config.Postgres{Host: os.Getenv("PHEBS_TEST_SOCKET"), Port: uint16(port), Database: "phebs_replay", MaxConns: 6}}
	if err := postgres.Migrate(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	fixture := recoveryFixtureWithStore(t, ctx, 3, 0, 0, func(ctx context.Context, dir string) (recoveryStore, error) { return postgres.Open(ctx, cfg, dir) })
	checkPartitionReplay(t, ctx, fixture)
}
