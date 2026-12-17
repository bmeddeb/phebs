package config

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func mustParseSnapshotConfig(t *testing.T, in string) *Config {
	t.Helper()
	cfg, err := Parse([]byte(in))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	return cfg
}

func TestSnapshotsTransitionPublishesMonotonicGenerations(t *testing.T) {
	s := NewSnapshots(mustParseSnapshotConfig(t, "{}"))
	first := s.Current()
	if first == nil || first.Generation != 1 {
		t.Fatalf("Current() = %+v, want generation 1", first)
	}
	for i := 0; i < 5; i++ {
		published, err := s.Transition(func(current *Snapshot) (*Config, error) {
			if current.Generation != first.Generation+uint64(i) {
				t.Fatalf("transition saw generation %d, want %d", current.Generation, first.Generation+uint64(i))
			}
			return mustParseSnapshotConfig(t, "{}"), nil
		})
		if err != nil {
			t.Fatalf("Transition() error = %v", err)
		}
		if published.Generation != first.Generation+uint64(i)+1 {
			t.Fatalf("Transition() generation = %d, want %d", published.Generation, first.Generation+uint64(i)+1)
		}
	}
	if got := s.Current().Generation; got != 6 {
		t.Fatalf("Current().Generation = %d, want 6", got)
	}
}

func TestSnapshotsTransitionFailureKeepsCurrent(t *testing.T) {
	s := NewSnapshots(mustParseSnapshotConfig(t, "{}"))
	before := s.Current()
	errBoom := errors.New("boom")
	if _, err := s.Transition(func(*Snapshot) (*Config, error) {
		return nil, errBoom
	}); !errors.Is(err, errBoom) {
		t.Fatalf("Transition() error = %v, want boom", err)
	}
	after := s.Current()
	if after != before {
		t.Fatalf("Current() changed after a failed transition: %+v -> %+v", before, after)
	}
	if _, err := s.Transition(func(*Snapshot) (*Config, error) {
		return nil, nil
	}); err == nil {
		t.Fatal("Transition() = nil error, want a refusal for a nil candidate")
	}
	if s.Current() != before {
		t.Fatal("a refused nil candidate changed the current snapshot")
	}
}

func TestSnapshotsAcquireRegistersReadersAndWaitIdle(t *testing.T) {
	s := NewSnapshots(mustParseSnapshotConfig(t, "{}"))
	snap, release := s.Acquire()
	if snap.Generation != 1 {
		t.Fatalf("Acquire() generation = %d, want 1", snap.Generation)
	}
	published, err := s.Transition(func(*Snapshot) (*Config, error) {
		return mustParseSnapshotConfig(t, "{}"), nil
	})
	if err != nil {
		t.Fatalf("Transition() error = %v", err)
	}

	waited := make(chan error, 1)
	go func() { waited <- s.WaitIdle(context.Background(), published.Generation) }()

	select {
	case err := <-waited:
		t.Fatalf("WaitIdle() returned %v while a reader still holds generation 1", err)
	case <-time.After(100 * time.Millisecond):
	}
	release()
	select {
	case err := <-waited:
		if err != nil {
			t.Fatalf("WaitIdle() error = %v, want nil after release", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WaitIdle() did not return after the last reader released")
	}
	// release is idempotent.
	release()
}

func TestSnapshotsWaitIdleRespectsContext(t *testing.T) {
	s := NewSnapshots(mustParseSnapshotConfig(t, "{}"))
	_, release := s.Acquire()
	defer release()
	if _, err := s.Transition(func(*Snapshot) (*Config, error) {
		return mustParseSnapshotConfig(t, "{}"), nil
	}); err != nil {
		t.Fatalf("Transition() error = %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := s.WaitIdle(ctx, 2); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitIdle() error = %v, want context.DeadlineExceeded", err)
	}
}

func TestSnapshotsWaitIdleIgnoresCurrentGenerationReaders(t *testing.T) {
	s := NewSnapshots(mustParseSnapshotConfig(t, "{}"))
	snap, release := s.Acquire()
	defer release()
	// A reader of the current generation is not in flight against an old one.
	if err := s.WaitIdle(context.Background(), snap.Generation); err != nil {
		t.Fatalf("WaitIdle(current) error = %v, want nil", err)
	}
}

func TestSnapshotsConcurrentTransitionsSerialize(t *testing.T) {
	s := NewSnapshots(mustParseSnapshotConfig(t, "{}"))
	const transitions = 50
	var inside atomic.Int64
	var maxInside atomic.Int64
	var wg sync.WaitGroup
	errs := make(chan error, transitions)
	for i := 0; i < transitions; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Transition(func(*Snapshot) (*Config, error) {
				depth := inside.Add(1)
				for {
					seen := maxInside.Load()
					if depth <= seen || maxInside.CompareAndSwap(seen, depth) {
						break
					}
				}
				time.Sleep(time.Millisecond)
				inside.Add(-1)
				return mustParseSnapshotConfig(t, "{}"), nil
			})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("Transition() error = %v", err)
		}
	}
	if got := maxInside.Load(); got != 1 {
		t.Fatalf("max concurrent transitions = %d, want 1", got)
	}
	if got := s.Current().Generation; got != transitions+1 {
		t.Fatalf("Current().Generation = %d, want %d", got, transitions+1)
	}
}

func TestSnapshotsAcquirePublishHammer(t *testing.T) {
	s := NewSnapshots(mustParseSnapshotConfig(t, "{}"))
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				snap, release := s.Acquire()
				if snap == nil || snap.Config == nil || snap.Generation == 0 {
					t.Errorf("Acquire() = %+v, want a coherent snapshot", snap)
					release()
					return
				}
				release()
			}
		}()
	}
	for i := 0; i < 20; i++ {
		if _, err := s.Transition(func(*Snapshot) (*Config, error) {
			return mustParseSnapshotConfig(t, "{}"), nil
		}); err != nil {
			t.Fatalf("Transition() error = %v", err)
		}
	}
	close(stop)
	wg.Wait()
	if err := s.WaitIdle(context.Background(), s.Current().Generation); err != nil {
		t.Fatalf("WaitIdle() error = %v, want nil after all readers released", err)
	}
}

func TestSnapshotsIsCurrentFencesByGeneration(t *testing.T) {
	s := NewSnapshots(mustParseSnapshotConfig(t, "{}"))
	snap, release := s.Acquire()
	defer release()
	if !s.IsCurrent(snap) {
		t.Fatal("IsCurrent() = false for the current snapshot")
	}
	published, err := s.Transition(func(*Snapshot) (*Config, error) {
		return mustParseSnapshotConfig(t, "{}"), nil
	})
	if err != nil {
		t.Fatalf("Transition() error = %v", err)
	}
	if s.IsCurrent(snap) {
		t.Fatal("IsCurrent() = true for a superseded snapshot")
	}
	if !s.IsCurrent(published) {
		t.Fatal("IsCurrent() = false for the just-published snapshot")
	}
	if s.IsCurrent(nil) {
		t.Fatal("IsCurrent(nil) = true")
	}
}
