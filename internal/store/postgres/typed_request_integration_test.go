//go:build postgresintegration

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/readaccounting"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/typedindex"
)

type typedCoordinator interface {
	EnqueueTypedIndex(context.Context, string, []byte) (store.TypedIndexStatus, error)
	GetTypedIndexStatus(context.Context, string) (store.TypedIndexStatus, error)
	TypedIndexSchedule(context.Context, string) (store.GenerationScheduleSpec, error)
	CancelTypedIndex(context.Context, string, string) error
	EnqueueGenerationSchedule(context.Context, store.GenerationScheduleSpec) (*store.GenerationSchedule, error)
	GetGenerationSchedule(context.Context, string, string) (*store.GenerationSchedule, error)
	ExpandGenerationSchedule(context.Context, string, string, string) (*store.GenerationSchedule, error)
	ClaimGenerationChunk(context.Context, store.GenerationResourceClass, string) (*store.GenerationChunk, error)
	ReleaseGenerationChunk(context.Context, store.GenerationChunk, string) error
	FailGenerationChunk(context.Context, store.GenerationChunk, string) error
	RetryGenerationChunk(context.Context, store.GenerationChunk, string, time.Time) (*store.GenerationChunk, error)
	BeginTypedIndex(context.Context, store.GenerationChunk) (store.TypedIndexWork, error)
	FailTypedIndex(context.Context, store.GenerationChunk, typedindex.Refusal) error
	ClaimJob(context.Context, store.JobKind, string) (*store.Job, error)
	DeferJob(context.Context, store.Job, string, time.Duration) (time.Time, error)
	ListJobs(context.Context, store.JobKind, store.JobStatus) ([]store.Job, error)
}

