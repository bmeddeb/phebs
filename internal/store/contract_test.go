package store_test

import (
	"context"
	"errors"
	"os/exec"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
)

// Keep diagnostics used by the tests out of the worker-facing Store interface.
type contractStore interface {
	store.Store
	ListJobs(context.Context, store.JobKind, store.JobStatus) ([]store.Job, error)
}

// A new fixture owns isolated storage. Opening it again after Close must
// reuse that storage. The factory owns cleanup of resources beyond Close.
type contractOpen func(context.Context) (contractStore, error)

func forEachStore(t *testing.T, test func(*testing.T, contractOpen)) {
	t.Helper()
	t.Run("surrealkv", func(t *testing.T) {
		if _, err := exec.LookPath("surreal"); err != nil {
			t.Skip("surreal binary not installed")
		}
		dir := t.TempDir()
		test(t, func(ctx context.Context) (contractStore, error) {
			s, err := store.OpenLocal(ctx, dir)
			if err != nil {
				return nil, err
			}
			return s, nil
		})
	})
}

func withContractStore(t *testing.T, open contractOpen, check func(*testing.T, contractStore)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s, err := open(ctx)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() {
		if err := s.Close(context.Background()); err != nil {
			t.Errorf("close store: %v", err)
		}
	}()
	check(t, s)
}

func runStoreContract(t *testing.T, check func(*testing.T, contractStore)) {
	t.Helper()
	forEachStore(t, func(t *testing.T, open contractOpen) {
		withContractStore(t, open, check)
	})
}

func TestStoreReopenAfterCancelledOpen(t *testing.T) {
	forEachStore(t, func(t *testing.T, open contractOpen) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		s, err := open(ctx)
		if s != nil {
			_ = s.Close(context.Background())
			t.Fatal("cancelled open returned a store")
		}
		if err == nil {
			t.Fatal("cancelled open succeeded")
		}

		const name = "example.org/contract"
		// Each call closes its store before the next open, even on failure.
		withContractStore(t, open, func(t *testing.T, s contractStore) {
			if _, err := s.GetRepo(t.Context(), name); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("initial lookup = %v, want ErrNotFound", err)
			}
			if err := s.UpsertRepo(t.Context(), store.Repo{Name: name, CloneURL: "https://example.org/contract.git"}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.EnqueuePending(t.Context(), store.JobIndex, name, true); err != nil {
				t.Fatal(err)
			}
		})
		withContractStore(t, open, func(t *testing.T, s contractStore) {
			if r, err := s.GetRepo(t.Context(), name); err != nil || r == nil || r.Name != name {
				t.Fatalf("reopened repo = %+v, %v", r, err)
			}
			j, err := s.ClaimJob(t.Context(), store.JobIndex, "after-restart")
			if err != nil || j == nil || !j.Force || j.Target != name {
				t.Fatalf("reopened job = %+v, %v", j, err)
			}
		})
	})
}
