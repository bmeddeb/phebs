package config

import (
	"context"
	"errors"
	"sync"
)

// Snapshot is one immutable runtime configuration generation. Consumers
// acquire one snapshot per operation and never retain it across operations;
// the published Config is never mutated in place, so a held snapshot stays
// coherent for the whole operation.
type Snapshot struct {
	Config     *Config
	Generation uint64
}

// Source hands one operation the current configuration snapshot and tracks
// the caller as an active reader of its generation until release returns.
type Source interface {
	Acquire() (*Snapshot, func())
}

// Snapshots is the process-wide holder of the running configuration. It is
// the coordination point for a configuration transition: publication happens
// only inside Transition (so concurrent reloads serialize and generations are
// strictly monotonic), and WaitIdle lets a transition prove that no worker
// still holds an older configuration.
type Snapshots struct {
	mu         sync.Mutex
	current    *Snapshot
	readers    map[uint64]int
	changed    chan struct{}
	transition sync.Mutex
}

// NewSnapshots publishes cfg as generation 1.
func NewSnapshots(cfg *Config) *Snapshots {
	return &Snapshots{
		current: &Snapshot{Config: cfg, Generation: 1},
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
// operation finishes; a transition's WaitIdle depends on it.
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

// Transition serializes configuration changes: fn runs while no other
// transition is in progress and receives the current snapshot. A non-nil
// error leaves the current snapshot and generation untouched; on success the
// returned candidate is published as the next generation. fn must not call
// Transition (the lock is not reentrant) and must not mutate the candidate it
// returns. The reconciliation work a reload performs belongs inside fn, so a
// second transition cannot start while the first is still reconciling.
func (s *Snapshots) Transition(fn func(current *Snapshot) (*Config, error)) (*Snapshot, error) {
	s.transition.Lock()
	defer s.transition.Unlock()
	s.mu.Lock()
	current := s.current
	s.mu.Unlock()
	candidate, err := fn(current)
	if err != nil {
		return nil, err
	}
	if candidate == nil {
		return nil, errors.New("config: transition returned no configuration")
	}
	s.mu.Lock()
	next := &Snapshot{Config: candidate, Generation: current.Generation + 1}
	s.current = next
	s.notifyLocked()
	s.mu.Unlock()
	return next, nil
}

// WaitIdle waits until no reader holds a generation older than gen. A
// transition calls it with the generation it just published to certify that
// no in-flight operation can still act on the previous configuration. It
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
