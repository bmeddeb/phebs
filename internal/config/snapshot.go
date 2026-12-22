package config

import (
	"context"
	"errors"
	"maps"
	"sync"
	"sync/atomic"
)

// Snapshot is one immutable runtime configuration generation. Consumers
// acquire one snapshot per operation and never retain it across operations;
// the published Config is never mutated in place, so a held snapshot stays
// coherent for the whole operation.
type Snapshot struct {
	Config     *Config
	Generation uint64
	superseded chan struct{}
}

// Superseded closes when a newer snapshot is published. An idle consumer
// can retain just the channel and release its reader before waiting. Reader
// releases and rejected reloads do not signal a configuration change.
func (s *Snapshot) Superseded() <-chan struct{} { return s.superseded }

// Source hands one operation the current configuration snapshot and tracks
// the caller as an active reader of its generation until release returns.
type Source interface {
	Acquire() (*Snapshot, func())
}

// Snapshots is the process-wide holder of the running configuration. It is
// the coordination point for a configuration transition: publication happens
// only through a Reload (so concurrent reloads serialize and generations are
// strictly monotonic), and Reload.WaitIdle lets a transition prove that no
// worker still holds an older configuration.
type Snapshots struct {
	mu          sync.Mutex
	current     *Snapshot
	readers     map[uint64]int
	changed     chan struct{}
	transition  sync.RWMutex
	publication sync.RWMutex
}

// NewSnapshots publishes cfg as generation 1.
func NewSnapshots(cfg *Config) *Snapshots {
	return &Snapshots{
		current: &Snapshot{Config: cfg, Generation: 1, superseded: make(chan struct{})},
		readers: make(map[uint64]int),
		changed: make(chan struct{}),
	}
}

// Current returns the current snapshot without registering the caller as a
// reader. Callers that need one coherent read for the whole operation must
// use Acquire instead.
func (s *Snapshots) Current() *Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

// Acquire returns the current snapshot and registers the caller as an active
// reader of its generation. release is idempotent and must be called when the
// operation finishes — after the last effect that applies the read
// configuration, not just before returning it — because a reload's WaitIdle
// certifies older readers are gone.
func (s *Snapshots) Acquire() (*Snapshot, func()) {
	s.mu.Lock()
	snap := s.current
	s.readers[snap.Generation]++
	s.mu.Unlock()
	var once sync.Once
	return snap, func() {
		once.Do(func() {
			s.mu.Lock()
			if s.readers[snap.Generation]--; s.readers[snap.Generation] == 0 {
				delete(s.readers, snap.Generation)
			}
			s.notifyLocked()
			s.mu.Unlock()
		})
	}
}

// Reload owns one configuration transition. It holds the serialization lock
// from BeginReload until End, so a second reload can neither publish nor
// reconcile while this one is still in progress — waiting for older readers
// and reconciling inside the same boundary cannot be overtaken. The phases
// are explicit so a caller can tell a rejected candidate (Publish or
// preparation failed, the current generation stays published) from a failure
// after publication (the new generation is already visible and the caller
// must decide whether to reconcile, roll back, or report).
type Reload struct {
	snapshots *Snapshots
	published *Snapshot
	end       sync.Once
	ended     atomic.Bool
}

// BeginReload acquires the serialization lock and returns the reload. End
// must be called exactly once, after the reload's post-publication work
// (WaitIdle and reconciliation) finishes.
func (s *Snapshots) BeginReload() *Reload {
	s.transition.Lock()
	return &Reload{snapshots: s}
}

// WithCurrent runs one retirement step only while snap is current. A
// waiting BeginReload writer takes priority over the next step. Callers
// must not hold a snapshot reader (a reload can be waiting for its drain)
// or try to begin another transition inside step.
func (s *Snapshots) WithCurrent(snap *Snapshot, step func() error) (bool, error) {
	s.transition.RLock()
	defer s.transition.RUnlock()
	if snap == nil || s.Current() != snap {
		return false, nil
	}
	return true, step()
}

