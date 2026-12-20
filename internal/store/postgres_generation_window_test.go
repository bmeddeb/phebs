//go:build postgresintegration

package store_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
)

// Give every schedule a real last-claim time. An entirely new schedule
// sorts before previously claimed ones and would miss the starvation case.
func TestPostgresGenerationClaimWindow(t *testing.T) {
	for _, mode := range []string{"mixed", "deferred", "tokens"} {
		t.Run(mode, func(t *testing.T) {
			generationFixture(t, "phebs_gen_window_"+mode, func(t *testing.T, open func() generationDB, rows func() uint64) {
				checkGenerationClaimWindow(t, mode, open(), rows)
			})
		})
	}
}

func checkGenerationClaimWindow(t *testing.T, mode string, db generationDB, rows func() uint64) {
	t.Helper()
	ctx := t.Context()
	defer func() { requireGeneration(t, db.Close(ctx)) }()
	const window = 512 // Historical candidate cutoff.
	const cpu = store.GenerationResourceCPU
	const worker = "window-worker"
	future := time.Now().Add(time.Hour)
	var held, ready store.GenerationChunk
	for i := 0; i <= window; i++ {
		spec := scheduleSpec(fmt.Sprintf("window-%04d", i), 1)
		spec.TotalItems = 2
		limited := mode == "tokens" || (mode == "mixed" && i%2 == 0)
		if !limited && i != window {
			spec.TotalItems = 1
		}
		_, err := db.EnqueueGenerationSchedule(ctx, spec)
		requireGeneration(t, err)
		_, err = db.ExpandGenerationSchedule(ctx, spec.Repository, spec.Stage, spec.Generation)
		requireGeneration(t, err)
		c, err := db.ClaimGenerationChunk(ctx, cpu, worker)
		if err != nil || c == nil || c.Repository != spec.Repository || c.Offset != 0 {
			t.Fatalf("seed %d: %+v %v", i, c, err)
		}
		switch {
		case i == window:
			ready = *c
			requireGeneration(t, db.CompleteGenerationChunk(ctx, *c))
		case limited:
			// The sole token is held while a second chunk is pending.
			if i == 0 {
				held = *c
			}
		case i%4 < 2:
			requireGeneration(t, db.DeferGenerationChunk(ctx, *c, "wait", time.Hour))
		default:
			_, err = db.RetryGenerationChunk(ctx, *c, "retry", future)
			requireGeneration(t, err)
		}
	}
	queries := store.IntegrationQueries
	if _, ok := db.(*postgres.Store); ok {
		queries = func() uint64 { n, _, _ := postgres.IntegrationChecks(); return n }
	}
	claim := func(label string) (*store.GenerationChunk, error) {
		t.Helper()
		q, n, start := queries(), rows(), time.Now()
		c, err := db.ClaimGenerationChunk(ctx, cpu, worker)
		t.Logf("%s queries=%d returned_rows=%d elapsed=%s", label, queries()-q, rows()-n, time.Since(start))
		return c, err
	}
	expect := func(label string, first store.GenerationChunk) {
		t.Helper()
		for range 2 {
			c, err := claim(label)
			if errors.Is(err, store.ErrNotFound) {
				// Polling a different class must not rewind the CPU scan.
				if other, e := db.ClaimGenerationChunk(ctx, store.GenerationResourceIO, worker); other != nil || !errors.Is(e, store.ErrNotFound) {
					t.Fatalf("class leak: %+v %v", other, e)
				}
				continue
			}
			requireGeneration(t, err)
			if c == nil || c.ScheduleDigest != first.ScheduleDigest || c.Offset != 1 || c.Attempt != 0 {
				t.Fatalf("%s: wrong schedule or early retry: %+v", label, c)
			}
			requireGeneration(t, db.CompleteGenerationChunk(ctx, *c))
			return
		}
		t.Fatalf("%s: ready offset starved behind %d ineligible schedules", label, window)
	}
	expect("tail", ready)
	if c, err := claim("idle"); !errors.Is(err, store.ErrNotFound) || c != nil {
		t.Fatalf("ineligible work ran: %+v %v", c, err)
	}
	if mode != "deferred" {
		requireGeneration(t, db.CompleteGenerationChunk(ctx, held))
		expect("released", held)
	}
}
