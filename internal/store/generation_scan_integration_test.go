//go:build postgresintegration

package store

import (
	"errors"
	"fmt"
	"testing"
	"time"

	surrealdb "github.com/surrealdb/surrealdb.go"
)

// Isolate candidate enumeration. Synthetic rows fill every token, so
// the public claim also exercises page boundaries without mutating a chunk.
func TestPostgresGenerationSurrealScan(t *testing.T) {
	ctx := t.Context()
	db, err := OpenLocal(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	seed := func(status string, n int) {
		t.Helper()
		for base := 0; base < n; base += 500 {
			batch := make([]map[string]any, min(n-base, 500))
			for i := range batch {
				id := fmt.Sprintf("%s-%05d", status, base+i)
				at := time.Unix(int64(base+i), 0).UTC()
				batch[i] = map[string]any{
					"schema": GenerationScheduleSchema, "digest": id, "repository": id, "stage": "observe",
					"resource_class": "cpu", "generation": id, "total_items": 2, "chunk_items": 1, "total_chunks": 2,
					"max_attempts": 2, "repository_tokens": 1, "next_offset": 2, "materialized": 2, "pending": 1,
					"running": 1, "succeeded": 0, "failed": 0, "status": status, "created_at": at, "updated_at": at, "last_claimed_at": at,
				}
			}
			requireJobHistoryQuery(t, ctx, db, "INSERT INTO generation_schedule $batch RETURN NONE;", map[string]any{"batch": batch})
		}
	}
	explain := func(start, live, want int) {
		t.Helper()
		vars := map[string]any{"class": "cpu", "limit": maxGenerationScheduleClaimCandidates, "start": start}
		results, err := surrealdb.Query[generationScanPlan](ctx, db.db, generationClaimPageSQL+" EXPLAIN FULL", vars)
		if err != nil {
			t.Fatal(err)
		}
		if len(*results) != 1 || (*results)[0].Error != nil {
			t.Fatalf("unexpected plan: %+v", results)
		}
		plan := (*results)[0].Result
		scan := plan.indexScan()
		if scan == nil || scan.Attributes.Index != "generation_schedule_ready" || scan.Metrics.OutputRows < want || scan.Metrics.OutputRows > live || plan.Metrics.OutputRows != want {
			t.Fatalf("start=%d live=%d plan=%+v", start, live, plan)
		}
		t.Logf("archive=10000 active=%d start=%d index_rows=%d returned=%d", live, start, scan.Metrics.OutputRows, want)
	}
	seed("superseded", 10000)
	explain(0, 0, 0)
	seed("active", 1025)
	// All tokens are held. A full miss must advance exactly one page,
	// even when a worker from a previous pass finishes late.
	const cpu = GenerationResourceCPU
	stale := db.generationPage(cpu)
	for _, start := range []int{0, 512, 1024} {
		if page := db.generationPage(cpu); page.start != start {
			t.Fatalf("start=%d, want %d", page.start, start)
		}
		want := min(512, 1025-start)
		explain(start, 1025, want)
		before := IntegrationRows()
		if c, err := db.ClaimGenerationChunk(ctx, cpu, "scan"); c != nil || !errors.Is(err, ErrNotFound) {
			t.Fatalf("blocked page: %+v %v", c, err)
		}
		if got := IntegrationRows() - before; got != uint64(want) {
			t.Fatalf("got %d rows, want %d", got, want)
		}
	}
	db.finishGenerationPage(cpu, stale, true)
	if db.generationPage(cpu).start != 0 {
		t.Fatal("late miss skipped the front after wrap")
	}
}

type generationScanPlan struct {
	Operator   string `cbor:"operator"`
	Attributes struct {
		Index string `cbor:"index"`
	} `cbor:"attributes"`
	Metrics struct {
		OutputRows int `cbor:"output_rows"`
	} `cbor:"metrics"`
	Children []generationScanPlan `cbor:"children"`
}

func (p *generationScanPlan) indexScan() *generationScanPlan {
	if p.Operator == "IndexScan" {
		return p
	}
	for i := range p.Children {
		if scan := p.Children[i].indexScan(); scan != nil {
			return scan
		}
	}
	return nil
}
