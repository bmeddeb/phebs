package config

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// emptyConfig returns a freshly parsed empty configuration for a reload
// candidate. Callbacks that run in spawned goroutines use it directly so a
// failure routes through the error channel instead of t.Fatalf.
func emptyConfig() (*Config, error) {
	return Parse([]byte("{}"))
}

func mustEmptyConfig(t *testing.T) *Config {
	t.Helper()
	cfg, err := emptyConfig()
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	return cfg
}

// publishSnapshot runs one complete reload that publishes an empty
// configuration and returns the published snapshot.
func publishSnapshot(t *testing.T, s *Snapshots) *Snapshot {
	t.Helper()
	reload := s.BeginReload()
	defer reload.End()
	snap, err := reload.Publish(mustEmptyConfig(t))
	if err != nil {
		t.Fatalf("Publish() error = %v", err)
	}
	return snap
}

func TestSnapshotsPublishesMonotonicGenerations(t *testing.T) {
	s := NewSnapshots(mustEmptyConfig(t))
	if got := s.Current().Generation; got != 1 {
		t.Fatalf("Current().Generation = %d, want 1", got)
	}
	for i := 0; i < 5; i++ {
		reload := s.BeginReload()
		if got, want := reload.Current().Generation, uint64(i+1); got != want {
			reload.End()
			t.Fatalf("reload Current().Generation = %d, want %d", got, want)
		}
		published, err := reload.Publish(mustEmptyConfig(t))
		reload.End()
		if err != nil {
			t.Fatalf("Publish() error = %v", err)
		}
		if got, want := published.Generation, uint64(i+2); got != want {
			t.Fatalf("Publish() generation = %d, want %d", got, want)
		}
	}
	if got := s.Current().Generation; got != 6 {
		t.Fatalf("Current().Generation = %d, want 6", got)
	}
}

func TestReloadPublishRefusesNilAndSecondPublish(t *testing.T) {
	s := NewSnapshots(mustEmptyConfig(t))
	before := s.Current()
	reload := s.BeginReload()
	defer reload.End()
	if _, err := reload.Publish(nil); err == nil {
		t.Fatal("Publish(nil) = nil error, want a refusal")
	}
	if s.Current() != before {
		t.Fatal("a refused nil candidate changed the current generation")
	}
	if _, err := reload.Publish(mustEmptyConfig(t)); err != nil {
		t.Fatalf("Publish() error = %v", err)
	}
	if _, err := reload.Publish(mustEmptyConfig(t)); err == nil {
		t.Fatal("second Publish() = nil error, want a refusal")
	}
	if got := s.Current().Generation; got != 2 {
		t.Fatalf("Current().Generation = %d, want 2 after exactly one publish", got)
	}
}

