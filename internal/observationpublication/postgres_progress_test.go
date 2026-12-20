//go:build postgresintegration

package observationpublication

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/pipelinerefusal"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
)

// Inventory planning has exactly one offset. Use the real planning binding
// and a failed retry followed by a classified refusal at that offset.
func TestPostgresObservationFailureProgress(t *testing.T) {
	for _, backend := range []string{"surrealkv", "postgresql"} {
		t.Run(backend, func(t *testing.T) {
			ctx := t.Context()
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			dir, _, repo, _ := progressFixture(t)
			var db interface {
				store.GenerationSchedulerStore
				ProgressFailureStore
				Close(context.Context) error
			}
			if backend == "postgresql" {
				port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
				check(err)
				cfg := config.Storage{Backend: backend, Postgres: &config.Postgres{Host: os.Getenv("PHEBS_TEST_SOCKET"), Port: uint16(port), Database: "phebs_observation_progress", MaxConns: 2}}
				check(postgres.Migrate(ctx, cfg))
				db, err = postgres.Open(ctx, cfg, dir)
				check(err)
			} else {
				var err error
				db, err = store.OpenLocal(ctx, dir)
				check(err)
			}
			defer func() { check(db.Close(context.Background())) }()
			runtime := &Runtime{DataDir: dir, Store: db, Cache: &Cache{}, InventoryV2: true, AcquireTransition: noopPlanningTransition}
			disposition, err := runtime.EnqueuePlanning(ctx, repo)
			check(err)
			if disposition != PlanningEnqueued {
				t.Fatalf("planning: %s", disposition)
			}
			g, err := db.GetGenerationSchedule(ctx, repo, InventoryScheduleStageV2)
			check(err)
			_, err = db.ExpandGenerationSchedule(ctx, repo, g.Stage, g.Generation)
			check(err)
			const detail = "private planning detail"
			first, err := db.ClaimGenerationChunk(ctx, g.ResourceClass, "worker")
			check(err)
			_, err = db.RetryGenerationChunk(ctx, *first, detail, time.Now().Add(-time.Second))
			check(err)
			retry, err := db.ClaimGenerationChunk(ctx, g.ResourceClass, "worker")
			check(err)
			closed := pipelinerefusal.Classified(errors.New(detail),
				pipelinerefusal.StageObservationPublication, pipelinerefusal.GenerationObservation,
				pipelinerefusal.ClassificationInvalid, pipelinerefusal.DimensionUnknown)
			check(db.FailGenerationChunk(ctx, *retry, store.DurableErrorText(closed)))
			reader := ProgressReader{DataDir: dir, Store: db, InventoryV2: true}
			progress, err := reader.Read(ctx, repo)
			check(err)
			if progress.State != "failed" || progress.Planning == nil || progress.Planning.State != "failed" ||
				progress.Planning.Refusal == nil || progress.Planning.Refusal.Classification != pipelinerefusal.ClassificationInvalid {
				t.Fatalf("missing terminal planning refusal: %+v", progress.Planning)
			}
			data, err := json.Marshal(progress)
			check(err)
			if bytes.Contains(data, []byte(detail)) {
				t.Fatal("worker detail escaped in progress")
			}
		})
	}
}
