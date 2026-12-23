package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
)

const revisionReloadConnections = `connections:
  - {name: gh, type: github, users: [team]}
  - {name: git, type: git, url: /tmp/source}
`

// scheduleRevisions drives one accepted diff through the queue the signal loop
// would use.
func scheduleRevisions(t *testing.T, st *reloadStore, active, candidate *config.Config) revisionSchedule {
	t.Helper()
	var q revisionSyncQueue
	q.merge(config.Diff(active, candidate).Revisions, active, candidate)
	return q.submit(t.Context(), st, candidate)
}

// reloadOnce runs one reload the way the signal loop does, including the status
// monitor the loop drives.
func reloadOnce(t *testing.T, d *serveDeps) (reloadResult, error) {
	t.Helper()
	d.reloadMonitor.begin()
	result, err := reloadServeConfig(t.Context(), d)
	d.reloadMonitor.finish(result, err)
	return result, err
}

func TestNeedsRefFetch(t *testing.T) {
	cases := []struct {
		name      string
		active    map[string]string
		candidate map[string]string
		want      bool
	}{
		{"new branch", map[string]string{"main": "refs/heads/main"}, map[string]string{"main": "refs/heads/main", "release": "refs/heads/release/1"}, true},
		{"retargeted selector", map[string]string{"release": "refs/heads/release/1"}, map[string]string{"release": "refs/heads/release/2"}, true},
		{"rename over the same ref", map[string]string{"release": "refs/heads/release/1"}, map[string]string{"stable": "refs/heads/release/1"}, false},
		{"new selector over a referenced ref", map[string]string{"main": "refs/heads/main"}, map[string]string{"main": "refs/heads/main", "stable": "refs/heads/main"}, false},
		{"removal", map[string]string{"main": "refs/heads/main", "release": "refs/heads/release/1"}, map[string]string{"main": "refs/heads/main"}, false},
		{"whole allowlist removed", map[string]string{"main": "refs/heads/main"}, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			active := &config.Config{Revisions: config.RevisionAllowlist{"example.com/team/api": tc.active}}
			candidate := &config.Config{Revisions: config.RevisionAllowlist{"example.com/team/api": tc.candidate}}
			if got := needsRefFetch(active, candidate, "example.com/team/api"); got != tc.want {
				t.Fatalf("needsRefFetch() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRevisionSchedulingPicksQueueWork(t *testing.T) {
	const known = "github.com/acme/api"
	cases := []struct {
		name        string
		claims      map[string][]string
		active      map[string]string
		candidate   map[string]string
		wantFetches []string
		wantIndexes []string
		wantSyncs   []string
		wantSkipped int
	}{
		{
			name:        "new ref on a code-host repository fetches one mirror",
			claims:      map[string][]string{known: {"gh"}},
			active:      map[string]string{"release": "refs/heads/release/1"},
			candidate:   map[string]string{"release": "refs/heads/release/1", "v2": "refs/tags/v2"},
			wantFetches: []string{known},
		},
		{
			name:      "new ref on a single-repository Git connection syncs it",
			claims:    map[string][]string{known: {"git"}},
			active:    map[string]string{"release": "refs/heads/release/1"},
			candidate: map[string]string{"release": "refs/heads/release/1", "v2": "refs/tags/v2"},
			wantSyncs: []string{"git"},
		},
		{
			name:        "rename over the same ref reindexes",
			claims:      map[string][]string{known: {"gh"}},
			active:      map[string]string{"release": "refs/heads/release/1"},
			candidate:   map[string]string{"stable": "refs/heads/release/1"},
			wantIndexes: []string{known},
		},
		{
			name:        "removal reindexes",
			claims:      map[string][]string{known: {"gh"}},
			active:      map[string]string{"release": "refs/heads/release/1"},
			wantIndexes: []string{known},
		},
		{
			name:        "whole allowlist removed reindexes HEAD only",
			claims:      map[string][]string{known: {"gh"}},
			active:      map[string]string{"release": "refs/heads/release/1"},
			wantIndexes: []string{known},
		},
		{
			name:        "unknown repository is left to discovery",
			active:      map[string]string{"release": "refs/heads/release/1"},
			candidate:   map[string]string{"release": "refs/heads/release/1", "v2": "refs/tags/v2"},
			wantSkipped: 1,
		},
		{
			name:        "new ref without a configured claim is left to retirement",
			claims:      map[string][]string{known: {"retired"}},
			active:      map[string]string{"release": "refs/heads/release/1"},
			candidate:   map[string]string{"release": "refs/heads/release/1", "v2": "refs/tags/v2"},
			wantSkipped: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &reloadStore{claims: tc.claims}
			conns := []config.Connection{{Name: "gh", Type: "github"}, {Name: "git", Type: "git", URL: "/tmp/source"}}
			active := &config.Config{Connections: conns, Revisions: config.RevisionAllowlist{known: tc.active}}
			candidate := &config.Config{Connections: conns, Revisions: config.RevisionAllowlist{known: tc.candidate}}
			got := scheduleRevisions(t, st, active, candidate)
			if !slices.Equal(st.fetches, tc.wantFetches) || !slices.Equal(st.indexes, tc.wantIndexes) || !slices.Equal(st.syncs, tc.wantSyncs) {
				t.Fatalf("queued fetch=%v index=%v sync=%v", st.fetches, st.indexes, st.syncs)
			}
			want := revisionSchedule{
				submitted: len(tc.wantFetches) + len(tc.wantIndexes) + len(tc.wantSyncs),
				fetch:     len(tc.wantFetches),
				sync:      len(tc.wantSyncs),
				index:     len(tc.wantIndexes),
				skipped:   tc.wantSkipped,
			}
			if got != want {
				t.Fatalf("schedule %+v, want %+v", got, want)
			}
		})
	}
}

func TestRevisionSchedulingRetriesFailedRepositories(t *testing.T) {
	st := &reloadStore{claims: map[string][]string{"a": {"gh"}, "b": {"gh"}}}
	st.submit = func(_ context.Context, target string) error {
		if target == "a" {
			return errors.New("private queue detail")
		}
		return nil
	}
	conns := []config.Connection{{Name: "gh", Type: "github"}}
	active := &config.Config{Connections: conns, Revisions: config.RevisionAllowlist{"a": {"main": "refs/heads/main"}, "b": {"main": "refs/heads/main"}}}
	candidate := &config.Config{Connections: conns, Revisions: config.RevisionAllowlist{"a": {"stable": "refs/heads/main"}, "b": {"stable": "refs/heads/main"}}}
	var q revisionSyncQueue
	q.merge(config.Diff(active, candidate).Revisions, active, candidate)
	if first := q.submit(t.Context(), st, candidate); first != (revisionSchedule{submitted: 1, index: 1, remaining: 1}) {
		t.Fatalf("first pass %+v", first)
	}
	// The failure stays queued and is retried by the next signal-loop attempt.
	st.submit = nil
	second := q.submit(t.Context(), st, candidate)
	if second != (revisionSchedule{submitted: 1, index: 1}) || len(q) != 0 {
		t.Fatalf("retry pass %+v, queue %v", second, q)
	}
	if !slices.Contains(st.indexes, "a") || len(st.indexes) != 3 {
		t.Fatalf("retry targets %v", st.indexes)
	}
}

func TestReloadRevisionSchedulingAfterIncompleteDrain(t *testing.T) {
	old := serveReloadDrainTimeout
	serveReloadDrainTimeout = 20 * time.Millisecond
	defer func() { serveReloadDrainTimeout = old }()
	d, path := newReloadDeps(t, revisionReloadConnections)
	st := reloadStoreOf(d)
	st.claims = map[string][]string{"git.example.org/project": {"git"}}
	_, release := d.snapshots.Acquire()
	defer release()
	contents := revisionReloadConnections + "revisions:\n  git.example.org/project:\n    stable: refs/heads/stable\n"
	rewriteReloadConfig(t, path, contents)
	result, err := reloadServeConfig(t.Context(), d)
	if err != nil || result.Drain != "incomplete" {
		t.Fatalf("accepted reload %+v %v", result, err)
	}
	// A new ref on a single-repository Git connection refreshes that
	// connection, and the timeout must not drop it.
	if result.revisions != (revisionSchedule{submitted: 1, sync: 1}) || !slices.Equal(st.syncs, []string{"git"}) {
		t.Fatalf("lost transfer after a drain timeout: %+v %v", result.revisions, st.syncs)
	}
	// A later comment-only reload has no diff of its own, so the repository
	// must already be queued rather than waiting for the next edit.
	rewriteReloadConfig(t, path, contents+"# unchanged\n")
	if _, err := reloadServeConfig(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	if len(st.syncs) != 1 {
		t.Fatalf("comment-only reload rescheduled %v", st.syncs)
	}
}

func TestReloadRevisionStatusScheduling(t *testing.T) {
	d, path := newReloadDeps(t, revisionReloadConnections)
	st := reloadStoreOf(d)
	const edited = revisionReloadConnections + "revisions:\n  git.example.org/project:\n    stable: refs/heads/stable\n"
	rewriteReloadConfig(t, path, edited)

	// No repository row yet: the edit is reported but nothing is queued.
	if _, err := reloadOnce(t, d); err != nil {
		t.Fatal(err)
	}
	s := d.reloadStatusSnapshot()
	if s.LastRevisionChange == nil || s.LastRevisionChange.Scheduling != "unreachable" || s.PendingRevisionRetries != 0 {
		t.Fatalf("unreachable edit: %+v", s)
	}
	if len(st.indexes)+len(st.fetches)+len(st.syncs) != 0 {
		t.Fatalf("queued work for a repository outside the server: %v %v %v", st.fetches, st.indexes, st.syncs)
	}

	// A reachable repository is queued and reported as scheduled. Renaming the
	// selector over the same ref needs no transfer.
	st.claims = map[string][]string{"git.example.org/project": {"git"}}
	rewriteReloadConfig(t, path, revisionReloadConnections+"revisions:\n  git.example.org/project:\n    release: refs/heads/stable\n")
	if _, err := reloadOnce(t, d); err != nil {
		t.Fatal(err)
	}
	s = d.reloadStatusSnapshot()
	if s.LastRevisionChange == nil || s.LastRevisionChange.Scheduling != "scheduled" || s.PendingRevisionRetries != 0 ||
		!slices.Equal(st.indexes, []string{"git.example.org/project"}) {
		t.Fatalf("scheduled edit: %+v %v", s.LastRevisionChange, st.indexes)
	}

	// A failed submission defers the edit and reports the pending retry.
	st.submit = func(context.Context, string) error { return errors.New("private queue detail") }
	rewriteReloadConfig(t, path, edited)
	if _, err := reloadOnce(t, d); err != nil {
		t.Fatal(err)
	}
	s = d.reloadStatusSnapshot()
	if s.LastRevisionChange == nil || s.LastRevisionChange.Scheduling != "deferred" || s.PendingRevisionRetries != 1 {
		t.Fatalf("deferred edit: %+v %+v", s.LastRevisionChange, s.PendingRevisionRetries)
	}

	// The retry pass clears the backlog and clears the deferred report.
	st.submit = nil
	retried := retryRevisionSync(t.Context(), d)
	if retried != (revisionSchedule{submitted: 1, index: 1}) {
		t.Fatalf("retry pass %+v", retried)
	}
	d.reloadMonitor.retried(0, retried)
	s = d.reloadStatusSnapshot()
	if s.LastRevisionChange == nil || s.LastRevisionChange.Scheduling != "scheduled" || s.PendingRevisionRetries != 0 || len(d.revisionSync) != 0 {
		t.Fatalf("after retry: %+v %+v", s.LastRevisionChange, d.revisionSync)
	}
}

func TestReloadStoreRepoFailureKeepsIntent(t *testing.T) {
	st := &reloadStore{claims: map[string][]string{"a": {"gh"}}, repoErr: errors.New("private store detail")}
	conns := []config.Connection{{Name: "gh", Type: "github"}}
	active := &config.Config{Connections: conns, Revisions: config.RevisionAllowlist{"a": {"main": "refs/heads/main"}}}
	candidate := &config.Config{Connections: conns, Revisions: config.RevisionAllowlist{"a": {"stable": "refs/heads/main"}}}
	if got := scheduleRevisions(t, st, active, candidate); got != (revisionSchedule{remaining: 1}) {
		t.Fatalf("transient store failure dropped the intent: %+v", got)
	}
}

func TestRevisionSchedulingCoalescesRepeatedEdits(t *testing.T) {
	st := &reloadStore{claims: map[string][]string{"a": {"gh"}}}
	conns := []config.Connection{{Name: "gh", Type: "github"}}
	active := &config.Config{Connections: conns, Revisions: config.RevisionAllowlist{"a": {"main": "refs/heads/main"}}}
	candidate := &config.Config{Connections: conns, Revisions: config.RevisionAllowlist{"a": {"stable": "refs/heads/main", "v2": "refs/tags/v2"}}}
	var q revisionSyncQueue
	// Two accepted edits before one submission pass keep one intent.
	q.merge(config.Diff(active, candidate).Revisions, active, candidate)
	q.merge(config.Diff(active, candidate).Revisions, active, candidate)
	if len(q) != 1 || !q[0].fetch {
		t.Fatalf("queue %+v", q)
	}
	if got := q.submit(t.Context(), st, candidate); got != (revisionSchedule{submitted: 1, fetch: 1}) {
		t.Fatalf("schedule %+v", got)
	}
}

func TestRevisionSchedulingUsesLatestConfigurationOnRetry(t *testing.T) {
	// A retried intent re-reads the queue entry, not the diff, so a later
	// removal of the same repository still reaches the indexer.
	st := &reloadStore{claims: map[string][]string{"a": {"gh"}}}
	var q revisionSyncQueue
	q.merge([]config.RevisionChange{{Repo: "a", Kind: config.ChangeRemoved}}, &config.Config{}, &config.Config{})
	latest := &config.Config{
		Connections: []config.Connection{{Name: "gh", Type: "github"}},
	}
	if got := q.submit(t.Context(), st, latest); got != (revisionSchedule{submitted: 1, index: 1}) || !strings.HasPrefix(st.indexes[0], "a") {
		t.Fatalf("schedule %+v %v", got, st.indexes)
	}
}
