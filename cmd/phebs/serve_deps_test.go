package main

import (
	"errors"
	"os/exec"
	"slices"
	"testing"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/recovery"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/storeaccounting"
)

// Discovery requires the full method set but must never read the store.
// Embedding a nil interface makes any unexpected call fail the test.
type discoveryStore struct{ serveStore }

func TestServeDepsRunDeferredContinuesAfterPanic(t *testing.T) {
	d := &serveDeps{}
	var order []int
	d.deferFunc(func(*error) { order = append(order, 1) })
	d.deferFunc(func(*error) { panic("cleanup failed") })
	d.deferFunc(func(*error) { order = append(order, 3) })

	panicked := false
	func() {
		defer func() { panicked = recover() != nil }()
		d.runDeferred(new(error))
	}()

	if !panicked {
		t.Fatal("cleanup panic was not propagated")
	}
	if want := []int{3, 1}; !slices.Equal(order, want) {
		t.Fatalf("cleanup order = %v, want %v", order, want)
	}
}

func TestServeStoreRequiresSelectedAccounting(t *testing.T) {
	s, err := openLocalServeStore(t.Context(), t.TempDir(), recovery.ConfigDigest(nil), true)
	if s != nil {
		_ = s.Close(t.Context())
		t.Fatal("bounded claims opened without an accounting owner")
	}
	if !errors.Is(err, storeaccounting.ErrConfig) {
		t.Fatalf("open = %v, want accounting refusal", err)
	}
}

func TestServeStoreDefaultLifecycle(t *testing.T) {
	if _, err := exec.LookPath("surreal"); err != nil {
		t.Skip("surreal binary not installed")
	}
	dir := t.TempDir()
	cfg := &config.Config{Server: config.Server{DataDir: dir}}
	d := &serveDeps{ctx: t.Context(), cfg: cfg, rawConfig: []byte("server: {}")}
	var runErr error
	func() {
		defer d.runDeferred(&runErr)
		if err := openServeStore(d); err != nil {
			t.Fatal(err)
		}
		runtime, err := store.ReadLocalRuntime(dir)
		if err != nil || runtime.ConfigSHA256 != recovery.ConfigDigest(d.rawConfig) {
			t.Fatalf("default backend did not bind the configuration: %v", err)
		}
		other := &serveDeps{ctx: t.Context(), cfg: cfg}
		if err := openServeStore(other); err == nil || other.st != nil {
			other.runDeferred(&runErr)
			t.Fatal("second owner must fail without exposing a store")
		}
	}()
	if runErr != nil {
		t.Fatal(runErr)
	}
	next := &serveDeps{ctx: t.Context(), cfg: cfg}
	if err := openServeStore(next); err != nil {
		t.Fatalf("reopen after shutdown: %v", err)
	}
	next.runDeferred(&runErr)
	if runErr != nil {
		t.Fatal(runErr)
	}
}
