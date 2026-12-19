//go:build postgresintegration

package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
)

// Use a context-local application clock. No host setting or server clock
// changes, and the real database still decides when its own leases expire.
func TestPostgresClockSkew(t *testing.T) {
	db, admin := retentionAdmin(t, "phebs_skew")
	for _, offset := range []time.Duration{-2 * time.Minute, 2 * time.Minute} {
		t.Run(offset.String(), func(t *testing.T) {
			base := t.Context()
			ctx := context.WithValue(base, clockOffset{}, offset)
			later := context.WithValue(base, clockOffset{}, offset+time.Minute)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			var server time.Time
			must(admin.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&server))
			t.Logf("application minus database ms=%d", queueNow(ctx).Sub(server).Milliseconds())
			const kind = store.JobIndex
			_, err := db.EnqueuePending(ctx, kind, "clock", false)
			must(err)
			claim := func(ctx context.Context) *store.Job {
				t.Helper()
				j, err := db.ClaimJob(ctx, kind, "clock")
				must(err)
				must(db.SetJobStatus(ctx, *j, store.StatusRunning, ""))
				return j
			}
			j := claim(ctx)
			must(db.HeartbeatJob(ctx, *j))
			n, err := db.ReapStale(ctx, kind, 30*time.Second, 5)
			must(err)
			if n != 0 {
				t.Fatal("live job reaped")
			}
			n, err = db.ReapStale(later, kind, 30*time.Second, 5)
			must(err)
			if n != 1 {
				t.Fatal("stale job not reclaimed")
			}
			j = claim(later)
			must(db.RequeueJob(later, *j, "retry", queueNow(later).Add(30*time.Second)))
			if _, err := db.ClaimJob(later, kind, "early"); !errors.Is(err, store.ErrNotFound) {
				t.Fatal("absolute job gate ignored")
			}
			after := context.WithValue(base, clockOffset{}, offset+2*time.Minute)
			j = claim(after)
			_, err = db.DeferJob(after, *j, "relative", 30*time.Second)
			must(err)
			if _, err := db.ClaimJob(after, kind, "early"); !errors.Is(err, store.ErrNotFound) {
				t.Fatal("relative job gate ignored")
			}
			last := context.WithValue(base, clockOffset{}, offset+3*time.Minute)
			j = claim(last)
			must(db.SetJobStatus(last, *j, store.StatusDone, ""))

			cpu := store.GenerationResourceCPU
			spec := store.GenerationScheduleSpec{Repository: fmt.Sprintf("repo-%d", offset.Milliseconds()), Stage: "test", Generation: "sha256:" + strings.Repeat("b", 64), ResourceClass: cpu, TotalItems: 1, ChunkItems: 1, MaxAttempts: 3, RepositoryTokens: 1}
			_, err = db.EnqueueGenerationSchedule(ctx, spec)
			must(err)
			_, err = db.ExpandGenerationSchedule(ctx, spec.Repository, spec.Stage, spec.Generation)
			must(err)
			chunk := func(ctx context.Context) *store.GenerationChunk {
				t.Helper()
				c, err := db.ClaimGenerationChunk(ctx, cpu, "clock")
				must(err)
				return c
			}
			c := chunk(ctx)
			must(db.HeartbeatGenerationChunk(ctx, *c))
			n, err = db.ReapStaleGenerationChunks(ctx, cpu, 30*time.Second)
			must(err)
			if n != 0 {
				t.Fatal("fresh chunk reaped")
			}
			_, err = admin.Exec(ctx, "UPDATE phebs.generation_chunk SET heartbeat_at=clock_timestamp()-interval '1 minute' WHERE id=$1", c.ID)
			must(err)
			n, err = db.ReapStaleGenerationChunks(ctx, cpu, 30*time.Second)
			must(err)
			if n != 1 {
				t.Fatal("stale chunk missed")
			}
			c = chunk(ctx)
			retry, err := db.RetryGenerationChunk(ctx, *c, "absolute", queueNow(ctx).Add(30*time.Second))
			must(err)
			if _, err := db.ClaimGenerationChunk(ctx, cpu, "early"); !errors.Is(err, store.ErrNotFound) {
				t.Fatal("generation retry admitted before application deadline", err)
			}
			c = chunk(later)
			if c.ID != retry.ID {
				t.Fatal("different retry claimed")
			}
			must(db.DeferGenerationChunk(later, *c, "relative", 30*time.Second))
			if _, err := db.ClaimGenerationChunk(later, cpu, "early"); !errors.Is(err, store.ErrNotFound) {
				t.Fatal("deferred retry woke early")
			}
			var delay float64
			must(admin.QueryRow(ctx, "SELECT extract(epoch from not_before-clock_timestamp())::float8 FROM phebs.generation_chunk WHERE id=$1", c.ID).Scan(&delay))
			if delay <= 0 || delay > 30.001 {
				t.Fatalf("server relative deferral %f", delay)
			}
			_, err = admin.Exec(ctx, "UPDATE phebs.generation_chunk SET not_before=clock_timestamp()-interval '1 second' WHERE id=$1", c.ID)
			must(err)
			c = chunk(ctx)
			must(db.CompleteGenerationChunk(ctx, *c))
			t.Logf("job and generation retry, deferral, lease ages passed, database relative gate %.3fs", delay)
		})
	}
}