func typedPlanInput(t *testing.T, source typedindex.Source, p typedindex.Profile, epoch uint64, universe, key string) []byte {
	t.Helper()
	raw, err := json.Marshal(typedindex.NewRequest(source, p, epoch, universe, key))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func checkTypedRequests(t *testing.T, db typedInstallation, open func() typedInstallation, p typedindex.Profile, source typedindex.Source, universe string) typedInstallation {
	t.Helper()
	repo := source.Repository
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	request := func(key string) []byte { return typedPlanInput(t, source, p, 1, universe, key) }
	for _, bad := range [][]byte{[]byte("{}"), make([]byte, typedindex.MaxRequestBytes+1), typedPlanInput(t, source, p, 2, universe, "wrong")} {
		if _, err := db.EnqueueTypedIndex(ctx, repo, bad); err == nil {
			t.Fatal("invalid request admitted")
		}
	}
	// Both stores support typed work here. A profile alone authorizes
	// no request, even if a caller supplies a well-formed schedule.
	if _, err := db.TypedIndexSchedule(ctx, repo); !errors.Is(err, typedindex.Canceled) {
		t.Fatalf("profile without request: %v", err)
	}
	if got, err := db.EnqueueGenerationSchedule(ctx, store.TypedIndexScheduleSpec(repo, universe)); got != nil || !errors.Is(err, typedindex.Canceled) {
		t.Fatalf("schedule without request: %v, %v", got, err)
	}
	if _, err := db.GetGenerationSchedule(ctx, repo, store.TypedIndexScheduleStage); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing request left work: %v", err)
	}
	first := request("first")
	initial, err := db.EnqueueTypedIndex(ctx, repo, first)
	must(err)
	same, err := db.EnqueueTypedIndex(ctx, repo, append([]byte(" \n"), first...))
	must(err)
	if initial.Desired == "" || same.Desired != initial.Desired {
		t.Fatal("replay changed desire")
	}
	old, err := db.TypedIndexSchedule(ctx, repo)
	must(err)
	pending, err := db.ClaimJob(ctx, store.JobTypedIndex, "coordinator")
	must(err)
	if pending == nil {
		t.Fatal("missing coordinator")
	}
	_, err = db.DeferJob(ctx, *pending, "backoff", time.Hour)
	must(err)
	second := request("second")
	current, err := db.EnqueueTypedIndex(ctx, repo, second)
	must(err)
	jobs, err := db.ListJobs(ctx, store.JobTypedIndex, store.StatusPending)
	must(err)
	if len(jobs) != 1 || jobs[0].Target != repo || jobs[0].ID != pending.ID || jobs[0].NotBefore == nil || !jobs[0].NotBefore.After(time.Now()) {
		t.Fatal("coalescing failed")
	}
	if _, err := db.EnqueueTypedIndex(ctx, repo, first); !errors.Is(err, typedindex.Stale) {
		t.Fatalf("revived old request: %v", err)
	}
	if got, err := db.EnqueueGenerationSchedule(ctx, old); got != nil || !errors.Is(err, store.ErrGenerationStale) || errors.Is(err, store.ErrGenerationUnsupportedStage) {
		t.Fatalf("old coordinator: %v, %v", got, err)
	}
	if _, err := db.GetGenerationSchedule(ctx, repo, old.Stage); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("old coordinator left work: %v", err)
	}
	must(db.Close(ctx))
	db = open()
	spec, err := db.TypedIndexSchedule(ctx, repo)
	must(err)
	if spec != store.TypedIndexScheduleSpec(repo, current.Desired) || spec.MaxAttempts != 3 || spec.RepositoryTokens != 1 {
		t.Fatal("restart lost scheduler policy")
	}
	other := spec
	other.MaxAttempts++
	if _, err := db.EnqueueGenerationSchedule(ctx, other); err == nil {
		t.Fatal("override retry policy")
	}
	_, err = db.EnqueueGenerationSchedule(ctx, spec)
	must(err)
	_, err = db.ExpandGenerationSchedule(ctx, repo, spec.Stage, spec.Generation)
	must(err)
	claim := func() store.GenerationChunk {
		t.Helper()
		c, err := db.ClaimGenerationChunk(ctx, store.GenerationResourceTypedIndex, "same-worker")
		must(err)
		if c == nil {
			t.Fatal("missing chunk")
		}
		return *c
	}
	c := claim()
	started, err := db.BeginTypedIndex(ctx, c)
	must(err)
	again, err := db.BeginTypedIndex(ctx, c)
	must(err)
	if started.Resume || started.AttemptDigest == "" || again.AttemptDigest != started.AttemptDigest || started.Stage != store.TypedPreflight || started.Parent.Digest() != current.Desired {
		t.Fatal("preflight replay mismatch")
	}
	must(db.ReleaseGenerationChunk(ctx, c, "restart"))
	c2 := claim()
	if c2.Identity != c.Identity || c2.LeaseToken == c.LeaseToken {
		t.Fatal("expected new lease for same chunk")
	}
	resumed, err := db.BeginTypedIndex(ctx, c2)
	must(err)
	if !resumed.Resume || resumed.AttemptDigest == started.AttemptDigest {
		t.Fatal("lease reused attempt")
	}
	if err := db.FailTypedIndex(ctx, c, typedindex.ExecutionFailed); !errors.Is(err, typedindex.Stale) {
		t.Fatalf("late worker: %v", err)
	}
	must(db.FailTypedIndex(ctx, c2, typedindex.ExecutionFailed))
	failed, err := db.GetTypedIndexStatus(ctx, repo)
	must(err)
	if failed.Reason != typedindex.ExecutionFailed || failed.States[0] != "failed" {
		t.Fatal("missing failed attempt")
	}
	must(db.Close(ctx))
	db = open()
	persisted, err := db.GetTypedIndexStatus(ctx, repo)
	must(err)
	if persisted != failed {
		t.Fatal("restart lost failed attempt status")
	}
	_, err = db.RetryGenerationChunk(ctx, c2, "retry", time.Now().Add(-time.Second))
	must(err)
	c3 := claim()
	retry, err := db.BeginTypedIndex(ctx, c3)
	must(err)
	if !retry.Resume || retry.AttemptDigest == resumed.AttemptDigest || c3.Attempt != 1 {
		t.Fatal("bad retry")
	}
	must(db.CancelTypedIndex(ctx, repo, current.Desired))
	if _, err := db.BeginTypedIndex(ctx, c3); !errors.Is(err, typedindex.Canceled) {
		t.Fatalf("canceled worker: %v", err)
	}
	if _, err := db.EnqueueTypedIndex(ctx, repo, second); !errors.Is(err, typedindex.Canceled) {
		t.Fatalf("revived canceled request: %v", err)
	}
	must(db.FailGenerationChunk(ctx, c3, "canceled"))
	next, err := db.EnqueueTypedIndex(ctx, repo, request("third"))
	must(err)
	if next.Canceled || next.Desired == current.Desired || next.Stage != "" {
		t.Fatal("new root inherited previous attempt")
	}
	before, err := db.TypedIndexSchedule(ctx, repo)
	must(err)
	_, err = db.EnqueueGenerationSchedule(ctx, before)
	must(err)
	_, err = db.ExpandGenerationSchedule(ctx, repo, before.Stage, before.Generation)
	must(err)
	late := claim()
	_, err = db.BeginTypedIndex(ctx, late)
	must(err)
	must(db.SetRepoIndexed(ctx, repo, strings.Repeat("d", 40), time.Now()))
	must(db.SetRepoIndexed(ctx, repo, source.Commit, time.Now()))
	if err := db.FailTypedIndex(ctx, late, typedindex.ExecutionFailed); !errors.Is(err, typedindex.Stale) {
		t.Fatalf("ABA source accepted: %v", err)
	}
	if _, err := db.EnqueueGenerationSchedule(ctx, before); err == nil {
		t.Fatal("stale source scheduled")
	}
	must(db.FailGenerationChunk(ctx, late, "stale"))
	fresh, err := db.GetTypedSource(ctx, repo)
	must(err)
	_, err = db.EnqueueTypedIndex(ctx, repo, typedPlanInput(t, fresh, p, 1, universe, "fourth"))
	must(err)
	spec, err = db.TypedIndexSchedule(ctx, repo)
	must(err)
	_, err = db.EnqueueGenerationSchedule(ctx, spec)
	must(err)
	_, err = db.ExpandGenerationSchedule(ctx, repo, spec.Stage, spec.Generation)
	must(err)
	last := claim()
	_, err = db.BeginTypedIndex(ctx, last)
	must(err)
	must(db.FailGenerationChunk(ctx, last, "terminal"))
	settled, err := db.EnqueueGenerationSchedule(ctx, spec)
	must(err)
	if settled.Status != store.GenerationScheduleSettled || settled.Failed != 1 {
		t.Fatal("coordinator reactivated terminal request")
	}
	if _, err := db.BeginTypedIndex(ctx, last); err == nil {
		t.Fatal("settled lease resumed")
	}
	return db
}

