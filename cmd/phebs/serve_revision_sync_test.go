package main

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
)

const revisionReloadConnections = `connections:
  - {name: gh, type: github, users: [team]}
  - {name: git, type: git, url: https://git.example.org/project}
`

// scheduleRevisions drives one accepted diff through the queue the signal loop
// would use.
func scheduleRevisions(t *testing.T, st *reloadStore, active, candidate *config.Config) revisionSchedule {
	t.Helper()
	var q revisionSyncQueue
	q.merge(config.Diff(active, candidate).Revisions, active, candidate, 1)
	got, _ := q.submit(t.Context(), st, candidate)
	return got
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
	// A single-repository Git connection whose URL resolves to the repository
	// under test. The code-host connection claims the same repository by host.
	repoConns := []config.Connection{
		{Name: "gh", Type: "github"},
		{Name: "git", Type: "git", URL: "https://github.com/acme/api"},
	}
	cases := []struct {
		name        string
		claims      map[string][]string
		connections []config.Connection
		active      map[string]string
		candidate   map[string]string
		wantFetches []string
		wantIndexes []string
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
			name:        "new ref on a single-repository Git connection fetches it",
			claims:      map[string][]string{known: {"git"}},
			active:      map[string]string{"release": "refs/heads/release/1"},
			candidate:   map[string]string{"release": "refs/heads/release/1", "v2": "refs/tags/v2"},
			wantFetches: []string{known},
		},
		{
			name:   "repointed Git claimant is skipped for the next one",
			claims: map[string][]string{known: {"first", "second"}},
			connections: []config.Connection{
				{Name: "first", Type: "git", URL: "https://github.com/acme/other"},
				{Name: "second", Type: "git", URL: "https://github.com/acme/api"},
			},
			active:      map[string]string{"release": "refs/heads/release/1"},
			candidate:   map[string]string{"release": "refs/heads/release/1", "v2": "refs/tags/v2"},
			wantFetches: []string{known},
		},
		{
			name:        "Git claimant pointing at another repository is skipped",
			claims:      map[string][]string{known: {"git"}},
			connections: []config.Connection{{Name: "git", Type: "git", URL: "https://github.com/acme/other"}},
			active:      map[string]string{"release": "refs/heads/release/1"},
			candidate:   map[string]string{"release": "refs/heads/release/1", "v2": "refs/tags/v2"},
			wantSkipped: 1,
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
			conns := tc.connections
			if conns == nil {
				conns = repoConns
			}
			active := &config.Config{Connections: conns, Revisions: config.RevisionAllowlist{known: tc.active}}
			candidate := &config.Config{Connections: conns, Revisions: config.RevisionAllowlist{known: tc.candidate}}
			got := scheduleRevisions(t, st, active, candidate)
			if !slices.Equal(st.fetches, tc.wantFetches) || !slices.Equal(st.indexes, tc.wantIndexes) || len(st.syncs) != 0 {
				t.Fatalf("queued fetch=%v index=%v sync=%v", st.fetches, st.indexes, st.syncs)
			}
			want := revisionSchedule{
				submitted: len(tc.wantFetches) + len(tc.wantIndexes),
				fetch:     len(tc.wantFetches),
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
	q.merge(config.Diff(active, candidate).Revisions, active, candidate, 1)
	first, _ := q.submit(t.Context(), st, candidate)
	if first != (revisionSchedule{submitted: 1, index: 1, remaining: 1}) {
		t.Fatalf("first pass %+v", first)
	}
	// The failure stays queued and is retried by the next signal-loop attempt.
	st.submit = nil
	second, _ := q.submit(t.Context(), st, candidate)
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
	// A new ref on a single-repository Git connection fetches that mirror,
	// and the timeout must not drop it.
	if result.revisions != (revisionSchedule{submitted: 1, fetch: 1}) || !slices.Equal(st.fetches, []string{"git.example.org/project"}) {
		t.Fatalf("lost transfer after a drain timeout: %+v %v", result.revisions, st.fetches)
	}
	// A later comment-only reload has no diff of its own, so the repository
	// must already be queued rather than waiting for the next edit.
	rewriteReloadConfig(t, path, contents+"# unchanged\n")
	if _, err := reloadServeConfig(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	if len(st.fetches) != 1 {
		t.Fatalf("comment-only reload rescheduled %v", st.fetches)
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
	retried, outcomes := retryRevisionSync(t.Context(), d)
	if retried != (revisionSchedule{submitted: 1, index: 1}) {
		t.Fatalf("retry pass %+v", retried)
	}
	d.reloadMonitor.retried(0, outcomes, retried.remaining)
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
	q.merge(config.Diff(active, candidate).Revisions, active, candidate, 1)
	q.merge(config.Diff(active, candidate).Revisions, active, candidate, 2)
	if len(q) != 1 || !q[0].fetch || q[0].generation != 2 {
		t.Fatalf("queue %+v", q)
	}
	if got, _ := q.submit(t.Context(), st, candidate); got != (revisionSchedule{submitted: 1, fetch: 1}) {
		t.Fatalf("schedule %+v", got)
	}
}

func TestRevisionSchedulingUsesLatestConfigurationOnRetry(t *testing.T) {
	// A retried intent re-reads the queue entry, not the diff, so a later
	// removal of the same repository still reaches the indexer.
	st := &reloadStore{claims: map[string][]string{"a": {"gh"}}}
	var q revisionSyncQueue
	q.merge([]config.RevisionChange{{Repo: "a", Kind: config.ChangeRemoved}}, &config.Config{}, &config.Config{}, 1)
	latest := &config.Config{
		Connections: []config.Connection{{Name: "gh", Type: "github"}},
	}
	if got, _ := q.submit(t.Context(), st, latest); got != (revisionSchedule{submitted: 1, index: 1}) || !strings.HasPrefix(st.indexes[0], "a") {
		t.Fatalf("schedule %+v %v", got, st.indexes)
	}
}

// A pending intent must keep the transfer a later edit needs, whichever order
// the edits arrive in: a same-ref rename whose submission failed followed by a
// new ref, or a new ref followed by a rename.
func TestRevisionQueueKeepsNeededTransferAcrossEdits(t *testing.T) {
	const repo = "github.com/acme/api"
	conns := []config.Connection{{Name: "gh", Type: "github"}}
	cfg := func(mapping map[string]string) *config.Config {
		return &config.Config{Connections: conns, Revisions: config.RevisionAllowlist{repo: mapping}}
	}
	cases := []struct {
		name  string
		edits []*config.Config
	}{
		{
			name: "rename then new ref",
			edits: []*config.Config{
				cfg(map[string]string{"release": "refs/heads/release/1"}),
				cfg(map[string]string{"stable": "refs/heads/release/1"}),
				cfg(map[string]string{"stable": "refs/heads/release/1", "next": "refs/heads/next"}),
			},
		},
		{
			name: "new ref then rename",
			edits: []*config.Config{
				cfg(map[string]string{"release": "refs/heads/release/1"}),
				cfg(map[string]string{"release": "refs/heads/release/1", "next": "refs/heads/next"}),
				cfg(map[string]string{"stable": "refs/heads/release/1", "next": "refs/heads/next"}),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &reloadStore{claims: map[string][]string{repo: {"gh"}}}
			var q revisionSyncQueue
			for i := 1; i < len(tc.edits); i++ {
				active, candidate := tc.edits[i-1], tc.edits[i]
				// Both edits are accepted before the queue submission runs,
				// like a failed submission followed by a later reload.
				q.merge(config.Diff(active, candidate).Revisions, active, candidate, uint64(i))
			}
			last := uint64(len(tc.edits) - 1)
			if len(q) != 1 || !q[0].fetch || q[0].generation != last {
				t.Fatalf("pending intent %+v", q)
			}
			got, outcomes := q.submit(t.Context(), st, tc.edits[len(tc.edits)-1])
			if got != (revisionSchedule{submitted: 1, fetch: 1}) || !slices.Equal(st.fetches, []string{repo}) || len(st.indexes) != 0 {
				t.Fatalf("schedule %+v fetch=%v index=%v", got, st.fetches, st.indexes)
			}
			if outcomes[last] != (revisionOutcome{submitted: 1}) {
				t.Fatalf("outcomes %+v", outcomes)
			}
		})
	}
}

func TestReloadRevisionStatusTracksLastEditSeparately(t *testing.T) {
	// One of two changed repositories is skipped: the edit is partial rather
	// than scheduled.
	d, path := newReloadDeps(t, revisionReloadConnections)
	st := reloadStoreOf(d)
	st.claims = map[string][]string{"git.example.org/project": {"git"}}
	rewriteReloadConfig(t, path, revisionReloadConnections+"revisions:\n  git.example.org/project:\n    stable: refs/heads/stable\n  github.com/acme/other:\n    main: refs/heads/main\n")
	if _, err := reloadOnce(t, d); err != nil {
		t.Fatal(err)
	}
	s := d.reloadStatusSnapshot()
	if s.LastRevisionChange == nil || s.LastRevisionChange.Scheduling != "partial" ||
		s.LastRevisionChange.ChangedRepositories != 2 || s.PendingRevisionRetries != 0 {
		t.Fatalf("partial edit: %+v %+v", s.LastRevisionChange, s)
	}

	// A comment-only reload finishes a deferred edit, and a timer pass with no
	// revision work leaves the completed edit alone.
	d, path = newReloadDeps(t, revisionReloadConnections)
	st = reloadStoreOf(d)
	st.claims = map[string][]string{"git.example.org/project": {"git"}}
	edited := revisionReloadConnections + "revisions:\n  git.example.org/project:\n    stable: refs/heads/stable\n"
	st.submit = func(context.Context, string) error { return errors.New("private queue detail") }
	rewriteReloadConfig(t, path, edited)
	if _, err := reloadOnce(t, d); err != nil {
		t.Fatal(err)
	}
	if s := d.reloadStatusSnapshot(); s.LastRevisionChange == nil || s.LastRevisionChange.Scheduling != "deferred" || s.PendingRevisionRetries != 1 {
		t.Fatalf("deferred edit: %+v %+v", s.LastRevisionChange, s.PendingRevisionRetries)
	}
	st.submit = nil
	rewriteReloadConfig(t, path, edited+"# comment\n")
	if _, err := reloadOnce(t, d); err != nil {
		t.Fatal(err)
	}
	s = d.reloadStatusSnapshot()
	if s.LastRevisionChange == nil || s.LastRevisionChange.Scheduling != "scheduled" || s.PendingRevisionRetries != 0 {
		t.Fatalf("comment-only reload left the edit %+v %+v", s.LastRevisionChange, s.PendingRevisionRetries)
	}
	retried, outcomes := retryRevisionSync(t.Context(), d)
	if retried != (revisionSchedule{}) || outcomes != nil {
		t.Fatalf("unexpected revision work on an empty retry: %+v %+v", retried, outcomes)
	}
	d.reloadMonitor.retried(0, outcomes, retried.remaining)
	if s := d.reloadStatusSnapshot(); s.LastRevisionChange == nil || s.LastRevisionChange.Scheduling != "scheduled" {
		t.Fatalf("unrelated retry changed the edit: %+v", s.LastRevisionChange)
	}
}

func TestReloadRevisionPendingCountStaysGlobal(t *testing.T) {
	d, path := newReloadDeps(t, revisionReloadConnections)
	st := reloadStoreOf(d)
	st.claims = map[string][]string{
		"git.example.org/project": {"git"},
		"github.com/acme/other":   {"gh"},
	}
	st.submit = func(context.Context, string) error { return errors.New("private queue detail") }
	rewriteReloadConfig(t, path, revisionReloadConnections+"revisions:\n  git.example.org/project:\n    stable: refs/heads/stable\n  github.com/acme/other:\n    main: refs/heads/main\n")
	if _, err := reloadOnce(t, d); err != nil {
		t.Fatal(err)
	}
	if s := d.reloadStatusSnapshot(); s.LastRevisionChange == nil || s.LastRevisionChange.ChangedRepositories != 2 ||
		s.LastRevisionChange.Scheduling != "deferred" || s.PendingRevisionRetries != 2 {
		t.Fatalf("deferred edit: %+v %+v", s.LastRevisionChange, s.PendingRevisionRetries)
	}
	// A later edit changes one repository while both intents are pending: the
	// edit reports its own repository, the retry count stays global.
	rewriteReloadConfig(t, path, revisionReloadConnections+"revisions:\n  git.example.org/project:\n    v2: refs/heads/stable\n  github.com/acme/other:\n    main: refs/heads/main\n")
	if _, err := reloadOnce(t, d); err != nil {
		t.Fatal(err)
	}
	s := d.reloadStatusSnapshot()
	if s.LastRevisionChange == nil || s.LastRevisionChange.ChangedRepositories != 1 ||
		s.LastRevisionChange.Scheduling != "deferred" || s.PendingRevisionRetries != 2 {
		t.Fatalf("global pending: %+v %+v", s.LastRevisionChange, s.PendingRevisionRetries)
	}
}

func TestReloadStatusSnapshotStaysImmutableDuringRetries(t *testing.T) {
	d, path := newReloadDeps(t, revisionReloadConnections)
	st := reloadStoreOf(d)
	st.claims = map[string][]string{"git.example.org/project": {"git"}}
	st.submit = func(context.Context, string) error { return errors.New("private queue detail") }
	rewriteReloadConfig(t, path, revisionReloadConnections+"revisions:\n  git.example.org/project:\n    stable: refs/heads/stable\n")
	if _, err := reloadOnce(t, d); err != nil {
		t.Fatal(err)
	}
	early := d.reloadStatusSnapshot()
	if early.LastRevisionChange == nil || early.LastRevisionChange.Scheduling != "deferred" {
		t.Fatalf("early status %+v", early.LastRevisionChange)
	}
	generation := early.LastRevisionChange.Generation

	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := json.Marshal(early); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	for i := range 200 {
		outcome := revisionOutcomes{generation: {pending: 1}}
		if i%2 == 0 {
			outcome = revisionOutcomes{generation: {submitted: 1}}
		}
		d.reloadMonitor.retried(0, outcome, 0)
		runtime.Gosched()
	}
	close(stop)
	wg.Wait()
	if early.LastRevisionChange.Scheduling != "deferred" {
		t.Fatalf("an already returned snapshot changed to %q", early.LastRevisionChange.Scheduling)
	}
	if late := d.reloadStatusSnapshot(); late.LastRevisionChange == nil || late.LastRevisionChange == early.LastRevisionChange {
		t.Fatalf("retries did not publish a new record: %+v", late.LastRevisionChange)
	}
}
