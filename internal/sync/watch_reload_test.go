package sync

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
)

type countedWatchSource struct {
	*config.Snapshots
	calls atomic.Int32
}

func (s *countedWatchSource) Acquire() (*config.Snapshot, func()) {
	s.calls.Add(1)
	return s.Snapshots.Acquire()
}

func TestWatcherParksWithoutLocalCheckouts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		src := &countedWatchSource{Snapshots: config.NewSnapshots(&config.Config{})}
		watcher := &Watcher{Source: src, Interval: time.Second}
		done := make(chan struct{})
		go func() { defer close(done); watcher.Run(ctx) }()
		parked := func() {
			t.Helper()
			synctest.Wait()
			calls := src.calls.Load()
			time.Sleep(time.Minute)
			synctest.Wait()
			if calls == 0 || src.calls.Load() != calls {
				t.Fatal("watcher polled while idle")
			}
		}
		publish := func(cfg *config.Config) {
			t.Helper()
			r := src.BeginReload()
			defer r.End()
			_, err := r.Publish(cfg)
			if err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		parked()
		enabled := &config.Config{Connections: []config.Connection{{Name: "w", Type: "git", URL: "/checkout", Watch: true}}}
		for range 3 {
			before := src.calls.Load()
			publish(enabled)
			if src.calls.Load() != before+1 {
				t.Fatal("watcher did not wake exactly once")
			}
			publish(&config.Config{})
			parked()
		}
		cancel()
		<-done
	})
}

func TestWatcherRetainsOnlyUnchangedCheckouts(t *testing.T) {
	keep := watchKey{"same", "/same"}
	old := map[watchKey]string{keep: "a", {"removed", "/old"}: "b", {"reuse", "/previous"}: "c"}
	watched := []config.Connection{{Name: "same", URL: "/same", Watch: true}, {Name: "reuse", URL: "/new", Watch: true}}
	next := retainBaselines(old, watched)
	if len(next) != 1 || next[keep] != "a" {
		t.Fatalf("retained baselines: %v", next)
	}
}
