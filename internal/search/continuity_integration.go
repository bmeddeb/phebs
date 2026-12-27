//go:build postgresintegration

package search

import (
	"sync"
	"testing"
	"time"
)

// HoldWholeLoads stops cache fills at the real load admission point, without
// changing generation selection, marker ownership or file validation.
func HoldWholeLoads(t *testing.T, s *Searcher) func() {
	t.Helper()
	slots := s.whole.loadSlots
	n := 0
	release := sync.OnceFunc(func() {
		for range n {
			<-slots
		}
	})
	t.Cleanup(release)
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for n < cap(slots) {
		select {
		case slots <- struct{}{}:
			n++
		case <-timer.C:
			t.Fatal("could not hold whole-repository loads")
		}
	}
	return release
}

// SetContinuityDeadline bounds each deliberately blocked probe on the old implementation.
func SetContinuityDeadline(s *Searcher) { s.maxWallTime = 750 * time.Millisecond }

// WaitForRevisionReader distinguishes an automatic handoff from a successful
// search that happened to use the retained HEAD again.
func WaitForRevisionReader(t *testing.T, s *Searcher, name string) {
	t.Helper()
	s.handoffs.mu.Lock()
	h := s.handoffs.active[name]
	s.handoffs.mu.Unlock()
	if h == nil {
		return
	}
	select {
	case <-h.done:
		if h.failed.Load() || h.aborted.Load() {
			t.Fatal("revision reader failed")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("revision reader did not finish")
	}
}
