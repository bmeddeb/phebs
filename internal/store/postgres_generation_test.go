//go:build postgresintegration

package store_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/generationscheduler"
	"github.com/bmeddeb/phebs/internal/readaccounting"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
)

type generationDB interface {
	UpsertRepo(context.Context, store.Repo) error
	DeleteRepo(context.Context, string) error
	store.GenerationSchedulerStore
	store.GenerationStaleLeaseTransitionReaper
	ReadGenerationScheduleSettlement(context.Context, store.GenerationScheduleSettlementRequest) (store.GenerationScheduleSettlement, error)
	GetGenerationScheduleFailure(context.Context, string, string, string) (*store.GenerationScheduleFailure, error)
	GetGenerationScheduleForArchiveTail(context.Context, string, string) (*store.GenerationSchedule, error)
	Close(context.Context) error
}

func generationFixture(t *testing.T, database string, run func(*testing.T, func() generationDB, func() uint64)) {
	t.Helper()
	for _, backend := range []string{"surrealkv", "postgresql"} {
		t.Run(backend, func(t *testing.T) {
			dir := t.TempDir()
			if backend == "postgresql" {
				pg := postgresFixture(t, database)
				run(t, func() generationDB { return pg() }, postgres.IntegrationRows)
				return
			}
			run(t, func() generationDB {
				db, err := store.OpenLocal(t.Context(), dir)
				requireGeneration(t, err)
				return db
			}, store.IntegrationRows)
		})
	}
}

