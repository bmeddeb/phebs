package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/indexer"
	"github.com/bmeddeb/phebs/internal/recovery"
	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
	reposync "github.com/bmeddeb/phebs/internal/sync"
	"gopkg.in/yaml.v3"
)

// reloadRevisionFixture starts a file-backed server over one local repository
// and returns the deps, the config path and the repository name the sync
// handler derives from the clone URL.
func reloadRevisionFixture(t *testing.T, origin string) (*serveDeps, string, string) {
	t.Helper()
	return openRevisionFixture(t, origin, config.Config{})
}

func openRevisionFixture(t *testing.T, origin string, cfg config.Config) (*serveDeps, string, string) {
	t.Helper()
	cfg.Server.DataDir = t.TempDir()
	cfg.Connections = append(cfg.Connections, config.Connection{Name: "source", Type: "git", URL: "file://" + origin})
	header, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	d, path := newReloadDeps(t, string(header))
	digest := recovery.ConfigDigest(header)
	if cfg.Storage.Postgres != nil {
		d.st, err = postgres.OpenServer(t.Context(), cfg.Storage, cfg.Server.DataDir, digest)
	} else {
		d.st, err = store.OpenLocalWithConfig(t.Context(), cfg.Server.DataDir, digest)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.st.Close(context.Background()) })
	name, err := reposync.RepoName("file://" + origin)
	if err != nil {
		t.Fatal(err)
	}
	return d, path, name
}

func revisionGit(t *testing.T, origin string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{
		"-c", "user.name=phebs", "-c", "user.email=phebs@example.com", "-c", "commit.gpgsign=false",
	}, args...)...)
	cmd.Dir = origin
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// revisionOrigin builds one repository with a HEAD-only needle and a branch
// that carries its own needle.
func revisionOrigin(t *testing.T) string {
	t.Helper()
	origin := t.TempDir()
	git := func(args ...string) { revisionGit(t, origin, args...) }
	write := func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(origin, name), []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-b", "main")
	write("main.go", "package main\nvar defaultOnlyNeedle = true\n")
	git("add", ".")
	git("commit", "-m", "main")
	git("checkout", "-b", "release/1")
	write("release.go", "package main\nvar releaseOnlyNeedle = true\n")
	git("add", ".")
	git("commit", "-m", "release")
	git("checkout", "main")
	return origin
}

// revisionReload rewrites the configuration file and applies it through the
// same path a signal takes, including the status monitor the loop drives.
func revisionReload(t *testing.T, d *serveDeps, path string, revise func(*config.Config)) reloadResult {
	t.Helper()
	current := d.snapshots.Current().Config
	var candidate config.Config
	revise(&candidate)
	candidate.Connections = append([]config.Connection(nil), current.Connections...)
	candidate.Server = current.Server
	candidate.Storage = current.Storage
	raw, err := yaml.Marshal(candidate)
	if err != nil {
		t.Fatal(err)
	}
	rewriteReloadConfig(t, path, string(raw))
	d.reloadMonitor.begin()
	result, err := reloadServeConfig(t.Context(), d)
	d.reloadMonitor.finish(result, err)
	if err != nil {
		t.Fatalf("reload rejected: %v", err)
	}
	return result
}

// revisionDrain runs pending jobs in dependency order until the queue settles
// and returns the failures instead of aborting, because one key case publishes
// nothing when a selector cannot be resolved.
func revisionDrain(t *testing.T, ctx context.Context, st serveStore, ix *indexer.Indexer, d *serveDeps) []error {
	t.Helper()
	handlers := []struct {
		kind store.JobKind
		run  func(context.Context, store.Job) error
	}{
		{store.JobSync, reposync.Handler(d.snapshots, st)},
		{store.JobFetch, reposync.FetchHandler(d.snapshots, st)},
		{store.JobIndex, ix.Handle},
	}
	var failures []error
	for round := 0; round < 8; round++ {
		progressed := false
		for _, handler := range handlers {
			for {
				job, err := st.ClaimJob(ctx, handler.kind, "revision-reconciliation")
				if errors.Is(err, store.ErrNotFound) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := st.SetJobStatus(ctx, *job, store.StatusRunning, ""); err != nil {
					t.Fatal(err)
				}
				progressed = true
				err = handler.run(ctx, *job)
				status := store.StatusDone
				if err != nil {
					status = store.StatusFailed
					failures = append(failures, err)
				}
				if serr := st.SetJobStatus(ctx, *job, status, ""); serr != nil {
					t.Fatal(serr)
				}
			}
		}
		if !progressed {
			return failures
		}
	}
	t.Fatal("queue did not settle")
	return failures
}