// Current returns the configuration the reload started from.
func (r *Reload) Current() *Snapshot {
	return r.snapshots.Current()
}

// Publish makes cfg the next generation. A nil candidate is refused and the
// current generation stays published; a second Publish on the same reload is
// refused. After a successful Publish, every Acquire observes the new
// generation, and a later WaitIdle failure happens with that generation
// already visible.
func (r *Reload) Publish(cfg *Config) (*Snapshot, error) {
	return r.PublishPrepared(cfg, nil)
}

// PublishPrepared validates the transition before prepare installs the
// backup descriptor. Once prepare succeeds the remaining swap cannot fail.
// Callers retain backup exclusion across both steps.
func (r *Reload) PublishPrepared(cfg *Config, prepare func() error) (*Snapshot, error) {
	if r.ended.Load() {
		return nil, errors.New("config: reload already ended")
	}
	if r.published != nil {
		return nil, errors.New("config: reload already published")
	}
	if cfg == nil {
		return nil, errors.New("config: reload published no configuration")
	}
	s := r.snapshots
	s.publication.Lock()
	defer s.publication.Unlock()
	if prepare != nil {
		if err := prepare(); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	previous := s.current
	next := &Snapshot{Config: cfg, Generation: previous.Generation + 1, superseded: make(chan struct{})}
	s.current = next
	close(previous.superseded)
	s.notifyLocked()
	s.mu.Unlock()
	r.published = next
	return next, nil
}

// WaitIdle waits until no reader holds a generation older than the one this
// reload published. It must follow a successful Publish. The reader mutex is
// free while waiting, so older readers can release; ctx cancels the wait.
func (r *Reload) WaitIdle(ctx context.Context) error {
	if r.published == nil {
		return errors.New("config: reload has not published")
	}
	if r.ended.Load() {
		return errors.New("config: reload already ended")
	}
	return r.snapshots.WaitIdle(ctx, r.published.Generation)
}

// End releases the serialization lock. It is idempotent: a double End must not
// panic on an unlocked mutex, and a reload that already ended refuses
// Publish and WaitIdle instead of running outside the serialization
// boundary (sync.Once and the ended flag make that misuse visible).
func (r *Reload) End() {
	r.end.Do(func() {
		r.ended.Store(true)
		r.snapshots.transition.Unlock()
	})
}

// WaitIdle waits until no reader holds a generation older than gen. It
// returns ctx.Err() when ctx ends first.
func (s *Snapshots) WaitIdle(ctx context.Context, gen uint64) error {
	for {
		s.mu.Lock()
		if !s.readersBelowLocked(gen) {
			s.mu.Unlock()
			return nil
		}
		changed := s.changed
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

// IsCurrent reports whether snap is still the published generation. Later
// reconciliation work uses it to fence completions of operations that started
// before a successful transition.
func (s *Snapshots) IsCurrent(snap *Snapshot) bool {
	if snap == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return snap.Generation == s.current.Generation
}

func (s *Snapshots) readersBelowLocked(gen uint64) bool {
	for generation, count := range s.readers {
		if generation < gen && count > 0 {
			return true
		}
	}
	return false
}

// notifyLocked wakes WaitIdle waiters. Callers hold mu.
func (s *Snapshots) notifyLocked() {
	close(s.changed)
	s.changed = make(chan struct{})
}

// WithRevisions orders the final index publication against a configuration
// swap. Builds and the subsequent drain stay outside this lock. A reload
// that left this repository's selector bindings intact permits reuse.
func (s *Snapshots) WithRevisions(snap *Snapshot, repository string, publish func() error) (bool, error) {
	s.publication.RLock()
	defer s.publication.RUnlock()
	if !maps.Equal(snap.Config.Revisions[repository], s.Current().Config.Revisions[repository]) {
		return false, nil
	}
	return true, publish()
}