// TestReloadWaitIdleIsNotOvertaken is the review regression: while one reload
// is publishing, waiting for older readers, and reconciling, a second reload
// must not be able to publish. The serialization boundary covers the whole
// reload, not just the publication moment.
func TestReloadWaitIdleIsNotOvertaken(t *testing.T) {
	s := NewSnapshots(mustEmptyConfig(t))
	oldGen, releaseOld := s.Acquire()
	if oldGen.Generation != 1 {
		t.Fatalf("old reader generation = %d, want 1", oldGen.Generation)
	}

	first := s.BeginReload()
	published, err := first.Publish(mustEmptyConfig(t))
	if err != nil {
		t.Fatalf("Publish() error = %v", err)
	}
	// Readers that enter after publication observe the new generation, so the
	// wait can only be satisfied by the pre-existing reader releasing.
	if snap, release := s.Acquire(); snap.Generation != published.Generation {
		releaseOld()
		release()
		first.End()
		t.Fatalf("post-publish Acquire() generation = %d, want %d", snap.Generation, published.Generation)
	} else {
		release()
	}

	waited := make(chan error, 1)
	go func() { waited <- first.WaitIdle(context.Background()) }()

	secondStarted := make(chan struct{})
	secondDone := make(chan error, 1)
	go func() {
		second := s.BeginReload()
		close(secondStarted)
		_, publishErr := second.Publish(mustEmptyConfig(t))
		second.End()
		secondDone <- publishErr
	}()

	select {
	case <-secondStarted:
		releaseOld()
		first.End()
		t.Fatal("a second reload started while the first was still waiting for older readers")
	case err := <-waited:
		_ = err
		releaseOld()
		first.End()
		t.Fatal("WaitIdle() returned before the older reader released")
	case <-time.After(100 * time.Millisecond):
	}
	releaseOld()
	if err := <-waited; err != nil {
		t.Fatalf("WaitIdle() error = %v, want nil after release", err)
	}
	select {
	case <-secondStarted:
		t.Fatal("a second reload started before the first reload ended")
	case <-time.After(50 * time.Millisecond):
	}
	first.End()
	select {
	case err := <-secondDone:
		if err != nil {
			t.Fatalf("second reload Publish() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the second reload never proceeded after the first ended")
	}
	if got := s.Current().Generation; got != 3 {
		t.Fatalf("Current().Generation = %d, want 3 (two reloads published)", got)
	}
}

func TestSnapshotsAcquireRegistersReadersAndWaitIdle(t *testing.T) {
	s := NewSnapshots(mustEmptyConfig(t))
	snap, release := s.Acquire()
	if snap.Generation != 1 {
		t.Fatalf("Acquire() generation = %d, want 1", snap.Generation)
	}
	reload := s.BeginReload()
	published, err := reload.Publish(mustEmptyConfig(t))
	reload.End()
	if err != nil {
		t.Fatalf("Publish() error = %v", err)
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

func TestReloadWaitIdleRespectsContext(t *testing.T) {
	s := NewSnapshots(mustEmptyConfig(t))
	_, release := s.Acquire()
	defer release()
	reload := s.BeginReload()
	if _, err := reload.Publish(mustEmptyConfig(t)); err != nil {
		t.Fatalf("Publish() error = %v", err)
	}
	defer reload.End()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := reload.WaitIdle(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitIdle() error = %v, want context.DeadlineExceeded", err)
	}
	// Post-publication failure: the new generation stays visible.
	if got := s.Current().Generation; got != 2 {
		t.Fatalf("Current().Generation = %d, want the published 2 despite the wait failure", got)
	}
}

func TestReloadWaitIdleRequiresPublication(t *testing.T) {
	s := NewSnapshots(mustEmptyConfig(t))
	reload := s.BeginReload()
	defer reload.End()
	if err := reload.WaitIdle(context.Background()); err == nil {
		t.Fatal("WaitIdle() before Publish() = nil error, want a refusal")
	}
}

func TestSnapshotsWaitIdleIgnoresCurrentGenerationReaders(t *testing.T) {
	s := NewSnapshots(mustEmptyConfig(t))
	snap, release := s.Acquire()
	defer release()
	// A reader of the current generation is not in flight against an old one.
	if err := s.WaitIdle(context.Background(), snap.Generation); err != nil {
		t.Fatalf("WaitIdle(current) error = %v, want nil", err)
	}
}

func TestSnapshotsConcurrentReloadsSerialize(t *testing.T) {
	s := NewSnapshots(mustEmptyConfig(t))
	const reloads = 50
	var inside atomic.Int64
	var maxInside atomic.Int64
	var wg sync.WaitGroup
	errs := make(chan error, reloads)
	for i := 0; i < reloads; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			reload := s.BeginReload()
			depth := inside.Add(1)
			for {
				seen := maxInside.Load()
				if depth <= seen || maxInside.CompareAndSwap(seen, depth) {
					break
				}
			}
			time.Sleep(time.Millisecond)
			inside.Add(-1)
			candidate, parseErr := emptyConfig()
			if parseErr != nil {
				reload.End()
				errs <- parseErr
				return
			}
			_, err := reload.Publish(candidate)
			reload.End()
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("reload error = %v", err)
		}
	}
	if got := maxInside.Load(); got != 1 {
		t.Fatalf("max concurrent reloads = %d, want 1", got)
	}
	if got := s.Current().Generation; got != reloads+1 {
		t.Fatalf("Current().Generation = %d, want %d", got, reloads+1)
	}
}

func TestSnapshotsAcquireReloadHammer(t *testing.T) {
	s := NewSnapshots(mustEmptyConfig(t))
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
		publishSnapshot(t, s)
	}
	close(stop)
	wg.Wait()
	if err := s.WaitIdle(context.Background(), s.Current().Generation); err != nil {
		t.Fatalf("WaitIdle() error = %v, want nil after all readers released", err)
	}
}

