//go:build postgresintegration

package store_test

import (
	"errors"
	"testing"

	"github.com/bmeddeb/phebs/internal/store"
)

func TestPostgresClaims(t *testing.T) {
	db := postgresFixture(t, "phebs_queue")()
	checkClaimJobConcurrent(t, db)
	ctx := t.Context()
	if _, err := db.ClaimJob(ctx, store.JobIndex, "idle"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("empty queue")
	}
	enqueue := func() store.Job {
		errs := make(chan error, 32)
		for i := range cap(errs) {
			go func() {
				_, err := db.EnqueuePending(ctx, store.JobIndex, "repo", i == 0)
				errs <- err
			}()
		}
		for range cap(errs) {
			if err := <-errs; err != nil {
				t.Fatal(err)
			}
		}
		pending, err := db.ListJobs(ctx, store.JobIndex, store.StatusPending)
		if err != nil || len(pending) != 1 || !pending[0].Force {
			t.Fatalf("pending=%v, error=%v", pending, err)
		}
		return pending[0]
	}
	first := enqueue()
	active, err := db.ClaimJob(ctx, store.JobIndex, "worker")
	if err != nil || active.ID != first.ID || active.LeaseToken == "" {
		t.Fatalf("claim: %v", err)
	}
	if err := db.SetJobStatus(ctx, *active, store.StatusRunning, ""); err != nil {
		t.Fatal(err)
	}
	next := enqueue()
	if next.ID == active.ID {
		t.Fatal("successor reused active row")
	}
	if _, err := db.EnqueuePending(ctx, store.JobSync, "repo", false); err != nil {
		t.Fatal(err)
	}
	if n, err := db.CancelPendingJobs(ctx, store.JobIndex, "repo"); n != 1 || err != nil {
		t.Fatalf("cancel=%d, %v", n, err)
	}
	if _, err := db.ClaimJob(ctx, store.JobIndex, "idle"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("canceled job claimable")
	}
	if j, err := db.ClaimJob(ctx, store.JobSync, "other"); err != nil || j.Force {
		t.Fatal("cross-kind conflict")
	}
	if err := db.SetJobStatus(ctx, *active, store.StatusDone, ""); err != nil {
		t.Fatal(err)
	}
	t.Log("100 unique claims, 5 workers, no pending jobs, one forced successor after each 32-way race")
}
