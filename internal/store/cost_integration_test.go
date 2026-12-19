//go:build postgresintegration

package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	surrealdb "github.com/surrealdb/surrealdb.go"
)

func TestOperatingSurrealHistory(t *testing.T) {
	if os.Getenv("PHEBS_CHECKPOINT_FIRST") == "" {
		t.Skip("use scripts/test-postgres.sh --measure-cost")
	}
	ctx := t.Context()
	db, err := OpenLocal(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	digest := "sha256:" + strings.Repeat("a", 64)
	explain := func(label, sql string, vars map[string]any) {
		t.Helper()
		results, err := surrealdb.Query[any](ctx, db.db, sql+" EXPLAIN FULL", vars)
		if err != nil {
			t.Fatal(err)
		}
		for _, result := range *results {
			if result.Error != nil {
				t.Fatal(result.Error.Message)
			}
		}
		raw, err := json.Marshal(results)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("surreal_plan=%s plan_json=%s", label, raw)
	}
	// Batched, synthetic history. Measure only the public operations after
	// seeding. A receipt has one fact and no assertion rows.
	start := 1
	for _, n := range []int{10000, 100000} {
		for ; start <= n; start += 500 {
			jobs := make([]map[string]any, 500)
			chunks := make([]map[string]any, 500)
			for i := range jobs {
				id := strconv.Itoa(start + i)
				jobs[i] = map[string]any{"target": id, "status": "done", "created_at": time.Unix(int64(start+i), 0).UTC(), "attempts": 0}
				chunks[i] = map[string]any{"id": evidenceChunkRecordID(id, digest), "run_id": id, "chunk_id": digest, "content_digest": digest, "fact_count": 1, "row_delta": 0, "reference_delta": 0}
			}
			requireJobHistoryQuery(t, ctx, db, `INSERT INTO indexing_job $jobs RETURN NONE;
 INSERT INTO evidence_chunk $chunks RETURN NONE;`, map[string]any{"jobs": jobs, "chunks": chunks})
		}
		t.Logf("history_size=%d per table", n)
		requireBoundedJobHistoryPlan(t, ctx, db, JobIndex, nil)
		explain("idle", claimCandidateSQL, map[string]any{"table": string(JobIndex)})
		explain("receipt", "SELECT run_id, chunk_id, content_digest, fact_count, row_delta, reference_delta FROM $rid LIMIT 1", map[string]any{"rid": evidenceChunkRecordID(strconv.Itoa(n), digest)})
		for i := range 10 {
			begin := time.Now()
			if _, err = db.ClaimJob(ctx, JobIndex, "idle"); !errors.Is(err, ErrNotFound) {
				t.Fatal("nonempty queue", err)
			}
			idle := time.Now()
			page, err := db.ListJobsPage(ctx, JobPageQuery{Kind: JobIndex, Limit: 100})
			if err != nil || len(page.Jobs) != 100 || page.Next == nil {
				t.Fatal("invalid history", err)
			}
			history := time.Now()
			item, err := db.GetEvidenceChunkAccounting(ctx, strconv.Itoa(n-i), digest)
			if err != nil || item.FactCount != 1 {
				t.Fatal("invalid receipt", err)
			}
			t.Logf("history_sample backend=surrealkv size=%d idle_ns=%d history_ns=%d receipt_ns=%d", n, idle.Sub(begin).Nanoseconds(), history.Sub(idle).Nanoseconds(), time.Since(history).Nanoseconds())
		}
	}
}