func TestSnapshotsIsCurrentFencesByGeneration(t *testing.T) {
	s := NewSnapshots(mustEmptyConfig(t))
	snap, release := s.Acquire()
	defer release()
	if !s.IsCurrent(snap) {
		t.Fatal("IsCurrent() = false for the current snapshot")
	}
	published := publishSnapshot(t, s)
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

// TestSnapshotsNewReadersDoNotBlockWaitIdle pins the steady-state boundary: a
// WaitIdle for generation N must not be starved by readers that keep entering
// the current (N) generation, only by readers of older ones.
func TestSnapshotsNewReadersDoNotBlockWaitIdle(t *testing.T) {
	s := NewSnapshots(mustEmptyConfig(t))
	_, releaseOld := s.Acquire()

	reload := s.BeginReload()
	published, err := reload.Publish(mustEmptyConfig(t))
	if err != nil {
		reload.End()
		t.Fatal(err)
	}
	reload.End()

	stop := make(chan struct{})
	var readers sync.WaitGroup
	for i := 0; i < 3; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				_, release := s.Acquire()
				release()
			}
		}()
	}
	waited := make(chan error, 1)
	go func() { waited <- s.WaitIdle(context.Background(), published.Generation) }()
	select {
	case err := <-waited:
		close(stop)
		readers.Wait()
		releaseOld()
		t.Fatalf("WaitIdle() returned %v while an older reader was still registered", err)
	case <-time.After(50 * time.Millisecond):
	}
	releaseOld()
	select {
	case err := <-waited:
		close(stop)
		readers.Wait()
		if err != nil {
			t.Fatalf("WaitIdle() error = %v, want nil even with current-generation readers active", err)
		}
	case <-time.After(5 * time.Second):
		close(stop)
		readers.Wait()
		t.Fatal("WaitIdle() was starved by current-generation readers")
	}
}

