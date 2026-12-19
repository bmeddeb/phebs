//go:build postgresintegration

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

func TestOperatingHistory(t *testing.T) {
	if os.Getenv("PHEBS_CHECKPOINT_FIRST") == "" {
		t.Skip("use scripts/test-postgres.sh --measure-cost")
	}
	ctx := t.Context()
	cfg := ownerConfig(t, "phebs_cost")
	cfg.Postgres.MaxConns = 6
	retentionOK(t, Migrate(ctx, cfg))
	c, err := poolConfig(cfg, migrator)
	retentionOK(t, err)
	admin, err := pgx.ConnectConfig(ctx, c.ConnConfig)
	retentionOK(t, err)
	defer closeSession(admin)
	db := openOwner(t, cfg, t.TempDir())
	run := func(sql string, args ...any) {
		t.Helper()
		_, err := admin.Exec(ctx, sql, args...)
		retentionOK(t, err)
	}
	// Exercise production statements through the runtime pool. Report actual
	// tuples and buffers separately; dead index entries need not emit tuples.
	plan := func(label string, bound int, sql string, args ...any) {
		t.Helper()
		var raw []byte
		retentionOK(t, db.pool.QueryRow(ctx, "EXPLAIN (ANALYZE,BUFFERS,COSTS OFF,FORMAT JSON) "+sql, args...).Scan(&raw))
		var plans []struct {
			Plan    planNode
			Elapsed float64 `json:"Execution Time"`
		}
		retentionOK(t, json.Unmarshal(raw, &plans))
		p := plans[0].Plan
		var compact json.RawMessage = raw
		data, err := json.Marshal(compact)
		retentionOK(t, err)
		t.Logf("plan=%s examined=%d returned=%.0f buffers=%d elapsed_ms=%.3f plan_json=%s", label, p.examined(), p.Rows, p.Read+p.Hits, plans[0].Elapsed, data)
		if p.examined() > bound || strings.Contains(string(raw), "Seq Scan") || !strings.Contains(string(raw), "Index") {
			t.Fatal("unbounded plan", label)
		}
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	lower := 1
	for _, n := range []int{10000, 100000} {
		run(`INSERT INTO phebs.job(kind,target,status,created_at)
 SELECT 'indexing_job',n::text,'done',ARRAY[n,0] FROM generate_series($1::integer,$2::integer) n`, lower, n)
		run(`INSERT INTO phebs.evidence_run(id,repo,scope,head,unit,domain,started,metadata,status,candidate,plan,active)
 SELECT n::text,'example.invalid/old',n::text,'','','test','2000-01-01'::timestamptz+n*interval '1 second','{}','superseded','','',false
 FROM generate_series($1::integer,$2::integer) n`, lower, n)
		run(`INSERT INTO phebs.evidence_chunk(run_id,id,digest,facts,rows_count,refs)
 SELECT n::text,$3,$3,1,0,0 FROM generate_series($1::integer,$2::integer) n`, lower, n, digest)
		lower = n + 1
		run("VACUUM ANALYZE phebs.evidence_chunk")
		run("VACUUM ANALYZE phebs.job")
		run("VACUUM ANALYZE phebs.evidence_run")
		now := time.Now()
		t.Logf("history_size=%d per table", n)
		plan("idle", 1, readyCandidate, store.JobIndex, instant(&now))
		plan("history", store.JobHistoryScanRows+1, historySQL, store.JobIndex, "", store.MaxJobHistoryTargetCharacters, store.MaxJobHistoryErrorCharacters, store.MaxJobHistoryClaimedByCharacters, store.JobHistoryScanRows+1)
		plan("unpinned", 4, evidenceVictim, now)
		plan("receipt", 1, receiptSQL, strconv.Itoa(n), digest)
		for i := range 10 {
			begin := time.Now()
			if _, err = db.ClaimJob(ctx, store.JobIndex, "idle"); !errors.Is(err, store.ErrNotFound) {
				t.Fatal("nonempty queue", err)
			}
			idle := time.Now()
			page, err := db.ListJobsPage(ctx, store.JobPageQuery{Kind: store.JobIndex, Limit: 100})
			if err != nil || len(page.Jobs) != 100 || page.Next == nil {
				t.Fatal("invalid history", err)
			}
			history := time.Now()
			item, err := db.GetEvidenceChunkAccounting(ctx, strconv.Itoa(n-i), digest)
			if err != nil || item.FactCount != 1 {
				t.Fatal("invalid receipt", err)
			}
			t.Logf("history_sample backend=postgresql size=%d idle_ns=%d history_ns=%d receipt_ns=%d", n, idle.Sub(begin).Nanoseconds(), history.Sub(idle).Nanoseconds(), time.Since(history).Nanoseconds())
		}
	}
	run(`INSERT INTO phebs.evidence_pin(run_id,owner,owner_key,partitioned)
 SELECT id,'retained','pin',false FROM phebs.evidence_run WHERE id<>'100000'`)
	run("VACUUM ANALYZE phebs.evidence_run")
	plan("99999_pinned", 4, evidenceVictim, time.Now())
	run("INSERT INTO phebs.evidence_pin(run_id,owner,owner_key,partitioned) VALUES('100000','retained','pin',false)")
	run("VACUUM ANALYZE phebs.evidence_run")
	plan("all_pinned", 4, evidenceVictim, time.Now())
	checkBlockedCancellation(t, db, admin)
	now := time.Now()
	plan("ready", 1, readyCandidate, store.JobIndex, instant(&now))
}

func checkBlockedCancellation(t *testing.T, db *Store, admin *pgx.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tx, err := admin.Begin(ctx)
	retentionOK(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	retentionOK(t, lockTarget(ctx, tx, store.JobIndex, "cancel"))
	wait, stop := context.WithCancel(ctx)
	defer stop()
	results := make(chan error, 8)
	for range cap(results) {
		go func() { _, err := db.EnqueuePending(wait, store.JobIndex, "cancel", false); results <- err }()
	}
	var blocked, peak int
	for {
		retentionOK(t, tx.QueryRow(ctx, `SELECT count(*) FILTER(WHERE cardinality(pg_blocking_pids(pid))>0),count(*)
 FROM pg_stat_activity WHERE datname=current_database() AND usename='phebs_runtime'`).Scan(&blocked, &peak))
		if blocked == 6 {
			break
		}
		_, err = tx.Exec(ctx, "SELECT pg_stat_clear_snapshot()")
		retentionOK(t, err)
		time.Sleep(5 * time.Millisecond)
	}
	start := time.Now()
	stop()
	for range cap(results) {
		if err := <-results; !errors.Is(err, context.Canceled) {
			t.Fatal("wrong cancellation", err)
		}
	}
	elapsed := time.Since(start)
	retentionOK(t, tx.Rollback(ctx))
	if _, err = db.ClaimJob(ctx, store.JobIndex, "idle"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("canceled enqueue survived", err)
	}
	_, err = db.EnqueuePending(ctx, store.JobIndex, "after", false)
	retentionOK(t, err)
	t.Logf("blocked=%d runtime_connections=%d canceled=%d cancel_ns=%d no_late_mutation=true pool_recovered=true", blocked, peak, cap(results), elapsed.Nanoseconds())
}
