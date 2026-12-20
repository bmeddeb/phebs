//go:build postgresintegration

package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
)

type repairStore interface {
	serviceDB
	serviceTargetStore
	store.ServiceRuntimeSelectorWriter
	store.ServiceRuntimeSelectorReader
}

func TestPostgresServiceRepairRestart(t *testing.T) {
	t.Run("surrealkv", func(t *testing.T) {
		dir := t.TempDir()
		checkServiceRepairRestart(t, func() repairStore {
			db, err := store.OpenLocal(t.Context(), dir)
			mustService(t, err)
			return db
		})
	})
	t.Run("postgresql", func(t *testing.T) {
		open := postgresFixture(t, "phebs_service_repair")
		checkServiceRepairRestart(t, func() repairStore { return open() })
	})
}

func checkServiceRepairRestart(t *testing.T, open func() repairStore) {
	t.Helper()
	ctx := t.Context()
	db := open()
	defer func() { mustService(t, db.Close(ctx)) }()
	seedServices(t, db)
	mustService(t, db.PublishServiceCatalogV3Candidate(ctx, servicesFixture(t, 1, "selected", "Before")))
	runServices(t, db, "")
	runServices(t, db, candidateDigest('a'))
	selected, err := db.SelectServiceRuntimeV3(ctx, serviceTargetRequest(t, db, store.ServiceRuntimeSelector{}, '1'))
	mustService(t, err)
	checkSelected := func() {
		t.Helper()
		checkSelectedService(t, db, selected, "Before")
	}
	restart := func() {
		t.Helper()
		checkSelected()
		mustService(t, db.Close(ctx))
		db = open()
		checkSelected()
	}
	claim := func() *store.GenerationChunk {
		t.Helper()
		c, err := db.ClaimGenerationChunk(ctx, store.GenerationResourceCPU, "repair")
		mustService(t, err)
		return c
	}
	// One changed member page and one summary. Exhaust the summary so
	// both engines have the same committed prefix and no unclaimed suffix.
	next := servicesFixture(t, 2, "next", "After")
	mustService(t, db.PublishServiceCatalogV3Candidate(ctx, next))
	b := startServices(t, db, "")
	if b.Plan == nil || b.Plan.TotalChunks != 2 {
		t.Fatalf("expected two chunks: %+v", b.Plan)
	}
	first := claim()
	result, err := db.ProcessServiceStateV3Chunk(ctx, *first)
	mustService(t, err)
	if first.Offset != 0 || result.Applied != 2 || result.Settled {
		t.Fatalf("unpublished prefix: %+v", result)
	}
	mustService(t, db.CompleteGenerationChunk(ctx, *first))
	checkSelected()
	for i := range store.MaxGenerationAttempts {
		c := claim()
		if c.Offset != 1 || c.Attempt != i {
			t.Fatalf("summary attempt %d: %+v", i, c)
		}
		_, err = db.RetryGenerationChunk(ctx, *c, "summary unavailable", time.Now().Add(-time.Second))
		if i+1 < store.MaxGenerationAttempts {
			mustService(t, err)
		} else if !errors.Is(err, store.ErrGenerationExhausted) {
			t.Fatalf("exhaustion: %v", err)
		}
	}
	restart()
	resume := func(n int) *store.ServiceStateV3Plan {
		t.Helper()
		p := startServices(t, db, "").Plan
		if p == nil || p.Repair != n || p.BaseChunk != 1 || p.NextChunk != 1 || p.TotalChunks != 2 {
			t.Fatalf("repair %d lost prefix: %+v", n, p)
		}
		return p
	}
	repair := resume(1)
	restart()
	replacement := servicesFixture(t, 1, "replacement", "Replacement")
	if err := db.PublishServiceCatalogV3Candidate(ctx, replacement); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("replaced live repair: %v", err)
	}
	checkSelected()
	c := claim()
	if c.ScheduleDigest != repair.ScheduleDigest || c.Offset != 0 {
		t.Fatal("wrong repair lease")
	}
	mustService(t, db.FailGenerationChunk(ctx, *c, "repair interrupted"))
	restart()
	resume(2)
	if n := runServices(t, db, ""); n != 0 {
		t.Fatalf("repair rewrote %d rows", n)
	}
	restart()
	summary, err := db.GetServiceStateV3Summary(ctx, serviceRepo)
	mustService(t, err)
	if summary.CatalogGeneration != next.Root.Digest || summary.LiveServiceCount != 2 || summary.ControlRevision != selected.StateControlRevision+1 {
		t.Fatalf("wrong summary after repair: %+v", summary)
	}
}