// TestSnapshotsMultipleSupersededReaders covers two generations below the
// published one: the wait must cover every older generation, not only the
// previous current one.
func TestSnapshotsMultipleSupersededReaders(t *testing.T) {
	s := NewSnapshots(mustEmptyConfig(t))
	_, releaseGen1 := s.Acquire()
	reload := s.BeginReload()
	if _, err := reload.Publish(mustEmptyConfig(t)); err != nil {
		reload.End()
		t.Fatal(err)
	}
	reload.End()
	_, releaseGen2 := s.Acquire()
	published := publishSnapshot(t, s)

	waited := make(chan error, 1)
	go func() { waited <- s.WaitIdle(context.Background(), published.Generation) }()
	select {
	case err := <-waited:
		t.Fatalf("WaitIdle() returned %v with generation-1 and generation-2 readers registered", err)
	case <-time.After(50 * time.Millisecond):
	}
	releaseGen1()
	select {
	case err := <-waited:
		t.Fatalf("WaitIdle() returned %v with a generation-2 reader still registered", err)
	case <-time.After(50 * time.Millisecond):
	}
	releaseGen2()
	select {
	case err := <-waited:
		if err != nil {
			t.Fatalf("WaitIdle() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WaitIdle() did not return after every older reader released")
	}
}

// TestSnapshotsPublishedConfigPointerStaysStable pins immutability: an older
// snapshot keeps its exact configuration object across later reloads.
func TestSnapshotsPublishedConfigPointerStaysStable(t *testing.T) {
	first := mustEmptyConfig(t)
	s := NewSnapshots(first)
	held := s.Current()
	second := mustEmptyConfig(t)
	reload := s.BeginReload()
	if _, err := reload.Publish(second); err != nil {
		reload.End()
		t.Fatal(err)
	}
	reload.End()
	if s.Current().Config != second {
		t.Fatal("Current().Config is not the last published configuration")
	}
	if held.Config != first {
		t.Fatal("a held snapshot's configuration pointer changed across a reload")
	}
}

// TestSnapshotsReadersMapEmptiesAfterRelease checks the bookkeeping does not
// leak entries: balanced acquire/release leaves no registered generations.
func TestSnapshotsReadersMapEmptiesAfterRelease(t *testing.T) {
	s := NewSnapshots(mustEmptyConfig(t))
	for i := 0; i < 3; i++ {
		_, release := s.Acquire()
		release()
		release() // idempotent
	}
	s.mu.Lock()
	readers := len(s.readers)
	s.mu.Unlock()
	if readers != 0 {
		t.Fatalf("readers map has %d entries after balanced releases", readers)
	}
}

// TestSnapshotsWaitIdleBoundaryGenerations documents the generation bounds:
// no generation below the held reader blocks the wait, while a generation
// above it still waits for that reader (the wait is strictly "older than
// gen", so WaitIdle(2) covers generation-1 readers).
func TestSnapshotsWaitIdleBoundaryGenerations(t *testing.T) {
	s := NewSnapshots(mustEmptyConfig(t))
	_, release := s.Acquire()
	for _, gen := range []uint64{0, 1} {
		if err := s.WaitIdle(context.Background(), gen); err != nil {
			t.Fatalf("WaitIdle(%d) error = %v, want nil: no reader is older than it", gen, err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := s.WaitIdle(ctx, 2); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitIdle(2) error = %v, want the generation-1 reader to hold it past the deadline", err)
	}
	release()
	if err := s.WaitIdle(context.Background(), 2); err != nil {
		t.Fatalf("WaitIdle(2) after release error = %v, want nil", err)
	}
}

// TestReloadMisuseAfterEnd makes the end-of-boundary misuse visible: Publish
// and WaitIdle after End must not run outside the serialization lock, and a
// double End must not panic on an unlocked mutex.
func TestReloadMisuseAfterEnd(t *testing.T) {
	s := NewSnapshots(mustEmptyConfig(t))
	reload := s.BeginReload()
	reload.End()
	reload.End() // idempotent, no double-unlock panic
	if _, err := reload.Publish(mustEmptyConfig(t)); err == nil {
		t.Fatal("Publish() after End() = nil error, want a refusal")
	}
	if err := reload.WaitIdle(context.Background()); err == nil {
		t.Fatal("WaitIdle() after End() = nil error, want a refusal")
	}
	// The lock itself was released: a fresh reload can run.
	publishSnapshot(t, s)
	if got := s.Current().Generation; got != 2 {
		t.Fatalf("Current().Generation = %d, want 2", got)
	}
}

func TestIndexPublicationOrdersReload(t *testing.T) {
	s := NewSnapshots(&Config{Revisions: RevisionAllowlist{"repo": {"one": "refs/heads/a"}}})
	snap := s.Current()
	entered := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan bool, 1)
	go func() {
		ok, err := s.WithRevisions(snap, "repo", func() error { close(entered); <-release; return nil })
		finished <- ok && err == nil
	}()
	<-entered
	// TryLock checks that a writer cannot enter between the check and commit.
	if s.publication.TryLock() {
		s.publication.Unlock()
		close(release)
		t.Fatal("configuration swap admitted during publication")
	}
	if s.Current() != snap {
		t.Fatal("snapshot changed")
	}
	close(release)
	if !<-finished {
		t.Fatal("publication refused")
	}
	r := s.BeginReload()
	defer r.End()
	if _, err := r.Publish(&Config{Revisions: RevisionAllowlist{"repo": {"one": "refs/heads/b"}}}); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.WithRevisions(snap, "repo", func() error { t.Fatal("retargeted selector published"); return nil }); ok {
		t.Fatal("old binding admitted")
	}
}

func TestSnapshotSupersededOnlyOnPublication(t *testing.T) {
	s := NewSnapshots(mustEmptyConfig(t))
	snap, release := s.Acquire()
	changed := snap.Superseded()
	release()
	r := s.BeginReload()
	refused := errors.New("not prepared")
	_, err := r.PublishPrepared(mustEmptyConfig(t), func() error { return refused })
	r.End()
	if !errors.Is(err, refused) {
		t.Fatal(err)
	}
	select {
	case <-changed:
		t.Fatal("a release or rejection signalled a new configuration")
	default:
	}
	next := publishSnapshot(t, s)
	select {
	case <-changed:
	default:
		t.Fatal("old snapshot failed to signal publication")
	}
	select {
	case <-next.Superseded():
		t.Fatal("new snapshot already superseded")
	default:
	}
}

// A reload already waiting on one deletion must beat the next one,
// even when the worker immediately reacquires the guard in a tight loop.
func TestSnapshotsWaitingReloadPrecedesNextRetirement(t *testing.T) {
	s := NewSnapshots(mustEmptyConfig(t))
	snap := s.Current()
	next := mustEmptyConfig(t)
	published := make(chan error, 1)
	ran, err := s.WithCurrent(snap, func() error {
		go func() {
			reload := s.BeginReload()
			_, err := reload.Publish(next)
			reload.End()
			published <- err
		}()
		// While this guard is held the writer cannot publish. A failed
		// nonblocking read tells us it has reached the transition lock.
		deadline := time.Now().Add(5 * time.Second)
		for s.transition.TryRLock() {
			s.transition.RUnlock()
			if time.Now().After(deadline) {
				return errors.New("reload never waited for the current step")
			}
			time.Sleep(time.Millisecond)
		}
		return nil
	})
	if !ran || err != nil {
		t.Fatalf("first step: ran=%t error=%v", ran, err)
	}
	ran, err = s.WithCurrent(snap, func() error { return errors.New("stale deletion ran") })
	if ran || err != nil {
		t.Fatalf("second step: ran=%t error=%v", ran, err)
	}
	if err := <-published; err != nil {
		t.Fatal(err)
	}
}
