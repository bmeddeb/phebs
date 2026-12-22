package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
)

func TestReloadConnectionSelection(t *testing.T) {
	const start = `connections:
  - {name: gh, type: github, users: [team]}
  - {name: gl, type: gitlab, groups: [team]}
  - {name: gt, type: gitea, url: https://example.org, orgs: [team]}
  - {name: git, type: git, url: https://git.example.org/project.git, http_auth: {username: bot, password: old}}
`
	d, path := newReloadDeps(t, "{}\n")
	st := reloadStoreOf(d)
	apply := func(contents string, want ...string) {
		t.Helper()
		st.syncs = nil
		rewriteReloadConfig(t, path, contents)
		result, err := reloadServeConfig(t.Context(), d)
		if err != nil || result.syncs != (syncSchedule{submitted: len(want)}) || !slices.Equal(st.syncs, want) {
			t.Fatalf("scheduled %v (%+v), want %v: %v", st.syncs, result.syncs, want, err)
		}
	}
	apply(start, "gh", "git", "gl", "gt")
	apply(start + "# formatting only\n")
	apply(start + "revisions:\n  git.example.org/project:\n    stable: refs/heads/stable\n")
	rotated := strings.Replace(start, "password: old", "password: new", 1)
	apply(rotated, "git")
	filtered := strings.Replace(rotated, "groups: [team]", "groups: [other]", 1)
	apply(filtered, "gl")
	reordered := strings.Split(filtered, "\n")
	reordered[1], reordered[2] = reordered[2], reordered[1]
	apply(strings.Join(reordered, "\n"))
	apply("connections: []\n")
	if !slices.Equal(st.removals, []string{"gh", "git", "gl", "gt"}) {
		t.Fatalf("cancellation targets: %v", st.removals)
	}
	rewriteReloadConfig(t, path, start+"server: {addr: 'localhost:8084'}\n")
	if _, err := reloadServeConfig(t.Context(), d); err == nil || len(st.syncs) != 0 {
		t.Fatal("rejected config submitted work")
	}
}

func TestReloadConnectionRetryOnlyUnsubmitted(t *testing.T) {
	const initial = `connections:
  - {name: a, type: github, users: [team]}
  - {name: b, type: gitlab, groups: [group]}
  - {name: c, type: git, url: /tmp/source}
`
	d, path := newReloadDeps(t, "{}\n")
	st := reloadStoreOf(d)
	st.submit = func(_ context.Context, name string) error {
		if name != "b" {
			return errors.New("private store detail")
		}
		return nil
	}
	rewriteReloadConfig(t, path, initial)
	result, err := reloadServeConfig(t.Context(), d)
	if err != nil || result.syncs != (syncSchedule{submitted: 1, remaining: 2}) || d.snapshots.Current().Generation != 2 {
		t.Fatalf("partial handoff rolled back the reload: %+v %v", result, err)
	}
	st.submit = nil
	// Drop c, retain failed a, and change a before the retry.
	updated := strings.Replace(strings.Split(initial, "  - {name: c")[0], "users: [team]", "users: [other]", 1)
	rewriteReloadConfig(t, path, updated)
	result, err = reloadServeConfig(t.Context(), d)
	if err != nil || result.syncs != (syncSchedule{submitted: 1}) || !slices.Equal(st.syncs, []string{"a", "b", "c", "a"}) {
		t.Fatalf("retry targets %v: %+v %v", st.syncs, result, err)
	}
}

