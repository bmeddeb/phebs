package sync

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/dispatchadmission"
	"github.com/bmeddeb/phebs/internal/store"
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

// Drive the poll and fetch in a fixed order. The first observation of a new
// ref can come after the reload fetch and a subsequent source move, even
// though the checked-out branch and HEAD commit never changed.
func TestWatcherChecksNewRefAgainstMirror(t *testing.T) {
	const release = "refs/heads/release"
	for _, tc := range []struct {
		name, ref, atFetch, atPoll string
		wantSync                   bool
	}{
		{"already current", release, "HEAD^", "HEAD^", false},
		{"advanced", release, "HEAD^", "HEAD", true},
		{"created", release, "", "HEAD", true},
		{"deleted", release, "HEAD", "", true},
		{"equals in tag name", "refs/tags/build=rc", "HEAD^", "HEAD", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			origin, dataDir := t.TempDir(), t.TempDir()
			gitc(t, origin, "init", "-b", "main")
			gitc(t, origin, "commit", "--allow-empty", "-m", "first")
			gitc(t, origin, "commit", "--allow-empty", "-m", "second")
			name, err := RepoName(origin)
			if err != nil {
				t.Fatal(err)
			}
			if err := Mirror(ctx, origin, RepoDir(dataDir, name)); err != nil {
				t.Fatal(err)
			}
			conn := config.Connection{Name: "w", Type: "git", URL: origin, Watch: true}
			cfg := config.Config{Server: config.Server{DataDir: dataDir}, Connections: []config.Connection{conn}}
			source := config.NewSnapshots(&cfg)
			st := &repointFetchStore{
				repo:   store.Repo{Name: name, CloneURL: origin, DefaultBranch: "main", ExternalHostType: "git"},
				claims: []string{conn.Name},
			}
			w := Watcher{Store: st, Source: source, DataDir: dataDir}
			last := make(map[watchKey]string)
			tick := func() { w.tick(ctx, dispatchadmission.OwnerTurn{}, last) }
			tick()
			if len(last) != 1 || len(st.enqueued) != 0 {
				t.Fatalf("initial baseline %v, jobs %v", last, st.enqueued)
			}

			if tc.atFetch != "" {
				gitc(t, origin, "update-ref", tc.ref, tc.atFetch)
			}
			next := cfg
			next.Revisions = config.RevisionAllowlist{name: {"release": tc.ref}}
			reload := source.BeginReload()
			_, err = reload.Publish(&next)
			reload.End()
			if err != nil {
				t.Fatal(err)
			}
			if err := FetchHandler(source, st)(ctx, store.Job{Target: name}); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(st.enqueued, []string{string(store.JobIndex) + ":" + name}) {
				t.Fatalf("reload fetch chained %v", st.enqueued)
			}
			st.enqueued = nil

			if tc.atPoll == "" {
				gitc(t, origin, "update-ref", "-d", tc.ref)
			} else if tc.atPoll != tc.atFetch {
				gitc(t, origin, "update-ref", tc.ref, tc.atPoll)
			}
			tick()
			tick() // The unchanged second poll must never enqueue more work.
			var want []string
			if tc.wantSync {
				want = []string{string(store.JobSync) + ":" + conn.Name}
			}
			if !slices.Equal(st.enqueued, want) {
				t.Fatalf("after reload fetch got %v, want %v", st.enqueued, want)
			}
		})
	}
}