func TestReloadSchedulesRevisionReconciliation(t *testing.T) {
	if _, err := exec.LookPath("surreal"); err != nil {
		t.Skip("surreal binary not installed")
	}
	checkRevisionReconciliation(t, config.Storage{})
}

// Drop just the fetch submission while still publishing the configuration
// digest through the backend that owns the installation.
type failedRevisionSubmission struct{ serveStore }

func (s failedRevisionSubmission) UpdateServerConfigDigest(ctx context.Context, digest string) error {
	if server, ok := s.serveStore.(serverDigestPublisher); ok {
		return server.UpdateServerConfigDigest(ctx, digest)
	}
	return s.serveStore.(localDigestPublisher).UpdateLocalConfigDigest(digest)
}

func (s failedRevisionSubmission) EnqueuePending(ctx context.Context, kind store.JobKind, target string, force bool) (*store.Job, error) {
	if kind == store.JobFetch {
		return nil, errors.New("interrupted fetch submission")
	}
	return s.serveStore.EnqueuePending(ctx, kind, target, force)
}

func checkRevisionReconciliation(t *testing.T, storage config.Storage) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root bypasses the staging permission check")
	}
	bin, err := indexer.FindBinary()
	if err != nil {
		t.Skipf("zoekt-git-index unavailable: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()
	origin := revisionOrigin(t)
	// Both connections discover the same repository. The second sync stores
	// its file URL, so the first claimant is unsuitable for the fetch.
	cfg := config.Config{Storage: storage, Connections: []config.Connection{{Name: "path", Type: "git", URL: origin}}}
	d, path, repoName := openRevisionFixture(t, origin, cfg)
	st := d.st
	ix := &indexer.Indexer{Snapshots: d.snapshots, Store: st, DataDir: d.snapshots.Current().Config.Server.DataDir, Bin: bin}

	for _, owner := range []string{"path", "source"} {
		if err := store.EnqueuePending(ctx, st, store.JobSync, owner, false); err != nil {
			t.Fatal(err)
		}
		if failures := revisionDrain(t, ctx, st, ix, d); len(failures) != 0 {
			t.Fatalf("initial sync and index for %s failed: %v", owner, failures)
		}
	}
	repo, err := st.GetRepo(ctx, repoName)
	if err != nil || len(repo.IndexedRevisions) != 1 || repo.DefaultBranch != "main" || repo.CloneURL != "file://"+origin {
		t.Fatalf("initial publication = %+v, %v", repo, err)
	}
	if owners, err := st.GetRepoConnections(ctx, repoName); err != nil || len(owners) != 2 {
		t.Fatalf("initial claims = %v, %v", owners, err)
	}
	headCommit := repo.IndexedCommitHash
	searcher, err := search.Open(filepath.Join(d.snapshots.Current().Config.Server.DataDir, "index"), st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(searcher.Close)
	assertRevision := func(query string, wantCommit string, wantFiles bool) {
		t.Helper()
		result, err := searcher.Search(ctx, query, search.Options{})
		if err != nil {
			t.Fatalf("search %q: %v", query, err)
		}
		if wantFiles != (len(result.Files) > 0) {
			t.Fatalf("search %q returned %d files, want files=%v", query, len(result.Files), wantFiles)
		}
		for _, file := range result.Files {
			if file.Ref != wantCommit {
				t.Fatalf("search %q ref = %s, want %s", query, file.Ref, wantCommit)
			}
		}
	}
	assertRevision("releaseOnlyNeedle", headCommit, false)

	// Keep the HEAD commit fixed while renaming its branch. The targeted
	// fetch for the new selector must refresh the mirror and repository row.
	if out, err := exec.CommandContext(ctx, "git", "-C", origin, "branch", "-m", "renamed").CombinedOutput(); err != nil {
		t.Fatalf("rename default branch: %v, %s", err, out)
	}
	result := revisionReload(t, d, path, func(cfg *config.Config) {
		cfg.Revisions = config.RevisionAllowlist{repoName: {"release": "refs/heads/release/1"}}
	})
	if result.revisions != (revisionSchedule{submitted: 1, fetch: 1}) {
		t.Fatalf("added branch schedule %+v", result.revisions)
	}
	if s := d.reloadStatusSnapshot(); s.LastRevisionChange == nil || s.LastRevisionChange.Scheduling != "scheduled" {
		t.Fatalf("status %+v", s.LastRevisionChange)
	}
	if failures := revisionDrain(t, ctx, st, ix, d); len(failures) != 0 {
		t.Fatalf("added branch work failed: %v", failures)
	}
	repo, err = st.GetRepo(ctx, repoName)
	if err != nil || len(repo.IndexedRevisions) != 2 || repo.IndexedRevisions[1].Selector != "release" {
		t.Fatalf("branch publication = %+v, %v", repo, err)
	}
	branch, err := reposync.DefaultBranch(ctx, reposync.RepoDir(ix.DataDir, repoName))
	if err != nil || branch != "renamed" || repo.DefaultBranch != branch || repo.IndexedCommitHash != headCommit {
		t.Fatalf("default after fetch: mirror=%q, repo=%+v, err=%v", branch, repo, err)
	}
	releaseCommit := repo.IndexedRevisions[1].Commit
	assertRevision("releaseOnlyNeedle rev:release", releaseCommit, true)

	// Renaming the selector over the same ref needs no transfer: the queue
	// holds an index job and the rebuilt shard drops the retired selector.
	result = revisionReload(t, d, path, func(cfg *config.Config) {
		cfg.Revisions = config.RevisionAllowlist{repoName: {"stable": "refs/heads/release/1"}}
	})
	if result.revisions != (revisionSchedule{submitted: 1, index: 1}) {
		t.Fatalf("rename schedule %+v", result.revisions)
	}
	if _, err := st.ClaimJob(ctx, store.JobFetch, "revision-reconciliation"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("rename queued a transfer: %v", err)
	}
	if failures := revisionDrain(t, ctx, st, ix, d); len(failures) != 0 {
		t.Fatalf("rename work failed: %v", failures)
	}
	repo, err = st.GetRepo(ctx, repoName)
	if err != nil || repo.IndexedCommitHash != headCommit || len(repo.IndexedRevisions) != 2 || repo.IndexedRevisions[1].Selector != "stable" {
		t.Fatalf("rename publication = %+v, %v", repo, err)
	}
	assertRevision("releaseOnlyNeedle rev:stable", releaseCommit, true)
	assertRevision("defaultOnlyNeedle", headCommit, true)
	assertRetired := func(selector string) {
		t.Helper()
		_, err := searcher.Search(ctx, "releaseOnlyNeedle rev:"+selector, search.Options{})
		if err == nil || !strings.Contains(err.Error(), `revision "`+selector+`" is not indexed`) {
			t.Fatalf("expected retired selector %q, got %v", selector, err)
		}
	}
	assertRetired("release")

	// A selector that cannot be resolved publishes nothing and keeps the last
	// good index searchable.
	result = revisionReload(t, d, path, func(cfg *config.Config) {
		cfg.Revisions = config.RevisionAllowlist{repoName: {"broken": "refs/heads/missing"}}
	})
	if result.revisions != (revisionSchedule{submitted: 1, fetch: 1}) {
		t.Fatalf("unresolved selector schedule %+v", result.revisions)
	}
	if failures := revisionDrain(t, ctx, st, ix, d); len(failures) != 1 {
		t.Fatalf("unresolved selector failures = %v", failures)
	}
	if kept, err := st.GetRepo(ctx, repoName); err != nil || len(kept.IndexedRevisions) != 2 || kept.IndexedRevisions[1].Selector != "stable" {
		t.Fatalf("last good index was replaced: %+v, %v", kept, err)
	}
	assertRevision("releaseOnlyNeedle rev:stable", releaseCommit, true)

	// A later addition misses the queue. Remove all selectors before the
	// retry and take the source offline. The previous publication can still
	// be retired by rebuilding the index from the local mirror alone.
	d.st = failedRevisionSubmission{st}
	result = revisionReload(t, d, path, func(cfg *config.Config) {
		cfg.Revisions = config.RevisionAllowlist{repoName: {"stable": "refs/heads/release/1", "next": "refs/heads/next"}}
	})
	d.st = st
	if result.revisions != (revisionSchedule{remaining: 1}) {
		t.Fatalf("deferred addition schedule %+v", result.revisions)
	}
	if err := os.Rename(filepath.Join(origin, ".git"), filepath.Join(origin, ".offline")); err != nil {
		t.Fatal(err)
	}
	result = revisionReload(t, d, path, func(*config.Config) {})
	if result.revisions != (revisionSchedule{submitted: 1, index: 1}) {
		t.Fatalf("offline removal schedule %+v", result.revisions)
	}
	if failures := revisionDrain(t, ctx, st, ix, d); len(failures) != 0 {
		t.Fatalf("offline removal failed: %v", failures)
	}
	repo, err = st.GetRepo(ctx, repoName)
	if err != nil || len(repo.IndexedRevisions) != 1 || repo.IndexedCommitHash != headCommit {
		t.Fatalf("offline removal publication = %+v, %v", repo, err)
	}
	assertRevision("defaultOnlyNeedle", headCommit, true)
	assertRetired("stable")
}

// TestReloadRevisionSchedulingSurvivesPausedBuild pauses an index build across
// the reload: the accepted edit must still reach the queue, and the paused
// build must defer instead of publishing the selectors it resolved.
func TestReloadRevisionSchedulingSurvivesPausedBuild(t *testing.T) {
	if _, err := exec.LookPath("surreal"); err != nil {
		t.Skip("surreal binary not installed")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses the staging permission check")
	}
	bin, err := indexer.FindBinary()
	if err != nil {
		t.Skipf("zoekt-git-index unavailable: %v", err)
	}
	old := serveReloadDrainTimeout
	serveReloadDrainTimeout = 50 * time.Millisecond
	defer func() { serveReloadDrainTimeout = old }()
	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()
	origin := revisionOrigin(t)
	d, path, repoName := reloadRevisionFixture(t, origin)
	st := d.st
	ix := &indexer.Indexer{Snapshots: d.snapshots, Store: st, DataDir: d.snapshots.Current().Config.Server.DataDir, Bin: bin}

	if err := store.EnqueuePending(ctx, st, store.JobSync, "source", false); err != nil {
		t.Fatal(err)
	}
	if failures := revisionDrain(t, ctx, st, ix, d); len(failures) != 0 {
		t.Fatalf("initial sync and index failed: %v", failures)
	}
	if result := revisionReload(t, d, path, func(cfg *config.Config) {
		cfg.Revisions = config.RevisionAllowlist{repoName: {"release": "refs/heads/release/1"}}
	}); result.revisions != (revisionSchedule{submitted: 1, fetch: 1}) {
		t.Fatalf("branch schedule %+v", result.revisions)
	}
	if failures := revisionDrain(t, ctx, st, ix, d); len(failures) != 0 {
		t.Fatalf("branch work failed: %v", failures)
	}

	// Start an index build and hold it after it resolved the current selectors.
	entered, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	ix.AdmitDerived = func(ctx context.Context, reservation int64) error {
		if reservation != 0 {
			return nil
		}
		once.Do(func() { close(entered) })
		select {
		case <-resume:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	defer func() { ix.AdmitDerived = nil }()
	// Force the build: the published index is still current, so an ordinary
	// freshness event would stop at the reuse fence before the pause.
	if err := store.EnqueuePending(ctx, st, store.JobIndex, repoName, true); err != nil {
		t.Fatal(err)
	}
	job, err := st.ClaimJob(ctx, store.JobIndex, "revision-reconciliation")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetJobStatus(ctx, *job, store.StatusRunning, ""); err != nil {
		t.Fatal(err)
	}
	completed := make(chan error, 1)
	go func() { completed <- ix.Handle(ctx, *job) }()
	select {
	case <-entered:
	case err := <-completed:
		t.Fatalf("build exited before the pause: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	// The reload renames the selector while the build is paused. Its drain
	// timeout is advisory: the index work must already be queued.
	result := revisionReload(t, d, path, func(cfg *config.Config) {
		cfg.Revisions = config.RevisionAllowlist{repoName: {"stable": "refs/heads/release/1"}}
	})
	if result.Drain != "incomplete" || result.revisions != (revisionSchedule{submitted: 1, index: 1}) {
		t.Fatalf("paused build reload %+v", result)
	}
	close(resume)
	if err := <-completed; !store.IsDeferral(err) {
		t.Fatalf("paused build published across the reload: %v", err)
	}
	if err := st.SetJobStatus(ctx, *job, store.StatusDone, ""); err != nil {
		t.Fatal(err)
	}
	// The deferred build left the previous publication in place.
	if staged, err := st.GetRepo(ctx, repoName); err != nil || len(staged.IndexedRevisions) != 2 || staged.IndexedRevisions[1].Selector != "release" {
		t.Fatalf("deferred build published: %+v, %v", staged, err)
	}

	// The queued index republishes the edited allowlist.
	if failures := revisionDrain(t, ctx, st, ix, d); len(failures) != 0 {
		t.Fatalf("scheduled work failed: %v", failures)
	}
	repo, err := st.GetRepo(ctx, repoName)
	if err != nil || len(repo.IndexedRevisions) != 2 || repo.IndexedRevisions[1].Selector != "stable" {
		t.Fatalf("publication after a paused build = %+v, %v", repo, err)
	}
}