func TestReloadConnectionRemovalRetry(t *testing.T) {
	d, path := newReloadDeps(t, reloadOrgConnection)
	st := reloadStoreOf(d)
	ctx := t.Context()
	rewriteReloadConfig(t, path, "connections: []\nserver: {addr: 'localhost:8084'}\n")
	if _, err := reloadServeConfig(ctx, d); err == nil || len(st.removals) != 0 {
		t.Fatal("rejected removal canceled pending work")
	}

	st.removeErr = errors.New("private queue detail")
	rewriteReloadConfig(t, path, "connections: []\n")
	result, err := reloadServeConfig(ctx, d)
	if err != nil || result.syncs != (syncSchedule{remaining: 1}) {
		t.Fatalf("removal retry: %+v %v", result, err)
	}
	if got := retryConnectionSync(ctx, d); got != (syncSchedule{remaining: 1}) || !slices.Equal(st.removals, []string{"org", "org"}) {
		t.Fatalf("missed retry: %+v %v", got, st.removals)
	}

	// The old cancellation must turn into a submission before the next retry.
	rewriteReloadConfig(t, path, reloadOrgConnection)
	result, err = reloadServeConfig(ctx, d)
	if err != nil || result.syncs != (syncSchedule{submitted: 1}) || !slices.Equal(st.syncs, []string{"org"}) || len(st.removals) != 2 {
		t.Fatalf("name reuse: %+v %v", result, err)
	}
}

func TestReloadConnectionRetryTimer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		st := &reloadStore{}
		d := &serveDeps{st: st, snapshots: config.NewSnapshots(&config.Config{Connections: []config.Connection{{Name: "first"}, {Name: "second"}}})}
		// The loop owns the queue. Record attempts on that goroutine and
		// inspect them only after it exits, including with a virtual clock.
		var attempts []time.Time
		st.submit = func(ctx context.Context, name string) error {
			attempts = append(attempts, time.Now())
			if name == "first" && len(attempts) == 1 {
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		}
		signals := make(chan os.Signal, 1)
		signals <- syscall.SIGHUP
		done := make(chan struct{})
		go func() {
			defer close(done)
			reloadLoop(ctx, d, signals, func(ctx context.Context, d *serveDeps) (reloadResult, error) {
				d.connectionSync = connectionSyncQueue{"first", "second"}
				return reloadResult{Generation: 2, Drain: "complete", syncs: d.connectionSync.submit(ctx, st, d.snapshots.Current().Config)}, nil
			})
		}()
		time.Sleep(syncSubmitTimeout)
		synctest.Wait()
		s := d.reloadStatusSnapshot()
		if s.InProgress || s.PendingSyncRetries != 2 || s.LastAttempt == nil || s.LastAttempt.Outcome != "accepted" {
			t.Fatalf("after submission timeout: %+v", s)
		}
		time.Sleep(2 * syncRetryInterval)
		synctest.Wait()
		cancel()
		<-done
		if after := d.reloadStatusSnapshot(); after.PendingSyncRetries != 0 || after.LastAttempt != s.LastAttempt {
			t.Fatalf("retry lost the last reload or left stale work: %+v", after)
		}
		if len(attempts) != 3 || attempts[1].Sub(attempts[0]) != syncSubmitTimeout+syncRetryInterval {
			t.Fatalf("unexpected submission times: %v", attempts)
		}
		if len(d.connectionSync) != 0 || !slices.Equal(st.syncs, []string{"first", "second", "first"}) {
			t.Fatalf("retry order: %v", st.syncs)
		}
	})
}

func TestReloadConnectionAfterIncompleteDrain(t *testing.T) {
	old := serveReloadDrainTimeout
	serveReloadDrainTimeout = 20 * time.Millisecond
	defer func() { serveReloadDrainTimeout = old }()
	d, path := newReloadDeps(t, "{}\n")
	_, release := d.snapshots.Acquire()
	defer release()
	rewriteReloadConfig(t, path, reloadOrgConnection)
	result, err := reloadServeConfig(t.Context(), d)
	if err != nil || result.Drain != "incomplete" || result.syncs != (syncSchedule{submitted: 1}) {
		t.Fatalf("lost sync after timeout: %+v %v", result, err)
	}
	release()
	rewriteReloadConfig(t, path, reloadOrgConnection+"# unchanged\n")
	if _, err := reloadServeConfig(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(reloadStoreOf(d).syncs, []string{"org"}) {
		t.Fatal("unexpected duplicate sync")
	}
}