func requireGeneration(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func scheduleSpec(repo string, n int) store.GenerationScheduleSpec {
	return store.GenerationScheduleSpec{Repository: "example.invalid/" + repo, Stage: "observe", Generation: fmt.Sprintf("sha256:%064x", n), ResourceClass: store.GenerationResourceCPU, TotalItems: 5, ChunkItems: 1, MaxAttempts: 2, RepositoryTokens: 1}
}

// Identical inputs, checks and caller-side row counters on both persisted engines.
func TestPostgresGenerationContract(t *testing.T) {
	generationFixture(t, "phebs_generation", func(t *testing.T, open func() generationDB, rows func() uint64) {
		ctx := t.Context()
		db := open()
		defer func() { requireGeneration(t, db.Close(context.Background())) }()
		before := rows()
		q, checks, idle := postgres.IntegrationChecks()
		started := time.Now()
		reset := func() {
			before = rows()
			q, checks, idle = postgres.IntegrationChecks()
			started = time.Now()
		}
		measure := func(name string, maxRows uint64) {
			t.Helper()
			after := rows()
			n := after - before
			t.Logf("%s returned_rows=%d", name, n)
			if n > maxRows {
				t.Fatalf("%s returned %d rows, max %d", name, n, maxRows)
			}
			if _, pg := db.(*postgres.Store); pg {
				sql, owner, background := postgres.IntegrationChecks()
				t.Logf("scheduler %s sql=%d owner=%d idle=%d duration=%s", name, sql-q, owner-checks, background-idle, time.Since(started))
			}
			reset()
		}
		spec := scheduleSpec("contract", 1)
		class := spec.ResourceClass
		g, err := db.EnqueueGenerationSchedule(ctx, spec)
		requireGeneration(t, err)
		measure("enqueue", 4)
		again, err := db.EnqueueGenerationSchedule(ctx, spec)
		requireGeneration(t, err)
		if again.Digest != g.Digest || again.Materialized != 0 {
			t.Fatal("duplicate schedule")
		}
		measure("duplicate", 3)
		page, err := db.ExpandGenerationSchedule(ctx, spec.Repository, spec.Stage, spec.Generation)
		requireGeneration(t, err)
		if page.Materialized != 5 || page.Pending != 5 {
			t.Fatal("incomplete page")
		}
		measure("expand", 3)
		claim := func(offset int64, attempt int) store.GenerationChunk {
			t.Helper()
			reset()
			c, err := db.ClaimGenerationChunk(ctx, class, "worker")
			requireGeneration(t, err)
			id, err := store.GenerationChunkIdentity(g.Digest, offset, attempt)
			requireGeneration(t, err)
			if c.Identity != id || c.Attempt != attempt || c.Offset != offset || c.Length != 1 || c.HeartbeatAt == nil || c.LeaseToken == "" || c.Status != store.GenerationChunkRunning {
				t.Fatalf("wrong claim at offset %d attempt %d", offset, attempt)
			}
			measure("claim", 3)
			return *c
		}
		first := claim(0, 0)
		requireGeneration(t, db.HeartbeatGenerationChunk(ctx, first))
		measure("heartbeat", 1)
		if _, err := db.ClaimGenerationChunk(ctx, class, "blocked"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("repository limit: %v", err)
		}
		measure("blocked", 2)
		requireGeneration(t, db.ReleaseGenerationChunk(ctx, first, "stop"))
		measure("release", 3)
		retry, err := db.RetryGenerationChunk(ctx, claim(1, 0), "transient", time.Now().Add(-time.Second))
		requireGeneration(t, err)
		if retry.Attempt != 1 || retry.Offset != 1 || retry.Priority != store.GenerationPriorityRetry {
			t.Fatal("retry successor")
		}
		measure("retry", 4)
		requireGeneration(t, db.FailGenerationChunk(ctx, claim(2, 0), "private fixture"))
		measure("fail", 3)
		deferred := claim(3, 0)
		requireGeneration(t, db.DeferGenerationChunk(ctx, deferred, "dependency", 2*time.Second))
		measure("defer", 3)
		requireGeneration(t, db.CompleteGenerationChunk(ctx, claim(4, 0)))
		measure("complete", 3)
		final := claim(1, 1)
		if final.ID != retry.ID {
			t.Fatal("retry identity changed")
		}
		if _, err := db.RetryGenerationChunk(ctx, final, "last refusal", time.Now()); !errors.Is(err, store.ErrGenerationExhausted) {
			t.Fatalf("exhaustion: %v", err)
		}
		measure("exhaust", 4)
		lost := claim(0, 0)
		if lost.Identity != first.Identity || lost.LeaseToken == first.LeaseToken {
			t.Fatal("release did not rotate lease")
		}
		if err := db.CompleteGenerationChunk(ctx, first); !errors.Is(err, store.ErrGenerationLeaseLost) {
			t.Fatalf("replaced worker completed: %v", err)
		}
		requireGeneration(t, db.Close(ctx))
		db = open()
		progress, err := db.GetGenerationSchedule(ctx, spec.Repository, spec.Stage)
		requireGeneration(t, err)
		if progress.Materialized != 6 || progress.Running != 1 || progress.Pending != 1 || progress.Succeeded != 1 || progress.Failed != 2 {
			t.Fatalf("progress after restart: %+v", progress)
		}
		// The SurrealDB cutoff is encoded at whole seconds. Cross the next
		// second before each stale observation, including after the renewal.
		observe := func(renew bool) {
			t.Helper()
			time.Sleep(1100 * time.Millisecond)
			hits, requeues := 0, 0
			reset()
			n, err := db.ReapStaleGenerationChunksObserved(ctx, class, time.Millisecond, func(ctx context.Context, tr store.GenerationStaleLeaseTransition) error {
				if tr.ChunkIdentity != lost.Identity {
					t.Fatal("wrong reap candidate")
				}
				switch tr.Point {
				case store.GenerationStaleLeaseTransitionHit:
					hits++
					if renew {
						return db.HeartbeatGenerationChunk(ctx, lost)
					}
				case store.GenerationStaleLeaseTransitionRequeued:
					requeues++
				}
				return nil
			})
			requireGeneration(t, err)
			if hits != 1 || requeues != n || renew && n != 0 || !renew && n != 1 {
				t.Fatalf("renew=%v hits=%d requeues=%d n=%d", renew, hits, requeues, n)
			}
			measure(fmt.Sprintf("reap renewal=%t", renew), 5)
		}
		observe(true)
		observe(false)
		restored := claim(0, 0)
		if restored.Priority != store.GenerationPriorityStale || restored.LeaseToken == lost.LeaseToken {
			t.Fatal("reclaimed lease")
		}
		if err := db.HeartbeatGenerationChunk(ctx, lost); !errors.Is(err, store.ErrGenerationLeaseLost) {
			t.Fatalf("old heartbeat: %v", err)
		}
		requireGeneration(t, db.CompleteGenerationChunk(ctx, restored))
		resumed := claim(3, 0)
		if resumed.ID != deferred.ID {
			t.Fatal("defer consumed attempt")
		}
		requireGeneration(t, db.CompleteGenerationChunk(ctx, resumed))
		reset()
		settled, err := db.GetGenerationScheduleForArchiveTail(ctx, spec.Repository, spec.Stage)
		requireGeneration(t, err)
		measure("current", 2)
		if settled.Status != store.GenerationScheduleSettled || settled.Generation != spec.Generation || settled.Digest != g.Digest || settled.TotalChunks != 5 || settled.Materialized != 6 || settled.Succeeded != 3 || settled.Failed != 2 || settled.Pending+settled.Running != 0 {
			t.Fatalf("terminal mismatch: %+v", settled)
		}
		request := store.GenerationScheduleSettlementRequest{Repository: spec.Repository, Stage: spec.Stage, Generation: spec.Generation, ResourceClass: class, ScheduleDigest: g.Digest}
		budget, ledger, err := readaccounting.Start(ctx, readaccounting.Counts{StoreReadAttempts: 1})
		requireGeneration(t, err)
		result, err := db.ReadGenerationScheduleSettlement(budget, request)
		if !errors.Is(err, store.ErrGenerationScheduleFailed) || result.Complete() {
			t.Fatalf("failure barrier: %v", err)
		}
		counts, err := ledger.Finish()
		requireGeneration(t, err)
		if counts.StoreReadAttempts != 1 {
			t.Fatal("settlement read cost")
		}
		measure("barrier", 1)
		refusal, err := db.GetGenerationScheduleFailure(ctx, spec.Repository, spec.Stage, g.Digest)
		requireGeneration(t, err)
		if refusal.Attempt != 1 || refusal.Refusal != nil {
			t.Fatal("failure projection")
		}
		measure("failure", 2)
		if _, err := db.EnqueueGenerationSchedule(ctx, spec); !errors.Is(err, store.ErrGenerationStale) {
			t.Fatal("reopened settled generation")
		}
		spec = scheduleSpec("contract", 2)
		_, err = db.EnqueueGenerationSchedule(ctx, spec)
		requireGeneration(t, err)
		_, err = db.ExpandNextGenerationSchedule(ctx, class)
		requireGeneration(t, err)
		old, err := db.ClaimGenerationChunk(ctx, class, "old")
		requireGeneration(t, err)
		replacement := scheduleSpec("contract", 3)
		_, err = db.EnqueueGenerationSchedule(ctx, replacement)
		requireGeneration(t, err)
		if _, err := db.EnqueueGenerationSchedule(ctx, spec); !errors.Is(err, store.ErrGenerationStale) {
			t.Fatal("resurrected superseded schedule")
		}
		if err := db.CompleteGenerationChunk(ctx, *old); !errors.Is(err, store.ErrGenerationStale) {
			t.Fatalf("superseded completion: %v", err)
		}
		current, err := db.GetGenerationSchedule(ctx, spec.Repository, spec.Stage)
		requireGeneration(t, err)
		if current.Generation != replacement.Generation || current.Succeeded+current.Running+current.Failed != 0 {
			t.Fatal("stale worker changed replacement")
		}
		// Leave 128 full pages of unclaimed chunks behind superseded schedules.
		// The exact lookup and next claim still return only the live generation.
		for i := range 128 {
			tail := scheduleSpec("contract", 4+i)
			tail.TotalItems = store.MaxGenerationFanoutPage
			_, err := db.EnqueueGenerationSchedule(ctx, tail)
			requireGeneration(t, err)
			_, err = db.ExpandGenerationSchedule(ctx, tail.Repository, tail.Stage, tail.Generation)
			requireGeneration(t, err)
		}
		live := scheduleSpec("contract", 132)
		_, err = db.EnqueueGenerationSchedule(ctx, live)
		requireGeneration(t, err)
		reset()
		point, err := db.GetGenerationScheduleForArchiveTail(ctx, live.Repository, live.Stage)
		requireGeneration(t, err)
		measure("archive current", 2)
		if point.Generation != live.Generation {
			t.Fatal("archived generation selected")
		}
		_, err = db.ExpandNextGenerationSchedule(ctx, class)
		requireGeneration(t, err)
		measure("archive expand next", 3)
		liveClaim, err := db.ClaimGenerationChunk(ctx, class, "live")
		requireGeneration(t, err)
		measure("archive claim", 3)
		if liveClaim.ScheduleDigest != point.Digest {
			t.Fatal("claimed an archived chunk")
		}
		requireGeneration(t, db.CompleteGenerationChunk(ctx, *liveClaim))
		measure("archive complete", 3)

	})
}

func TestPostgresGenerationDeleteRepo(t *testing.T) {
	generationFixture(t, "phebs_gen_delete", func(t *testing.T, open func() generationDB, _ func() uint64) {
		ctx := t.Context()
		db := open()
		defer func() { requireGeneration(t, db.Close(context.Background())) }()
		spec := scheduleSpec("delete", 1)
		spec.Stage = store.ServiceRelationshipV3ScheduleStage
		spec.ResourceClass = store.GenerationResourceMemory
		// Keep a token free so the running lease cannot mask a claimable sibling.
		spec.TotalItems = 2
		spec.RepositoryTokens = 2
		repo := store.Repo{Name: spec.Repository, CloneURL: "https://" + spec.Repository + ".git"}
		requireGeneration(t, db.UpsertRepo(ctx, repo))
		other := scheduleSpec("delete", 2)
		retained, err := db.EnqueueGenerationSchedule(ctx, other)
		requireGeneration(t, err)
		_, err = db.EnqueueGenerationSchedule(ctx, spec)
		requireGeneration(t, err)
		_, err = db.ExpandGenerationSchedule(ctx, spec.Repository, spec.Stage, spec.Generation)
		requireGeneration(t, err)
		lease, err := db.ClaimGenerationChunk(ctx, spec.ResourceClass, "original")
		requireGeneration(t, err)
		requireGeneration(t, db.DeleteRepo(ctx, spec.Repository))
		if _, err := db.ClaimGenerationChunk(ctx, spec.ResourceClass, "late"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("claim after repository deletion: %v", err)
		}
		if _, err := db.GetGenerationSchedule(ctx, spec.Repository, spec.Stage); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("deleted repository retained relationship schedule: %v", err)
		}
		current, err := db.GetGenerationSchedule(ctx, other.Repository, other.Stage)
		requireGeneration(t, err)
		if current.Digest != retained.Digest || current.Status != store.GenerationScheduleActive {
			t.Fatal("deletion retired an unrelated stage")
		}
		// Reusing the name cannot make the old lease authoritative. A one-token
		// replacement waits until cancellation returns the old repository token.
		requireGeneration(t, db.UpsertRepo(ctx, repo))
		spec.Generation = scheduleSpec("delete", 3).Generation
		spec.TotalItems = 1
		spec.RepositoryTokens = 1
		next, err := db.EnqueueGenerationSchedule(ctx, spec)
		requireGeneration(t, err)
		_, err = db.ExpandGenerationSchedule(ctx, spec.Repository, spec.Stage, spec.Generation)
		requireGeneration(t, err)
		if _, err := db.ClaimGenerationChunk(ctx, spec.ResourceClass, "early"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("deletion released a live token: %v", err)
		}
		if err := db.CompleteGenerationChunk(ctx, *lease); !errors.Is(err, store.ErrGenerationStale) {
			t.Fatalf("deleted repository lease completed: %v", err)
		}
		fresh, err := db.ClaimGenerationChunk(ctx, spec.ResourceClass, "replacement")
		requireGeneration(t, err)
		if fresh.ScheduleDigest != next.Digest {
			t.Fatal("claimed a pre-deletion chunk")
		}
		requireGeneration(t, db.CompleteGenerationChunk(ctx, *fresh))
		requireGeneration(t, db.DeleteRepo(ctx, spec.Repository))
		if _, err := db.GetGenerationSchedule(ctx, spec.Repository, spec.Stage); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("retained settled pointer after deletion: %v", err)
		}
	})
}

