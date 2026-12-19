//go:build postgresintegration

package store_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/pipelinerefusal"
	"github.com/bmeddeb/phebs/internal/store"
)

func TestPostgresGenerationTerminalFailure(t *testing.T) {
	generationFixture(t, "phebs_gen_failure", func(t *testing.T, open func() generationDB, rows func() uint64) {
		ctx := t.Context()
		db := open()
		defer func() { requireGeneration(t, db.Close(ctx)) }()
		const private = "private-worker-detail"
		invalid := pipelinerefusal.Classified(errors.New(private),
			pipelinerefusal.StageObservationPublication, pipelinerefusal.GenerationObservation,
			pipelinerefusal.ClassificationInvalid, pipelinerefusal.DimensionUnknown)
		receipt, ok := pipelinerefusal.From(invalid)
		if !ok {
			t.Fatal("missing fixture refusal")
		}
		for _, tc := range []struct {
			name              string
			offsets, attempts int
			exhaust, tie      bool
		}{
			{name: "recovered", offsets: 2, attempts: 3},
			{name: "exhausted", offsets: 2, attempts: 3, exhaust: true},
			{name: "tied", offsets: 2, attempts: 1, tie: true},
			{name: "history", offsets: 32, attempts: store.MaxGenerationAttempts},
		} {
			t.Run(tc.name, func(t *testing.T) {
				spec := scheduleSpec(tc.name, 1)
				spec.TotalItems = int64(tc.offsets)
				spec.MaxAttempts = tc.attempts
				g, err := db.EnqueueGenerationSchedule(ctx, spec)
				requireGeneration(t, err)
				_, err = db.ExpandGenerationSchedule(ctx, spec.Repository, spec.Stage, spec.Generation)
				requireGeneration(t, err)
				read := func() (*store.GenerationScheduleFailure, error) {
					return db.GetGenerationScheduleFailure(ctx, spec.Repository, spec.Stage, g.Digest)
				}
				stale := func() {
					t.Helper()
					if got, err := read(); got != nil || !errors.Is(err, store.ErrGenerationStale) {
						t.Fatalf("unexpected failure for active or superseded schedule: %+v, %v", got, err)
					}
				}
				// Offset zero fails on its first attempt. Other offsets leave
				// failed rows on every retry, even when they ultimately succeed.
				for range 1 + (tc.offsets-1)*tc.attempts {
					c, err := db.ClaimGenerationChunk(ctx, spec.ResourceClass, "worker")
					requireGeneration(t, err)
					switch {
					case c.Offset == 0:
						requireGeneration(t, db.FailGenerationChunk(ctx, *c, store.DurableErrorText(invalid)))
						stale()
					case tc.tie:
						requireGeneration(t, db.FailGenerationChunk(ctx, *c, private))
					case c.Attempt+1 < tc.attempts:
						_, err := db.RetryGenerationChunk(ctx, *c, private, time.Now().Add(-time.Second))
						requireGeneration(t, err)
					case tc.exhaust:
						if _, err := db.RetryGenerationChunk(ctx, *c, private, time.Now()); !errors.Is(err, store.ErrGenerationExhausted) {
							t.Fatalf("exhaustion: %v", err)
						}
					default:
						requireGeneration(t, db.CompleteGenerationChunk(ctx, *c))
					}
				}
				settled, err := db.GetGenerationSchedule(ctx, spec.Repository, spec.Stage)
				requireGeneration(t, err)
				failures := 1
				if tc.exhaust || tc.tie {
					failures++
				}
				if settled.Status != store.GenerationScheduleSettled || settled.Failed != failures || settled.Succeeded != tc.offsets-failures {
					t.Fatalf("settlement: %+v", settled)
				}
				before := rows()
				got, err := read()
				requireGeneration(t, err)
				count := rows() - before
				t.Logf("materialized=%d returned_rows=%d", settled.Materialized, count)
				if count != 2 || got == nil || got.ScheduleDigest != g.Digest || got.Generation != g.Generation {
					t.Fatalf("wrong projection: %+v, rows=%d", got, count)
				}
				data, err := json.Marshal(got)
				requireGeneration(t, err)
				if bytes.Contains(data, []byte(private)) {
					t.Fatal("exposed worker detail")
				}
				if tc.exhaust {
					if got.Attempt != tc.attempts-1 || got.Refusal != nil {
						t.Fatalf("wrong exhausted attempt: %s", data)
					}
				} else if got.Attempt != 0 || got.Refusal == nil || *got.Refusal != receipt {
					t.Fatalf("lost terminal refusal: %s", data)
				}
				spec.Generation = scheduleSpec(tc.name, 2).Generation
				_, err = db.EnqueueGenerationSchedule(ctx, spec)
				requireGeneration(t, err)
				stale()
			})
		}
	})
}
