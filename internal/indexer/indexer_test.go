package indexer_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/analysisunit"
	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/focusedindex"
	"github.com/bmeddeb/phebs/internal/indexer"
	"github.com/bmeddeb/phebs/internal/repowork"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/sync"
)

// TestMain ensures a zoekt-git-index binary exists: discovery first, else a
// one-off module-aware build into a temp dir (cached by the go build cache).
func TestMain(m *testing.M) {
	os.Exit(runTestMain(m))
}

func runTestMain(m *testing.M) int {
	if _, err := indexer.FindBinary(); err != nil {
		dir, err := os.MkdirTemp("", "phebs-zoekt")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer func() { _ = os.RemoveAll(dir) }()
		bin := filepath.Join(dir, "zoekt-git-index")
		out, err := exec.Command("go", "build", "-o", bin,
			"github.com/sourcegraph/zoekt/cmd/zoekt-git-index").CombinedOutput()
		if err != nil {
			fmt.Fprintf(os.Stderr, "build zoekt-git-index: %v\n%s", err, out)
			return 1
		}
		_ = os.Setenv("PHEBS_ZOEKT_GIT_INDEX", bin)
	}
	if _, err := focusedindex.FindBinary(); err != nil {
		dir, err := os.MkdirTemp("", "phebs-focused-index")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer func() { _ = os.RemoveAll(dir) }()
		bin := filepath.Join(dir, "phebs-focused-index")
		out, err := exec.Command("go", "build", "-o", bin,
			"github.com/bmeddeb/phebs/cmd/phebs-focused-index").CombinedOutput()
		if err != nil {
			fmt.Fprintf(os.Stderr, "build phebs-focused-index: %v\n%s", err, out)
			return 1
		}
		_ = os.Setenv("PHEBS_FOCUSED_INDEX", bin)
	}
	return m.Run()
}

func TestCeremonyExpectedChildDigestsAreEnforcedAtDiscovery(t *testing.T) {
	wrong := "sha256:" + strings.Repeat("0", 64)
	for _, test := range []struct {
		name string
		env  string
		find func() (string, error)
	}{
		{name: "zoekt", env: "PHEBS_ZOEKT_GIT_INDEX_SHA256", find: indexer.FindBinary},
		{name: "focused", env: "PHEBS_FOCUSED_INDEX_SHA256", find: focusedindex.FindBinary},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv(test.env, wrong)
			if _, err := test.find(); err == nil || !strings.Contains(err.Error(), "identity") {
				t.Fatalf("wrong expected digest error = %v", err)
			}
		})
	}
}

