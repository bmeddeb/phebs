//go:build postgresintegration

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
)

func TestOperatingQueue(t *testing.T) {
	if os.Getenv("PHEBS_CHECKPOINT_FIRST") == "" {
		t.Skip("use scripts/test-postgres.sh --measure-cost")
	}
	for _, backend := range []string{"surrealkv", "postgresql"} {
		t.Run(backend, func(t *testing.T) {
			ctx := t.Context()
			var db store.Store
			calls := func() (uint64, uint64) { return store.IntegrationQueries(), 0 }
			var pg *postgres.Store
			if backend == "postgresql" {
				pg = postgresFixture(t, "phebs_queue")()
				db = pg
				calls = postgres.IntegrationQueries
			} else {
				local, err := store.OpenLocal(ctx, t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := local.Close(context.Background()); err != nil {
						t.Error(err)
					}
				})
				db = local
			}
			const kind = store.JobIndex
			const count = 100
			const workers = 5
			type observation struct {
				ID      string `json:"-"`
				ClaimNS int64  `json:"claim_ns"`
				QueueNS int64  `json:"queue_ns"`
			}
			// Use application monotonic time on both ends. The server clock is
			// deliberately not subtracted from the client's clock.
			submitted := map[string]time.Time{}
			for i := range count {
				j, err := db.EnqueuePending(ctx, kind, fmt.Sprintf("fixture-%03d", i), false)
				if err != nil {
					t.Fatal(err)
				}
				submitted[j.ID] = time.Now()
			}
			results := make(chan observation, count+workers)
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := range workers {
				wg.Go(func() {
					who := fmt.Sprintf("worker-%d", i)
					<-start
					for {
						before := time.Now()
						j, err := db.ClaimJob(ctx, kind, who)
						claimed := time.Now()
						if errors.Is(err, store.ErrNotFound) {
							return
						}
						if err != nil {
							t.Error(err)
							return
						}
						began, ok := submitted[j.ID]
						if !ok || j.ClaimedBy != who {
							t.Error("unexpected claim")
							return
						}
						if err = db.SetJobStatus(ctx, *j, store.StatusRunning, ""); err != nil {
							t.Error(err)
							return
						}
						results <- observation{j.ID, claimed.Sub(before).Nanoseconds(), time.Since(began).Nanoseconds()}
						if err = db.SetJobStatus(ctx, *j, store.StatusDone, ""); err != nil {
							t.Error(err)
							return
						}
					}
				})
			}
			q, p := calls()
			drain := time.Now()
			close(start)
			wg.Wait()
			elapsed := time.Since(drain)
			end, pings := calls()
			close(results)
			var samples []observation
			for result := range results {
				if _, ok := submitted[result.ID]; !ok {
					t.Fatal("duplicate claim")
				}
				delete(submitted, result.ID)
				samples = append(samples, result)
			}
			if len(samples) != count || len(submitted) != 0 {
				t.Fatal("missing claim")
			}
			// Merge 32 simultaneous requests while a worker owns the original.
			_, err := db.EnqueuePending(ctx, kind, "hot", false)
			if err != nil {
				t.Fatal(err)
			}
			active, err := db.ClaimJob(ctx, kind, "worker")
			if err != nil {
				t.Fatal(err)
			}
			if err = db.SetJobStatus(ctx, *active, store.StatusRunning, ""); err != nil {
				t.Fatal(err)
			}
			barrier := make(chan struct{})
			var hot [32]int64
			for i := range hot {
				wg.Go(func() {
					<-barrier
					started := time.Now()
					_, err := db.EnqueuePending(ctx, kind, "hot", i == 0)
					hot[i] = time.Since(started).Nanoseconds()
					if err != nil {
						t.Error(err)
					}
				})
			}
			before, owner := calls()
			close(barrier)
			wg.Wait()
			after, checks := calls()
			if err = db.SetJobStatus(ctx, *active, store.StatusDone, ""); err != nil {
				t.Fatal(err)
			}
			next, err := db.ClaimJob(ctx, kind, "worker")
			if err != nil || !next.Force || next.ID == active.ID || next.Target != "hot" {
				t.Fatal("missing forced successor", err)
			}
			if _, err = db.ClaimJob(ctx, kind, "extra"); !errors.Is(err, store.ErrNotFound) {
				t.Fatal("duplicate successor", err)
			}
			if err = db.SetJobStatus(ctx, *next, store.StatusRunning, ""); err != nil {
				t.Fatal(err)
			}
			if err = db.SetJobStatus(ctx, *next, store.StatusDone, ""); err != nil {
				t.Fatal(err)
			}
			// One serial runner at a 250 ms cadence. Include periodic owner checks.
			idleQ, idleP := calls()
			_, _, ticks := postgres.IntegrationChecks()
			idleStart := time.Now()
			for i := range 12 {
				if _, err = db.ClaimJob(ctx, kind, "idle"); !errors.Is(err, store.ErrNotFound) {
					t.Fatal(err)
				}
				time.Sleep(time.Until(idleStart.Add(time.Duration(i+1) * 250 * time.Millisecond)))
			}
			finalQ, finalP := calls()
			out := map[string]any{"backend": backend, "workers": workers, "jobs": samples, "drain_ns": elapsed.Nanoseconds(), "attempts": end - q, "pings": pings - p, "contended_enqueue_ns": hot, "hot_attempts": after - before, "hot_pings": checks - owner, "idle_claims": 12, "idle_ns": time.Since(idleStart).Nanoseconds(), "idle_attempts": finalQ - idleQ, "idle_pings": finalP - idleP}
			if pg != nil {
				out["pool_connections_after_load"] = pg.IntegrationConnections()
				_, _, endTicks := postgres.IntegrationChecks()
				out["idle_periodic_pings"] = endTicks - ticks
			}
			data, err := json.Marshal(out)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("queue_json=%s", data)
		})
	}
}