func checkTypedRootCapacity(t *testing.T, db *Store, p typedindex.Profile, source typedindex.Source, universe string) {
	ctx := t.Context()
	repo := source.Repository
	var retained int
	if err := db.pool.QueryRow(ctx, "SELECT count(*) FROM phebs.typed_index_request WHERE repo=$1", repo).Scan(&retained); err != nil {
		t.Fatal(err)
	}
	if retained != 5 {
		t.Fatalf("retained %d requests after recreation", retained)
	}
	input := func(n int) []byte { return typedPlanInput(t, source, p, 2, universe, fmt.Sprintf("bounded-%d", n)) }
	for n := retained; n < store.MaxTypedIndexRootsPerRepository-1; n++ {
		if _, err := db.EnqueueTypedIndex(ctx, repo, input(n)); err != nil {
			t.Fatal(err)
		}
	}
	type result struct {
		raw []byte
		err error
	}
	done := make(chan result, 2)
	for n := range 2 {
		raw := input(100 + n)
		go func() { _, err := db.EnqueueTypedIndex(ctx, repo, raw); done <- result{raw, err} }()
	}
	a, b := <-done, <-done
	if b.err == nil {
		a, b = b, a
	}
	if a.err != nil || !errors.Is(b.err, typedindex.Capacity) {
		t.Fatalf("capacity race: %v, %v", a.err, b.err)
	}
	if _, err := db.EnqueueTypedIndex(ctx, repo, a.raw); err != nil {
		t.Fatalf("replay at capacity: %v", err)
	}
}

func checkTypedAttemptCapacity(t *testing.T, db *Store, p typedindex.Profile, source typedindex.Source, universe string) {
	t.Helper()
	ctx := t.Context()
	repo := source.Repository
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	spec, err := db.TypedIndexSchedule(ctx, repo)
	must(err)
	_, err = db.EnqueueGenerationSchedule(ctx, spec)
	must(err)
	_, err = db.ExpandGenerationSchedule(ctx, repo, spec.Stage, spec.Generation)
	must(err)
	for n := range store.MaxTypedIndexAttemptsPerRoot {
		c, err := db.ClaimGenerationChunk(ctx, store.GenerationResourceTypedIndex, "preflight")
		must(err)
		_, err = db.BeginTypedIndex(ctx, *c)
		must(err)
		if n == store.MaxTypedIndexAttemptsPerRoot-1 {
			_, err = db.BeginTypedIndex(ctx, *c)
			must(err)
		}
		must(db.ReleaseGenerationChunk(ctx, *c, "retry"))
	}
	c, err := db.ClaimGenerationChunk(ctx, store.GenerationResourceTypedIndex, "preflight")
	must(err)
	if _, err := db.BeginTypedIndex(ctx, *c); !errors.Is(err, typedindex.Capacity) {
		t.Fatalf("attempt capacity: %v", err)
	}
	_, err = db.InstallTypedProfileExpectedSource(ctx, source, p, universe, 2)
	must(err)
	if _, err := db.BeginTypedIndex(ctx, *c); err == nil {
		t.Fatal("old profile resumed after reinstall")
	}
	if _, err := db.EnqueueGenerationSchedule(ctx, spec); err == nil {
		t.Fatal("old profile scheduled after reinstall")
	}
}

// Refuse the final intent write after the job and request inserts. Neither
// insert may survive, and resubmitting the same key must still succeed.
func checkTypedAdmissionRollback(t *testing.T, db *Store, repo string, raw []byte) {
	t.Helper()
	limited, ledger, err := readaccounting.Start(t.Context(), readaccounting.Counts{StoreReadAttempts: 3, StoreWriteAttempts: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.EnqueueTypedIndex(limited, repo, raw); !errors.Is(err, readaccounting.ErrLimit) {
		t.Fatalf("expected accounting refusal: %v", err)
	}
	counts, err := ledger.Finish()
	if !errors.Is(err, readaccounting.ErrLimit) || counts.StoreWriteAttempts != 3 {
		t.Fatalf("wrong failure point: %+v %v", counts, err)
	}
	jobs, err := db.ListJobs(t.Context(), store.JobTypedIndex, store.StatusPending)
	if err != nil || len(jobs) != 0 {
		t.Fatalf("pending job survived rollback or deletion: %v", err)
	}
	intent, err := db.GetTypedIndexIntent(t.Context(), repo)
	if err != nil || intent.Desired != "" {
		t.Fatalf("partial intent: %v", err)
	}
}