func gitc(t *testing.T, dir string, args ...string) string {
	t.Helper()
	full := append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-C", dir}, args...)
	out, err := exec.Command("git", full...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// fixture builds an origin repo, mirrors it into dataDir, and upserts the row.
func fixture(t *testing.T, ctx context.Context, st store.Store, dataDir string) (name, head string) {
	t.Helper()
	origin := t.TempDir()
	gitc(t, origin, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(origin, "main.go"),
		[]byte("package main\n\nfunc phebsNeedle() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitc(t, origin, "add", ".")
	gitc(t, origin, "commit", "-m", "one")

	name, err := sync.RepoName("file://" + origin)
	if err != nil {
		t.Fatal(err)
	}
	if err := sync.Mirror(ctx, "file://"+origin, sync.RepoDir(dataDir, name)); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertRepo(ctx, store.Repo{Name: name, CloneURL: "file://" + origin}); err != nil {
		t.Fatal(err)
	}
	return name, gitc(t, origin, "rev-parse", "HEAD")
}

func newIndexer(t *testing.T, ctx context.Context) (*indexer.Indexer, store.Store, string) {
	t.Helper()
	if _, err := exec.LookPath("surreal"); err != nil {
		t.Skip("surreal binary not installed")
	}
	dataDir := t.TempDir()
	st, err := store.OpenLocalMemory(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	bin, err := indexer.FindBinary()
	if err != nil {
		t.Fatal(err)
	}
	focusedBin, err := focusedindex.FindBinary()
	if err != nil {
		t.Fatal(err)
	}
	return &indexer.Indexer{Snapshots: config.NewSnapshots(&config.Config{}),
		DataDir: dataDir, Bin: bin, FocusedBin: focusedBin, Store: st,
	}, st, dataDir
}

func shardCount(t *testing.T, dataDir string) int {
	t.Helper()
	shards, err := filepath.Glob(filepath.Join(dataDir, "index", "*.zoekt"))
	if err != nil {
		t.Fatal(err)
	}
	return len(shards)
}

type failIndexedStore struct{ store.Store }

func (failIndexedStore) SetRepoIndexed(context.Context, string, string, time.Time) error {
	return errors.New("injected index state failure")
}

func (failIndexedStore) SetRepoIndexedRevisions(context.Context, string, string, []store.IndexedRevision, time.Time) error {
	return errors.New("injected index state failure")
}

func (failIndexedStore) SetRepoIndexedState(context.Context, string, string, []store.IndexedRevision, *analysisunit.State, time.Time) error {
	return errors.New("injected index state failure")
}

type commitThenLoseResponseStore struct {
	store.Store
	committed      bool
	failNextReload bool
}

func (s *commitThenLoseResponseStore) SetRepoIndexedState(
	ctx context.Context,
	name,
	defaultCommit string,
	revisions []store.IndexedRevision,
	unit *analysisunit.State,
	at time.Time,
) error {
	if s.committed {
		return s.Store.SetRepoIndexedState(ctx, name, defaultCommit, revisions, unit, at)
	}
	if err := s.Store.SetRepoIndexedState(ctx, name, defaultCommit, revisions, unit, at); err != nil {
		return err
	}
	s.committed = true
	s.failNextReload = true
	return errors.New("injected lost index-state response")
}

func (s *commitThenLoseResponseStore) GetRepo(
	ctx context.Context, name string,
) (*store.Repo, error) {
	if s.failNextReload {
		s.failNextReload = false
		return nil, errors.New("injected ambiguity reload failure")
	}
	return s.Store.GetRepo(ctx, name)
}

type indexLogStore struct {
	store.Store
	repo store.Repo
}

func (s *indexLogStore) GetRepo(_ context.Context, name string) (*store.Repo, error) {
	if name != s.repo.Name {
		return nil, store.ErrNotFound
	}
	repo := s.repo
	return &repo, nil
}

func (s *indexLogStore) SetRepoIndexedRevisions(_ context.Context, name, defaultCommit string, revisions []store.IndexedRevision, at time.Time) error {
	return s.SetRepoIndexedState(
		context.Background(), name, defaultCommit, revisions, nil, at,
	)
}

func (s *indexLogStore) SetRepoIndexedState(
	_ context.Context,
	name,
	defaultCommit string,
	revisions []store.IndexedRevision,
	unit *analysisunit.State,
	at time.Time,
) error {
	if name != s.repo.Name {
		return store.ErrNotFound
	}
	s.repo.IndexedCommitHash = defaultCommit
	s.repo.IndexedRevisions = append([]store.IndexedRevision(nil), revisions...)
	s.repo.IndexedAnalysisUnit = analysisunit.CloneState(unit)
	s.repo.IndexedAt = &at
	return nil
}

func TestIndexStateFailureRemovesUncommittedShard(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	ix, st, dataDir := newIndexer(t, ctx)
	name, _ := fixture(t, ctx, st, dataDir)
	ix.Store = failIndexedStore{Store: st}

	err := ix.Index(ctx, store.Repo{Name: name}, false)
	if err == nil || !strings.Contains(err.Error(), "injected index state failure") {
		t.Fatalf("Index error = %v, want injected store failure", err)
	}
	if got := shardCount(t, dataDir); got != 0 {
		t.Fatalf("shards after failed state commit = %d, want 0", got)
	}
	if got := len(repositoryGenerationStamps(t, dataDir)); got != 0 {
		t.Fatalf("repository generation artifacts after failed state commit = %d, want 0", got)
	}
	repo, getErr := st.GetRepo(ctx, name)
	if getErr != nil {
		t.Fatal(getErr)
	}
	if repo.IndexedCommitHash != "" {
		t.Fatalf("indexed hash after failed state commit = %q, want empty", repo.IndexedCommitHash)
	}
}

func TestWholeIndexLostCommitResponsePreservesMarkerForRetryRecovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	ix, st, dataDir := newIndexer(t, ctx)
	name, _ := fixture(t, ctx, st, dataDir)
	if err := ix.Index(ctx, store.Repo{Name: name}, false); err != nil {
		t.Fatal(err)
	}

	repo, err := st.GetRepo(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	origin := strings.TrimPrefix(repo.CloneURL, "file://")
	if err := os.WriteFile(
		filepath.Join(origin, "main.go"),
		[]byte("package main\n\nfunc replacementNeedle() {}\n"), 0o644,
	); err != nil {
		t.Fatal(err)
	}
	gitc(t, origin, "add", "main.go")
	gitc(t, origin, "commit", "-m", "replacement")
	if err := sync.Mirror(ctx, repo.CloneURL, sync.RepoDir(dataDir, name)); err != nil {
		t.Fatal(err)
	}

	lost := &commitThenLoseResponseStore{Store: st}
	ix.Store = lost
	err = ix.Index(ctx, *repo, false)
	if err == nil || !strings.Contains(err.Error(), "injected ambiguity reload failure") {
		t.Fatalf("ambiguous index error = %v", err)
	}
	indexDir := filepath.Join(dataDir, "index")
	if !focusedindex.IsPublishing(indexDir, name) {
		t.Fatal("ambiguous whole publication lost its recovery marker")
	}
	committed, err := st.GetRepo(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	root, err := focusedindex.ReadSearchGenerationRoot(indexDir, name)
	if err != nil || !reflect.DeepEqual(root.Current.Revisions, committed.IndexedRevisions) {
		t.Fatalf("pending root/store = %+v/%+v, %v", root, committed.IndexedRevisions, err)
	}

	if err := ix.Index(ctx, *committed, false); err != nil {
		t.Fatalf("retry recovery: %v", err)
	}
	if focusedindex.IsPublishing(indexDir, name) {
		t.Fatal("retry recovery left publication marker")
	}
	if _, err := focusedindex.ValidateRepositorySearchGeneration(
		ctx, indexDir, name, committed.IndexedRevisions,
	); err != nil {
		t.Fatalf("validate recovered generation: %v", err)
	}
}

func TestFocusedChildFailurePreservesOldPublicationAndStateFailureCleansNew(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	ix, st, dataDir := newIndexer(t, ctx)
	name, _ := fixture(t, ctx, st, dataDir)
	scope := analysisunit.Scope{
		Repository: name, Name: "service", Primary: []string{"main.go"},
	}
	ix.AnalysisUnits = map[string]analysisunit.Scope{name: scope}
	repo, err := st.GetRepo(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := ix.Index(ctx, *repo, false); err != nil {
		t.Fatal(err)
	}
	committed, err := st.GetRepo(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	before := shardStamps(t, dataDir)
	t.Setenv("PHEBS_FOCUSED_INJECT_FAILURE", "1")
	if err := ix.Index(ctx, *committed, true); err == nil {
		t.Fatal("injected focused child failure succeeded")
	}
	afterFailure, err := st.GetRepo(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if !analysisunit.EqualState(
		afterFailure.IndexedAnalysisUnit, committed.IndexedAnalysisUnit,
	) || !reflect.DeepEqual(shardStamps(t, dataDir), before) {
		t.Fatal("focused child failure changed committed state or old publication")
	}

	t.Setenv("PHEBS_FOCUSED_INJECT_FAILURE", "")
	changed := scope
	changed.Name = "replacement"
	ix.AnalysisUnits[name] = changed
	ix.Store = failIndexedStore{Store: st}
	if err := ix.Index(ctx, *afterFailure, false); err == nil ||
		!strings.Contains(err.Error(), "injected index state failure") {
		t.Fatalf("focused state failure = %v", err)
	}
	if got := shardCount(t, dataDir); got != 0 {
		t.Fatalf("focused shards after failed state commit = %d, want 0", got)
	}
	if _, err := os.Lstat(filepath.Join(
		dataDir, "index", focusedindex.ManifestName(name),
	)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("focused manifest survived failed state commit: %v", err)
	}
	cleared, err := st.GetRepo(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if cleared.IndexedCommitHash != "" || cleared.IndexedAnalysisUnit != nil {
		t.Fatalf("focused state survived failed commit: %+v", cleared)
	}
}

func TestIndexVerboseForwardsChildOutputOnlyWhenEnabled(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	origin := t.TempDir()
	gitc(t, origin, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(origin, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitc(t, origin, "add", ".")
	gitc(t, origin, "commit", "-m", "one")

	name, err := sync.RepoName("file://" + origin)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	if err := sync.Mirror(ctx, "file://"+origin, sync.RepoDir(dataDir, name)); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "verbose-indexer")
	realBin, err := indexer.FindBinary()
	if err != nil {
		t.Fatal(err)
	}
	wrapper := "#!/bin/sh\nprintf 'wrapper-child-marker\\n'\nexec " + realBin + " \"$@\"\n"
	if err := os.WriteFile(bin, []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}

	for _, verbose := range []bool{false, true} {
		t.Run(fmt.Sprintf("verbose=%t", verbose), func(t *testing.T) {
			var logs bytes.Buffer
			st := &indexLogStore{repo: store.Repo{Name: name}}
			ix := &indexer.Indexer{Snapshots: config.NewSnapshots(&config.Config{}),
				DataDir: dataDir,
				Bin:     bin,
				Store:   st,
				Verbose: verbose,
				Logger:  log.New(&logs, "", 0),
			}
			if err := ix.Index(ctx, st.repo, true); err != nil {
				t.Fatal(err)
			}
			hasMarker := strings.Contains(logs.String(), "wrapper-child-marker")
			if hasMarker != verbose {
				t.Fatalf("child marker present = %t, want %t; logs=%q", hasMarker, verbose, logs.String())
			}
			hasParentPhase := strings.Contains(logs.String(), "starting zoekt-git-index")
			if hasParentPhase != verbose {
				t.Fatalf("parent phase present = %t, want %t; logs=%q", hasParentPhase, verbose, logs.String())
			}
		})
	}
}

func TestIndexRevalidatesExpectedChildDigestBeforeLaunch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	origin := t.TempDir()
	gitc(t, origin, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(origin, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitc(t, origin, "add", ".")
	gitc(t, origin, "commit", "-m", "one")
	name, err := sync.RepoName("file://" + origin)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	if err := sync.Mirror(ctx, "file://"+origin, sync.RepoDir(dataDir, name)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "zoekt-git-index")
	original := []byte("#!/bin/sh\nexit 0\n")
	if err := os.WriteFile(path, original, 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(original)
	expectedSHA256 := "sha256:" + hex.EncodeToString(sum[:])
	marker := filepath.Join(t.TempDir(), "replacement-ran")
	t.Setenv("T4013_REPLACEMENT_MARKER", marker)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n: > \"$T4013_REPLACEMENT_MARKER\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	st := &indexLogStore{repo: store.Repo{Name: name}}
	ix := &indexer.Indexer{Snapshots: config.NewSnapshots(&config.Config{}),
		DataDir: dataDir, Bin: path, BinSHA256: expectedSHA256, Store: st,
	}
	if err := ix.Index(ctx, st.repo, true); err == nil || !strings.Contains(err.Error(), "identity before launch") {
		t.Fatalf("replacement indexer error = %v", err)
	}
	if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("replacement indexer ran: %v", err)
	}
}

// T3.1 AC: index a synced mirror through the job system; a shard appears and
// the repo row records the indexed commit.
func TestIndexViaJob(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	ix, st, dataDir := newIndexer(t, ctx)
	name, head := fixture(t, ctx, st, dataDir)

	if _, err := st.CreateJob(ctx, store.JobIndex, name); err != nil {
		t.Fatal(err)
	}
	job, err := st.ClaimJob(ctx, store.JobIndex, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := ix.Handle(ctx, *job); err != nil {
		t.Fatalf("Handle: %v", err)
	}

	if n := shardCount(t, dataDir); n == 0 {
		t.Error("no shard files under $DATA/index")
	}
	repo, err := st.GetRepo(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if repo.IndexedCommitHash != head || repo.IndexedAt == nil || repo.LatestJobStatus != "done" {
		t.Errorf("repo state = %+v, want indexed at %s", repo, head)
	}
	searchGeneration, err := focusedindex.ValidateRepositorySearchGeneration(
		ctx, filepath.Join(dataDir, "index"), name, repo.IndexedRevisions,
	)
	if err != nil {
		t.Fatalf("validate repository search generation: %v", err)
	}
	if searchGeneration.SourceGenerationDigest == "" ||
		searchGeneration.PhysicalRoot.ManifestDigest == "" {
		t.Fatalf("incomplete repository search generation: %+v", searchGeneration)
	}
}

// shardStamps maps shard file → mtime, to prove a no-op touched nothing.
func shardStamps(t *testing.T, dataDir string) map[string]time.Time {
	t.Helper()
	shards, err := filepath.Glob(filepath.Join(dataDir, "index", "*.zoekt"))
	if err != nil {
		t.Fatal(err)
	}
	stamps := map[string]time.Time{}
	for _, s := range shards {
		fi, err := os.Stat(s)
		if err != nil {
			t.Fatal(err)
		}
		stamps[s] = fi.ModTime()
	}
	return stamps
}

func repositoryGenerationStamps(
	t *testing.T,
	dataDir string,
) map[string]time.Time {
	t.Helper()
	patterns := []string{"phebs-source-*", "phebs-search-*"}
	stamps := map[string]time.Time{}
	for _, pattern := range patterns {
		paths, err := filepath.Glob(filepath.Join(dataDir, "index", pattern))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			stamps[path] = info.ModTime()
		}
	}
	return stamps
}

// Regression: a force bit persisted on an index job must reach Handle and
// rebuild the shard even when HEAD is unchanged.
func TestForceReindexViaJobRebuilds(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	ix, st, dataDir := newIndexer(t, ctx)
	name, head := fixture(t, ctx, st, dataDir)

	// first index establishes the shard + recorded commit
	if err := ix.Index(ctx, store.Repo{Name: name}, false); err != nil {
		t.Fatal(err)
	}
	before := shardStamps(t, dataDir)
	if len(before) == 0 {
		t.Fatal("no shard after first index")
	}
	time.Sleep(1100 * time.Millisecond) // distinguishable mtime

	// simulate POST /api/reindex {force:true}: enqueue/upgrade, then drain
	if _, err := st.EnqueuePending(ctx, store.JobIndex, name, true); err != nil {
		t.Fatal(err)
	}
	job, err := st.ClaimJob(ctx, store.JobIndex, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := ix.Handle(ctx, *job); err != nil { // HEAD unchanged since first index
		t.Fatalf("Handle: %v", err)
	}

	rebuilt := false
	for s, mt := range shardStamps(t, dataDir) {
		if !mt.Equal(before[s]) {
			rebuilt = true
		}
	}
	if !rebuilt {
		t.Error("force reindex via job did not rebuild the shard (HEAD unchanged, zoekt skipped)")
	}
	repo, _ := st.GetRepo(ctx, name)
	if repo.IndexedCommitHash != head {
		t.Errorf("indexed hash = %q, want re-recorded %q", repo.IndexedCommitHash, head)
	}
}

// T3.2 AC: reindexing an unchanged HEAD is a no-op in <100ms that leaves
// shards untouched; force rebuilds anyway.
func TestShortCircuitAndForce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	ix, st, dataDir := newIndexer(t, ctx)
	name, _ := fixture(t, ctx, st, dataDir)

	repo, _ := st.GetRepo(ctx, name)
	if err := ix.Index(ctx, *repo, false); err != nil {
		t.Fatal(err)
	}
	before := shardStamps(t, dataDir)
	generationBefore := repositoryGenerationStamps(t, dataDir)
	if len(before) == 0 {
		t.Fatal("no shards after first index")
	}
	if len(generationBefore) < 3 {
		t.Fatalf("repository generation artifacts = %d, want roots and member", len(generationBefore))
	}
	admissions := 0
	ix.AdmitDerived = func(context.Context, int64) error {
		admissions++
		return nil
	}

	repo, _ = st.GetRepo(ctx, name) // re-read: row now carries indexed_commit_hash
	start := time.Now()
	if err := ix.Index(ctx, *repo, false); err != nil {
		t.Fatal(err)
	}
	if noop := time.Since(start); noop > 100*time.Millisecond {
		t.Errorf("no-op reindex took %v, want <100ms", noop)
	}
	for s, mt := range shardStamps(t, dataDir) {
		if !mt.Equal(before[s]) {
			t.Errorf("no-op touched shard %s", s)
		}
	}
	if after := repositoryGenerationStamps(t, dataDir); !reflect.DeepEqual(after, generationBefore) {
		t.Fatalf("no-op touched repository generation: before=%v after=%v", generationBefore, after)
	}
	if admissions != 0 {
		t.Fatalf("no-op performed %d derived admissions", admissions)
	}
	wantAdmission := errors.New("disk pressure")
	ix.AdmitDerived = func(context.Context, int64) error {
		admissions++
		return wantAdmission
	}
	if err := ix.Index(ctx, *repo, true); !errors.Is(err, wantAdmission) {
		t.Fatalf("pressure refusal = %v, want %v", err, wantAdmission)
	}
	if after := repositoryGenerationStamps(t, dataDir); !reflect.DeepEqual(after, generationBefore) {
		t.Fatalf("refused admission touched generation: before=%v after=%v", generationBefore, after)
	}
	ix.AdmitDerived = func(context.Context, int64) error {
		admissions++
		return nil
	}

	time.Sleep(1100 * time.Millisecond) // ensure a distinguishable shard mtime
	if err := ix.Index(ctx, *repo, true); err != nil {
		t.Fatalf("forced: %v", err)
	}
	rebuilt := false
	for s, mt := range shardStamps(t, dataDir) {
		if !mt.Equal(before[s]) {
			rebuilt = true
		}
	}
	if !rebuilt {
		t.Error("force did not rebuild any shard")
	}
	// The refused force performs only the zero-byte watermark probe. The
	// successful force then performs that probe plus the census-derived
	// replacement reservation.
	if admissions != 3 {
		t.Fatalf("forced/refused rebuild admissions = %d, want 3", admissions)
	}
}

func TestAnalysisUnitScopeChangeRebuildsSameHead(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	ix, st, dataDir := newIndexer(t, ctx)
	name, _ := fixture(t, ctx, st, dataDir)
	firstScope := analysisunit.Scope{
		Repository: name,
		Name:       "service",
		Primary:    []string{"main.go"},
	}
	ix.AnalysisUnits = map[string]analysisunit.Scope{name: firstScope}
	repo, err := st.GetRepo(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := ix.Index(ctx, *repo, false); err != nil {
		t.Fatal(err)
	}
	first, err := st.GetRepo(ctx, name)
	if err != nil || first.IndexedAnalysisUnit == nil {
		t.Fatalf("first unit state = %+v, %v", first, err)
	}
	firstDigest := first.IndexedAnalysisUnit.Digest
	before := shardStamps(t, dataDir)

	time.Sleep(1100 * time.Millisecond)
	changedScope := firstScope
	changedScope.Name = "renamed-service"
	ix.AnalysisUnits[name] = changedScope
	if err := ix.Index(ctx, *first, false); err != nil {
		t.Fatal(err)
	}
	changed, err := st.GetRepo(ctx, name)
	if err != nil || changed.IndexedAnalysisUnit == nil ||
		changed.IndexedAnalysisUnit.Digest == firstDigest {
		t.Fatalf("changed unit state = %+v, %v", changed, err)
	}
	rebuilt := false
	for shard, modified := range shardStamps(t, dataDir) {
		if !modified.Equal(before[shard]) {
			rebuilt = true
		}
	}
	if !rebuilt {
		t.Fatal("scope-only change did not rebuild the index")
	}

	delete(ix.AnalysisUnits, name)
	if err := ix.Index(ctx, *changed, false); err != nil {
		t.Fatal(err)
	}
	whole, err := st.GetRepo(ctx, name)
	if err != nil || whole.IndexedAnalysisUnit != nil {
		t.Fatalf("removed unit state = %+v, %v", whole, err)
	}
}

func TestWholeToFocusedCommitReleasesSearchGenerationRoot(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	ix, st, dataDir := newIndexer(t, ctx)
	name, _ := fixture(t, ctx, st, dataDir)
	if err := ix.Index(ctx, store.Repo{Name: name}, false); err != nil {
		t.Fatal(err)
	}
	indexDir := filepath.Join(dataDir, "index")
	rootPath := filepath.Join(indexDir, focusedindex.SearchGenerationRootName(name))
	if _, err := os.Lstat(rootPath); err != nil {
		t.Fatalf("whole-search root is absent: %v", err)
	}

	ix.AnalysisUnits = map[string]analysisunit.Scope{name: {
		Repository: name, Name: "service", Primary: []string{"main.go"},
	}}
	repo, err := st.GetRepo(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := ix.Index(ctx, *repo, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(rootPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("focused commit retained whole-search root: %v", err)
	}

	pins := &focusedindex.SearchGenerationPins{}
	cursor := ""
	for turn := 0; turn < 64; turn++ {
		result, sweepErr := focusedindex.SweepSearchGenerationLifecycle(
			ctx, indexDir, time.Now().Add(30*24*time.Hour), cursor, pins, 16,
		)
		if sweepErr != nil {
			t.Fatal(sweepErr)
		}
		cursor = result.Cursor
		generations, globErr := filepath.Glob(filepath.Join(
			focusedindex.SearchGenerationRootDirectory(indexDir), "*", "*",
		))
		if globErr != nil {
			t.Fatal(globErr)
		}
		if len(generations) == 0 {
			return
		}
	}
	t.Fatal("focused posture left immutable whole-search generations rooted")
}

type analysisUnitReconcileStore struct {
	store.Store
	repositories []store.Repo
	enqueued     []store.Job
}

func (s *analysisUnitReconcileStore) ListRepos(context.Context) ([]store.Repo, error) {
	return append([]store.Repo(nil), s.repositories...), nil
}

func (s *analysisUnitReconcileStore) EnqueuePending(
	_ context.Context,
	kind store.JobKind,
	target string,
	force bool,
) (*store.Job, error) {
	job := store.Job{Kind: kind, Target: target, Force: force}
	s.enqueued = append(s.enqueued, job)
	return &job, nil
}

func TestReconcileAnalysisUnitsQueuesOnlyStateChanges(t *testing.T) {
	scope := analysisunit.Scope{
		Repository: "example.com/repo",
		Name:       "service",
		Primary:    []string{"service/src"},
	}
	matching, err := scope.State()
	if err != nil {
		t.Fatal(err)
	}
	stale := analysisunit.CloneState(matching)
	stale.Name = "old"
	stale.Digest = "sha256:" + strings.Repeat("0", 64)
	testStore := &analysisUnitReconcileStore{repositories: []store.Repo{
		{Name: "example.com/whole", IndexedCommitHash: "a"},
		{Name: "example.com/repo", IndexedCommitHash: "b", IndexedAnalysisUnit: stale},
		{Name: "example.com/matching", IndexedCommitHash: "c",
			IndexedAnalysisUnit: analysisunit.CloneState(matching)},
		{Name: "example.com/removed", IndexedCommitHash: "d",
			IndexedAnalysisUnit: analysisunit.CloneState(matching)},
		{Name: "example.com/deleting", IndexedCommitHash: "e",
			IndexedAnalysisUnit: stale, Deleting: true},
	}}
	matchingScope := scope
	matchingScope.Repository = "example.com/matching"
	matchingState, err := matchingScope.State()
	if err != nil {
		t.Fatal(err)
	}
	testStore.repositories[2].IndexedAnalysisUnit = matchingState

	count, err := indexer.ReconcileAnalysisUnits(
		t.Context(), testStore, map[string]analysisunit.Scope{
			scope.Repository:         scope,
			matchingScope.Repository: matchingScope,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 || len(testStore.enqueued) != 2 {
		t.Fatalf("enqueued = %+v, count=%d", testStore.enqueued, count)
	}
	if testStore.enqueued[0].Target != "example.com/repo" ||
		!testStore.enqueued[0].Force ||
		testStore.enqueued[1].Target != "example.com/removed" ||
		!testStore.enqueued[1].Force {
		t.Fatalf("unexpected rebuild jobs: %+v", testStore.enqueued)
	}
}

// classifyChild: SIGKILL → oom, integrity text → corrupt-shard, else generic.
func TestClassifyChild(t *testing.T) {
	killed := exec.Command("sh", "-c", "kill -KILL $$")
	killErr := killed.Run()
	if killErr == nil {
		t.Fatal("expected SIGKILL failure")
	}

	tests := []struct {
		name   string
		raw    error
		output string
		want   store.ErrClass
	}{
		{"sigkill is oom", killErr, "", store.ClassOOM},
		{"corrupt output", os.ErrInvalid, "shard file corrupt", store.ClassCorrupt},
		{"checksum output", os.ErrInvalid, "checksum mismatch in shard", store.ClassCorrupt},
		{"anything else", os.ErrInvalid, "some other failure", store.ClassGeneric},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := indexer.ClassifyChildForTest(tt.raw, tt.output)
			if got := store.Classify(err); got != tt.want {
				t.Errorf("class = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestIndexMissingRepoIsIgnored(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	ix, _, _ := newIndexer(t, ctx)

	err := ix.Index(ctx, store.Repo{Name: "github.com/no/such"}, false)
	if err != nil {
		t.Errorf("err = %v, want deleted repo job ignored", err)
	}
}

func TestHandleDeletingRepoDoesNotTouchMirror(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	ix, st, dataDir := newIndexer(t, ctx)
	name, _ := fixture(t, ctx, st, dataDir)
	if err := st.SetRepoDeleting(ctx, name, true); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(sync.RepoDir(dataDir, name)); err != nil {
		t.Fatal(err)
	}
	if err := ix.Handle(ctx, store.Job{Target: name}); err != nil {
		t.Errorf("Handle deleting repo: %v", err)
	}
}

func TestCanceledIndexChildIsNotClassifiedOOM(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	ix, st, dataDir := newIndexer(t, ctx)
	name, _ := fixture(t, ctx, st, dataDir)

	bin := filepath.Join(t.TempDir(), "busy-indexer")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nwhile :; do :; done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ix.Bin = bin
	runCtx, stop := context.WithCancel(ctx)
	time.AfterFunc(100*time.Millisecond, stop)
	err := ix.Index(runCtx, store.Repo{Name: name}, true)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got := store.Classify(err); got == store.ClassOOM {
		t.Errorf("canceled child classified as %q, want non-OOM", got)
	}
}

// OnIndexed (the index→candidate chain hook) fires after a successful state
// commit and on an unchanged-HEAD retry, but never on commit failure.
func TestOnIndexedChainsFreshAndCurrentCommit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	ix, st, dataDir := newIndexer(t, ctx)
	name, head := fixture(t, ctx, st, dataDir)

	var fired []string
	var reused []indexer.IndexReuseDecision
	ix.OnIndexed = func(_ context.Context, repo, commit string) error {
		fired = append(fired, repo+"@"+commit)
		return nil
	}
	ix.OnReuse = func(_ context.Context, repository, commit string, decision indexer.IndexReuseDecision) error {
		if repository != name || commit != head {
			t.Fatalf("reuse authority = %q@%q", repository, commit)
		}
		reused = append(reused, decision)
		return nil
	}
	if err := ix.Index(ctx, store.Repo{Name: name}, false); err != nil {
		t.Fatalf("index: %v", err)
	}
	if len(fired) != 1 || fired[0] != name+"@"+head || len(reused) != 0 {
		t.Fatalf("OnIndexed after fresh index = %v", fired)
	}
	// Unchanged HEAD avoids the shard rebuild but confirms/repairs the chain.
	if err := ix.Index(ctx, store.Repo{Name: name}, false); err != nil {
		t.Fatalf("short-circuit index: %v", err)
	}
	if len(fired) != 2 || fired[1] != name+"@"+head || len(reused) != 1 || reused[0] != indexer.IndexReuseCurrent {
		t.Fatalf("OnIndexed after short-circuit = %v", fired)
	}
	// A failed state commit must not fire the chain.
	ix.Store = failIndexedStore{Store: st}
	if err := ix.Index(ctx, store.Repo{Name: name}, true); err == nil {
		t.Fatal("forced index with failing state commit succeeded")
	}
	if len(fired) != 2 || len(reused) != 1 {
		t.Fatalf("OnIndexed fired despite state-commit failure: %v", fired)
	}
}

func TestOnReuseObservesPriorReactivationAfterCommittedState(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	ix, st, dataDir := newIndexer(t, ctx)
	name, headA := fixture(t, ctx, st, dataDir)
	if err := ix.Index(ctx, store.Repo{Name: name}, false); err != nil {
		t.Fatal("index A", err)
	}
	repo, err := st.GetRepo(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	origin := strings.TrimPrefix(repo.CloneURL, "file://")
	if origin == repo.CloneURL {
		t.Fatal("fixture origin is not local")
	}
	if err := os.WriteFile(filepath.Join(origin, "main.go"), []byte("package main\n\nfunc generationB() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitc(t, origin, "add", "main.go")
	gitc(t, origin, "commit", "-m", "two")
	headB := gitc(t, origin, "rev-parse", "HEAD")
	if err := sync.Mirror(ctx, repo.CloneURL, sync.RepoDir(dataDir, name)); err != nil {
		t.Fatal("mirror B", err)
	}
	if err := ix.Index(ctx, store.Repo{Name: name}, false); err != nil {
		t.Fatal("index B", err)
	}
	rootB, err := focusedindex.ReadSearchGenerationRoot(filepath.Join(dataDir, "index"), name)
	if err != nil || rootB.Prior == nil || len(rootB.Current.Revisions) != 1 || len(rootB.Prior.Revisions) != 1 ||
		rootB.Current.Revisions[0].Commit != headB || rootB.Prior.Revisions[0].Commit != headA {
		t.Fatal("A/B retained generations", rootB, err)
	}
	wantGeneration := rootB.Prior.GenerationDigest
	gitc(t, origin, "reset", "--hard", headA)
	if err := sync.Mirror(ctx, repo.CloneURL, sync.RepoDir(dataDir, name)); err != nil {
		t.Fatal("mirror return A", err)
	}

	wantErr := errors.New("injected reuse callback failure")
	calls := 0
	ix.OnReuse = func(callCtx context.Context, repository, commit string, decision indexer.IndexReuseDecision) error {
		calls++
		if repository != name || commit != headA || decision != indexer.IndexReuseReactivated {
			t.Fatalf("reuse decision = %q %q %q", repository, commit, decision)
		}
		committed, getErr := st.GetRepo(callCtx, name)
		current, rootErr := focusedindex.ReadSearchGenerationRoot(filepath.Join(dataDir, "index"), name)
		if getErr != nil || committed.IndexedCommitHash != headA || rootErr != nil ||
			current.Current.GenerationDigest != wantGeneration || focusedindex.IsPublishing(filepath.Join(dataDir, "index"), name) {
			t.Fatalf("callback preceded committed reactivation: repo=%+v root=%+v get=%v root=%v", committed, current, getErr, rootErr)
		}
		return wantErr
	}
	if err := ix.Index(ctx, store.Repo{Name: name}, false); !errors.Is(err, wantErr) {
		t.Fatalf("reactivation callback error = %v", err)
	}
	committed, err := st.GetRepo(ctx, name)
	current, rootErr := focusedindex.ReadSearchGenerationRoot(filepath.Join(dataDir, "index"), name)
	if calls != 1 || err != nil || committed.IndexedCommitHash != headA || rootErr != nil ||
		current.Current.GenerationDigest != wantGeneration || focusedindex.IsPublishing(filepath.Join(dataDir, "index"), name) {
		t.Fatalf("reactivation result calls=%d repo=%+v root=%+v get=%v root=%v", calls, committed, current, err, rootErr)
	}
}

// A post-index enqueue failure must fail the index job. Its retry sees the
// already-current shard and retries only the chain hook, preventing a lost
// candidate event without doing another expensive build.
func TestOnIndexedErrorPropagatesAndRetriesOnShortCircuit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	ix, st, dataDir := newIndexer(t, ctx)
	name, head := fixture(t, ctx, st, dataDir)

	wantErr := errors.New("injected enqueue failure")
	calls := 0
	ix.OnIndexed = func(_ context.Context, repo, commit string) error {
		calls++
		if repo != name || commit != head {
			t.Fatalf("OnIndexed(%q, %q), want (%q, %q)", repo, commit, name, head)
		}
		if calls == 1 {
			return store.WithClass(store.ClassExtract, wantErr)
		}
		return nil
	}

	err := ix.Index(ctx, store.Repo{Name: name}, false)
	if !errors.Is(err, wantErr) {
		t.Fatalf("first index error = %v, want %v", err, wantErr)
	}
	if class := store.Classify(err); class != store.ClassExtract {
		t.Fatalf("first index error class = %q, want %q", class, store.ClassExtract)
	}
	repo, err := st.GetRepo(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if repo.IndexedCommitHash != head {
		t.Fatalf("indexed commit after chain failure = %q, want %q", repo.IndexedCommitHash, head)
	}
	before := shardStamps(t, dataDir)
	if err := ix.Index(ctx, store.Repo{Name: name}, false); err != nil {
		t.Fatalf("retry index: %v", err)
	}
	if calls != 2 {
		t.Fatalf("OnIndexed calls = %d, want 2", calls)
	}
	for shard, stamp := range shardStamps(t, dataDir) {
		if !stamp.Equal(before[shard]) {
			t.Errorf("chain retry rebuilt shard %s", shard)
		}
	}
}

// A held mirror lock (e.g. a long extraction) must not park the serial index
// runner uncancellably: the lock wait honors the job context.
func TestIndexerLockWaitHonorsContext(t *testing.T) {
	dataDir := t.TempDir()
	name := "example.com/held/repo"
	dir, err := sync.SafeRepoDir(dataDir, name)
	if err != nil {
		t.Fatal(err)
	}
	unlock := repowork.Lock(dir)
	defer unlock()

	ix := &indexer.Indexer{Snapshots: config.NewSnapshots(&config.Config{}), DataDir: dataDir}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := ix.Index(ctx, store.Repo{Name: name}, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("blocked index error = %v, want context.DeadlineExceeded", err)
	}
}

// TestIndexRefusesMissingSnapshotSource keeps the dependency explicit: a
// caller that forgets to wire the configuration source gets a clear error,
// not a panic (a nil allowlist used to mean HEAD-only before PR 2).
func TestIndexRefusesMissingSnapshotSource(t *testing.T) {
	ix := &indexer.Indexer{DataDir: t.TempDir()}
	err := ix.Index(context.Background(), store.Repo{Name: "example.com/a/b"}, false)
	if err == nil || !strings.Contains(err.Error(), "no configuration snapshot source") {
		t.Fatalf("Index() error = %v, want the missing-snapshot-source refusal", err)
	}
}

// TestIndexHoldsSnapshotThroughPublication is the review regression for the
// index job: the reader acquired at Index entry must stay registered while the
// job applies the revision set it resolved, so WaitIdle cannot certify the
// old generation idle at an AdmitDerived pause before publication.
func TestIndexHoldsSnapshotThroughPublication(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	ix, st, dataDir := newIndexer(t, ctx)
	name, _ := fixture(t, ctx, st, dataDir)
	holder := config.NewSnapshots(&config.Config{})
	ix.Snapshots = holder
	waited := make(chan error, 1)
	early := make(chan struct{}, 1)
	ix.AdmitDerived = func(context.Context, int64) error {
		reload := holder.BeginReload()
		if _, err := reload.Publish(&config.Config{}); err != nil {
			reload.End()
			return err
		}
		reload.End()
		go func() { waited <- holder.WaitIdle(context.Background(), 2) }()
		select {
		case <-waited:
			early <- struct{}{}
		case <-time.After(100 * time.Millisecond):
			// Still blocked: the index job holds generation 1 through publication.
		}
		return nil
	}
	if err := ix.Index(ctx, store.Repo{Name: name}, true); err != nil {
		t.Fatalf("Index() error = %v", err)
	}
	select {
	case err := <-waited:
		if err != nil {
			t.Fatalf("WaitIdle() error = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("WaitIdle() never completed after the index job returned")
	}
	select {
	case <-early:
		t.Fatal("WaitIdle() returned while the index job was still applying its revision set")
	default:
	}
}

// TestIndexReleasesSnapshotOnEarlyError covers the failure boundary: the
// reader acquired at entry is released by the deferred call on an early
// rejection (unsafe repository name), so a reload's wait is not stuck.
func TestIndexReleasesSnapshotOnEarlyError(t *testing.T) {
	holder := config.NewSnapshots(&config.Config{})
	ix := &indexer.Indexer{DataDir: t.TempDir(), Snapshots: holder}
	if err := ix.Index(context.Background(), store.Repo{Name: "../escape"}, false); err == nil {
		t.Fatal("Index() with an unsafe repository name = nil error")
	}
	reload := holder.BeginReload()
	published, err := reload.Publish(&config.Config{})
	if err != nil {
		reload.End()
		t.Fatal(err)
	}
	reload.End()
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer waitCancel()
	if err := holder.WaitIdle(waitCtx, published.Generation); err != nil {
		t.Fatalf("WaitIdle() error = %v, want the early Index rejection to release its reader", err)
	}
}