func TestPostgresGenerationRunner(t *testing.T) {
	generationFixture(t, "phebs_gen_runner", func(t *testing.T, open func() generationDB, _ func() uint64) {
		db := open()
		defer func() { requireGeneration(t, db.Close(context.Background())) }()
		cpu, io := store.GenerationResourceCPU, store.GenerationResourceIO
		specs := []store.GenerationScheduleSpec{scheduleSpec("a", 1), scheduleSpec("a", 2), scheduleSpec("b", 3), scheduleSpec("c", 4)}
		specs[0].TotalItems = 129
		specs[0].ChunkItems = 2
		specs[1].Stage = "another"
		specs[3].ResourceClass = io
		for _, spec := range specs {
			_, err := db.EnqueueGenerationSchedule(t.Context(), spec)
			requireGeneration(t, err)
		}
		a := specs[0]
		page, err := db.ExpandGenerationSchedule(t.Context(), a.Repository, a.Stage, a.Generation)
		requireGeneration(t, err)
		if page.Materialized != 64 || page.NextOffset != 128 {
			t.Fatal("first page bound")
		}
		requireGeneration(t, db.Close(t.Context()))
		db = open()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		var mu sync.Mutex
		seen := map[string]bool{}
		active := map[string]int{}
		peaks := map[string]int{}
		ready := make(chan struct{})
		handle := func(ctx context.Context, c store.GenerationChunk, b generationscheduler.Budget) error {
			mu.Lock()
			keys := []string{"total", string(c.ResourceClass), c.Repository}
			for _, k := range keys {
				active[k]++
				peaks[k] = max(peaks[k], active[k])
			}
			if seen[c.Identity] || c.Attempt != 0 || b.MaxDescriptors != 1 || b.MaxMemoryBytes != 1024 {
				t.Error("duplicate attempt or incorrect budget")
			}
			seen[c.Identity] = true
			if c.Generation == a.Generation && c.Offset == 128 && c.Length != 1 {
				t.Error("wrong last chunk size")
			}
			if active["total"] == 3 {
				select {
				case <-ready:
				default:
					close(ready)
				}
			}
			mu.Unlock()
			select {
			case <-ctx.Done():
			case <-ready:
			}
			mu.Lock()
			for _, k := range keys {
				active[k]--
			}
			mu.Unlock()
			return ctx.Err()
		}
		class := func(n int) generationscheduler.Class {
			return generationscheduler.Class{Concurrency: n, Budget: generationscheduler.Budget{MaxDescriptors: 1, MaxMemoryBytes: 1024}, Handle: handle}
		}
		runner := generationscheduler.Scheduler{Store: db, Classes: map[store.GenerationResourceClass]generationscheduler.Class{cpu: class(2), io: class(1)},
			MaxConcurrency: 3, MaxMemoryBytes: 3072, MaxDescriptors: 3, PollEvery: 20 * time.Millisecond, Report: func(err error) {
				if ctx.Err() == nil {
					t.Error(err)
				}
			}}
		done := make(chan error, 1)
		go func() { done <- runner.Run(ctx) }()
		defer func() { cancel(); requireGeneration(t, <-done) }()
		for _, spec := range specs {
			for {
				g, err := db.GetGenerationSchedule(ctx, spec.Repository, spec.Stage)
				requireGeneration(t, err)
				if g.Status == store.GenerationScheduleSettled {
					if g.Generation != spec.Generation || g.Failed != 0 || g.Materialized != g.TotalChunks || g.Succeeded != g.TotalChunks {
						t.Fatalf("unexpected settlement: %+v", g)
					}
					break
				}
				time.Sleep(30 * time.Millisecond)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		t.Logf("unique=%d peak=%v", len(seen), peaks)
		if len(seen) != 80 || peaks["total"] != 3 || peaks["cpu"] != 2 || peaks["io"] != 1 {
			t.Fatal("process or class admission")
		}
		for _, spec := range specs {
			if peaks[spec.Repository] != 1 {
				t.Fatal("repository token exceeded")
			}
		}
	})
}
