//go:build postgresintegration

package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
)

func TestPostgresQueueContracts(t *testing.T) {
	for _, tc := range []struct {
		name  string
		check func(*testing.T, contractStore)
	}{
		{"jobs", checkJobLifecycle}, {"retry", checkEnqueuePendingCollapsesConcurrentSuccessorsAndUpgradesForce},
		{"stale", checkLeaseFencesReapedWorker}, {"wake", checkEnqueuePendingWakesBackedOffJobForFreshEvent},
		{"status", checkRepoStatusesAndOrphans}, {"enum", checkJobStatusEnumEnforced},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.check(t, postgresFixture(t, "phebs_"+tc.name)()) })
	}
}

func TestPostgresWorkerRecovery(t *testing.T) {
	ctx := t.Context()
	open := postgresFixture(t, "phebs_recovery")
	db := open()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	enqueue := func(name string) {
		t.Helper()
		_, err := db.EnqueuePending(ctx, store.JobIndex, name, false)
		must(err)
	}
	claim := func(name string) *store.Job {
		t.Helper()
		j, err := db.ClaimJob(ctx, store.JobIndex, "worker")
		must(err)
		if j.Target != name {
			t.Fatalf("claim %s want %s", j.Target, name)
		}
		must(db.SetJobStatus(ctx, *j, store.StatusRunning, ""))
		return j
	}
	const name = "example.org/recovery"
	must(db.UpsertRepo(ctx, store.Repo{Name: name, CloneURL: "url"}))
	enqueue(name)
	old := claim(name)
	delayed, err := db.IndexJobContext(ctx, *old)
	must(err)
	must(db.HeartbeatJob(ctx, *old))
	if n, err := db.ReapStale(ctx, store.JobIndex, time.Hour, 3); err != nil || n != 0 {
		t.Fatal("fresh heartbeat reaped")
	}
	must(db.Close(ctx))
	db = open()
	if n, err := db.ReapStale(ctx, store.JobIndex, -time.Second, 3); err != nil || n != 1 {
		t.Fatal("stale worker stranded")
	}
	current := claim(name)
	if current.Attempts != 1 {
		t.Fatal("recovery attempt count")
	}
	t.Logf("reclaimed attempts=%d", current.Attempts)
	for action, fn := range map[string]func() error{
		"publish":   func() error { return db.SetRepoIndexed(delayed, name, "stale", time.Now()) },
		"heartbeat": func() error { return db.HeartbeatJob(ctx, *old) },
		"release":   func() error { return db.ReleaseJob(ctx, *old, "shutdown") },
		"retry":     func() error { return db.RequeueJob(ctx, *old, "retry", time.Now()) },
		"defer":     func() error { _, err := db.DeferJob(ctx, *old, "wait", time.Second); return err },
		"complete":  func() error { return db.SetJobStatus(ctx, *old, store.StatusDone, "") },
		"successor": func() error { _, err := db.EnsureJobSuccessor(ctx, *old, true); return err },
		"failure":   func() error { return db.FailJobWithSuccessor(ctx, *old, "failed") },
	} {
		if err := fn(); !errors.Is(err, store.ErrLeaseLost) {
			t.Fatalf("%s accepted obsolete token: %v", action, err)
		}
	}
	must(db.ReleaseJob(ctx, *current, "shutdown"))
	current = claim(name)
	if current.Attempts != 1 {
		t.Fatal("shutdown charged an attempt")
	}
	enqueue("sibling")
	gate, err := db.DeferJob(ctx, *current, "blocked", time.Hour)
	must(err)
	sibling := claim("sibling")
	must(db.SetJobStatus(ctx, *sibling, store.StatusDone, ""))
	jobs, err := db.ListJobs(ctx, store.JobIndex, store.StatusPending)
	must(err)
	if len(jobs) != 1 || jobs[0].NotBefore == nil || !jobs[0].NotBefore.Equal(gate) || jobs[0].Attempts != 1 {
		t.Fatal("deferral changed budget or gate")
	}
	enqueue(name)
	current = claim(name)
	successor, err := db.EnsureJobSuccessor(ctx, *current, true)
	must(err)
	replay, err := db.EnsureJobSuccessor(ctx, *current, true)
	must(err)
	if successor.ID != replay.ID {
		t.Fatal("duplicate recovery job")
	}
	must(db.FailJobWithSuccessor(ctx, *current, "failed"))
	failed, err := db.ListJobs(ctx, store.JobIndex, store.StatusFailed)
	must(err)
	if len(failed) != 1 || failed[0].ID != successor.ID || failed[0].Attempts != 2 {
		t.Fatalf("recovery provenance: %+v", failed)
	}
	if _, err := db.ClaimJob(ctx, store.JobIndex, "idle"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("unexpected pending work")
	}
	t.Log("shutdown and deferral retained attempt 1, final successor failed at attempt 2, queue empty")
}

func TestPostgresLeaseCannotPublishAfterRecreate(t *testing.T) {
	db := postgresFixture(t, "phebs_lease")()
	ctx := t.Context()
	r := store.Repo{Name: "example.org/replaced", CloneURL: "url"}
	if err := db.UpsertRepo(ctx, r); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateJob(ctx, store.JobIndex, r.Name); err != nil {
		t.Fatal(err)
	}
	j, err := db.ClaimJob(ctx, store.JobIndex, "worker")
	if err != nil {
		t.Fatal(err)
	}
	if err = db.SetJobStatus(ctx, *j, store.StatusRunning, ""); err != nil {
		t.Fatal(err)
	}
	worker, err := db.IndexJobContext(ctx, *j)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.DeleteRepo(ctx, r.Name); err != nil {
		t.Fatal(err)
	}
	if err = db.UpsertRepo(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err = db.SetRepoIndexed(worker, r.Name, "late", time.Now()); !errors.Is(err, store.ErrLeaseLost) {
		t.Fatalf("late write: %v", err)
	}
}
