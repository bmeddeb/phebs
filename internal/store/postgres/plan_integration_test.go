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

func TestPostgresReadyPlan(t *testing.T) {
	s := ownerConfig(t, "phebs_plan")
	ctx := t.Context()
	if err := Migrate(ctx, s); err != nil {
		t.Fatal(err)
	}
	c, err := poolConfig(s, migrator)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.ConnectConfig(ctx, c.ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer closeSession(admin)
	if _, err = admin.Exec(ctx, `INSERT INTO phebs.job(kind,target,status,created_at)
 SELECT 'indexing_job',n::text,'done',ARRAY[n,0] FROM generate_series(1,10000) n;
 INSERT INTO phebs.job(kind,target,created_at,not_before,attempts)
 VALUES('indexing_job','later',ARRAY[0,0],ARRAY[4000000000,0],1);
 ANALYZE phebs.job`); err != nil {
		t.Fatal(err)
	}
	db := openOwner(t, s, t.TempDir())
	plan := func(label string) {
		t.Helper()
		now := time.Now()
		rows, err := db.pool.Query(ctx, "EXPLAIN (ANALYZE,BUFFERS,COSTS OFF) "+readyCandidate, store.JobIndex, instant(&now))
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		output := strings.Join(lines, "\n")
		t.Logf("%s with 10000 terminal jobs\n%s", label, output)
		if strings.Contains(output, "Seq Scan") || !strings.Contains(output, "Index") || !strings.Contains(output, "LockRows") {
			t.Fatal("unbounded history scan or absent claim lock")
		}
	}
	plan("idle")
	if _, err := db.ClaimJob(ctx, store.JobIndex, "idle"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("delayed row was claimed")
	}
	if _, err := db.EnqueuePending(ctx, store.JobIndex, "later", false); err != nil {
		t.Fatal(err)
	}
	plan("ready")
	j, err := db.ClaimJob(ctx, store.JobIndex, "claim")
	if err != nil || j.Attempts != 1 || j.NotBefore != nil {
		t.Fatal("fresh event did not wake retry")
	}
}
