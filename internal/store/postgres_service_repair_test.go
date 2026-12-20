//go:build postgresintegration

package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	sc "github.com/bmeddeb/phebs/internal/servicecatalog"
	"github.com/bmeddeb/phebs/internal/store"
)

type repairStore interface {
	serviceDB
	serviceTargetStore
	store.ServiceRuntimeSelectorWriter
	store.ServiceRuntimeSelectorReader
	ListServiceStateV3RowsSnapshot(context.Context, string, string, int, uint64, string) ([]sc.ServiceState, error)
}

func TestPostgresServiceRepairRestart(t *testing.T) {
	for _, mode := range []string{"resume", "replace", "behind"} {
		t.Run(mode, func(t *testing.T) {
			t.Run("surrealkv", func(t *testing.T) {
				dir := t.TempDir()
				checkServiceRepairRestart(t, mode, func() repairStore {
					db, err := store.OpenLocal(t.Context(), dir)
					mustService(t, err)
					return db
				})
			})
			t.Run("postgresql", func(t *testing.T) {
				open := postgresFixture(t, "phebs_service_"+mode)
				checkServiceRepairRestart(t, mode, func() repairStore { return open() })
			})
		})
	}
}

func checkServiceRepairRestart(t *testing.T, mode string, open func() repairStore) {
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
		rows, e := db.ListServiceStateV3RowsSnapshot(ctx, serviceRepo, "", 3, selected.StateControlRevision, selected.StateSummaryDigest)
		mustService(t, e)
		if len(rows) != 1 || rows[0].ServiceKey != "svc-0000" || rows[0].DisplayName != "Before" {
			t.Fatal("selected page changed")
		}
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
	// The selected version can lag the latest committed state. Restoring
	// the selected value in that case would rewind a committed change.
	if mode == "behind" {
		mustService(t, db.PublishServiceCatalogV3Candidate(ctx, servicesFixture(t, 1, "between", "Committed")))
		runServices(t, db, "")
		checkSelected()
	}
	before, err := db.GetServiceStateV3Point(ctx, serviceRepo, "svc-0000")
	mustService(t, err)
	committed, err := db.GetServiceStateV3Summary(ctx, serviceRepo)
	mustService(t, err)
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
	wantRoot, wantCount := next.Root.Digest, 2
	if mode == "resume" {
		resume(2)
		if n := runServices(t, db, ""); n != 0 {
			t.Fatalf("repair rewrote %d rows", n)
		}
	} else {
		mustService(t, db.PublishServiceCatalogV3Candidate(ctx, replacement))
		restart()
		if local, ok := db.(*store.Surreal); ok {
			_, err := local.ValidateServiceCatalogV3Precious(ctx)
			mustService(t, err)
		}
		if _, err := db.ProcessServiceStateV3Chunk(ctx, *c); err == nil {
			t.Fatal("retired repair accepted a late chunk")
		}
		if _, err := db.ClaimGenerationChunk(ctx, store.GenerationResourceCPU, "late"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("obsolete work: %v", err)
		}
		got, err := db.GetServiceStateV3Point(ctx, serviceRepo, "svc-0000")
		mustService(t, err)
		if got.StateDigest != before.StateDigest || got.ControlRevision != before.ControlRevision || got.DisplayName != before.DisplayName {
			t.Fatal("lost committed service")
		}
		if _, err := db.GetServiceStateV3Point(ctx, serviceRepo, "svc-0001"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("private service survived: %v", err)
		}
		if n := runServices(t, db, ""); n != 1 {
			t.Fatalf("replacement applied %d rows", n)
		}
		wantRoot, wantCount = replacement.Root.Digest, 1
	}
	restart()
	summary, err := db.GetServiceStateV3Summary(ctx, serviceRepo)
	mustService(t, err)
	if summary.CatalogGeneration != wantRoot || summary.LiveServiceCount != wantCount || summary.TombstoneCount != 0 || summary.ControlRevision != committed.ControlRevision+1 {
		t.Fatalf("wrong summary after repair: %+v", summary)
	}
	if mode != "resume" {
		if n := runServices(t, db, candidateDigest('b')); n != 1 {
			t.Fatalf("replacement activated %d rows", n)
		}
		restart()
		if _, err := db.GetServiceStateV3Point(ctx, serviceRepo, "svc-0001"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("private row became visible: %v", err)
		}
	}
}
