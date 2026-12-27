package search

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sourcegraph/zoekt"
	"github.com/sourcegraph/zoekt/query"

	"github.com/bmeddeb/phebs/internal/analysisunit"
	"github.com/bmeddeb/phebs/internal/focusedindex"
	"github.com/bmeddeb/phebs/internal/store"
)

func TestRevisionHandoff(t *testing.T) {
	f := buildServiceSearchFixture(t)
	pins := &focusedindex.SearchGenerationPins{}
	s, err := OpenWithGenerationPins(f.indexDir, f.store, pins)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	repo := f.store.repo
	next := append(slices.Clone(repo.IndexedRevisions), store.IndexedRevision{
		Selector: "release", Branch: "refs/heads/release", Commit: repo.IndexedCommitHash,
	})
	pinned := func() bool { return pins.Pinned(repo.Name, f.search.Digest) }
	begin := func(t *testing.T) func(bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		finish, err := s.BeginRevisionChange(ctx, repo, next)
		if err != nil || finish == nil || !pinned() {
			t.Fatalf("expected pinned revision handoff: %v", err)
		}
		return finish
	}
	compile := func(t *testing.T) *compiledSearch {
		t.Helper()
		q, err := s.compile(t.Context(), "T343_NEEDLE")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(q.release)
		if !q.wholeGenerationsCurrent(t.Context(), true) {
			t.Fatal("valid handoff rejected")
		}
		return q
	}

	t.Run("abort with active reader", func(t *testing.T) {
		finish := begin(t)
		q := compile(t)
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		if other, err := s.BeginRevisionChange(canceled, repo, next); other != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled successor: %v", err)
		}
		finish(false)
		if !q.wholeGenerationsCurrent(t.Context(), true) || !pinned() {
			t.Fatal("unchanged reader discarded on clean abort")
		}
		q.release()
		if pinned() {
			t.Fatal("pin survived final reader")
		}
	})

	t.Run("revoke during handoff", func(t *testing.T) {
		defer begin(t)(false)
		q := compile(t)
		s.Visible = func(context.Context) func(store.Repo) bool { return func(store.Repo) bool { return false } }
		defer func() { s.Visible = nil }()
		if q.wholeGenerationsCurrent(t.Context(), true) {
			t.Fatal("revoked reader remained visible")
		}
	})

	t.Run("failed fill", func(t *testing.T) {
		finish := begin(t)
		q := compile(t)
		// Signal a commit without installing the promised new generation.
		// Starting the next edit waits for the failed fill to finish.
		finish(true)
		begin(t)(false)
		if q.wholeGenerationsCurrent(t.Context(), true) {
			t.Fatal("failed reader remained usable")
		}
		q.release()
		if pinned() {
			t.Fatal("failed fill leaked a pin")
		}
	})

	t.Run("identity fences", func(t *testing.T) {
		defer begin(t)(false)
		q := compile(t)
		for _, change := range []func(*store.Repo){
			func(r *store.Repo) { r.Deleting = true },
			func(r *store.Repo) {
				r.IndexedAnalysisUnit = &analysisunit.State{SearchIndexPosture: analysisunit.SearchIndexFocused}
			},
			func(r *store.Repo) {
				r.IndexedCommitHash = strings.Repeat("a", 40)
				r.IndexedRevisions = slices.Clone(r.IndexedRevisions)
				r.IndexedRevisions[0].Commit = r.IndexedCommitHash
			},
		} {
			change(&f.store.repo)
			if q.wholeGenerationsCurrent(t.Context(), true) {
				t.Fatalf("accepted changed repository: %+v", f.store.repo)
			}
			f.store.repo = repo
		}
		refuse := func() {
			t.Helper()
			if q.wholeGenerationsCurrent(t.Context(), true) {
				t.Fatal("in-flight query accepted changed identity")
			}
			if result, err := s.Search(t.Context(), "T343_NEEDLE", Options{}); result != nil || !errors.Is(err, ErrWholeGenerationChanged) {
				t.Fatalf("fresh search with changed identity: %+v, %v", result, err)
			}
		}
		marker := filepath.Join(f.indexDir, focusedindex.PublishingName(repo.Name))
		if err := os.WriteFile(marker, []byte(repo.Name+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		refuse()
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
		controls, err := focusedindex.ReadSearchGenerationControls(t.Context(), f.indexDir, repo.Name, f.search.Digest)
		if err != nil {
			t.Fatal(err)
		}
		changed := time.Now().Add(time.Second)
		if err := os.Chtimes(filepath.Join(controls.Directory, "generation.json"), changed, changed); err != nil {
			t.Fatal(err)
		}
		refuse()
	})
}

type crossingShard struct {
	zoekt.Searcher
	once    sync.Once
	publish func()
}

func (m *crossingShard) Search(ctx context.Context, q query.Q, options *zoekt.SearchOptions) (*zoekt.SearchResult, error) {
	m.once.Do(m.publish)
	return m.Searcher.Search(ctx, q, options)
}

// Reproduce a query which bound the flat reader just before a revision
// change. Detach only the old path during the shard read, leaving the real
// immutable inodes and the directory watcher untouched.
func TestRevisionHandoffAcrossFlatRead(t *testing.T) {
	for _, mode := range []string{"search", "stream", "partial"} {
		t.Run(mode, func(t *testing.T) { checkHandoffAcrossFlatRead(t, mode) })
	}
}

func checkHandoffAcrossFlatRead(t *testing.T, mode string) {
	f := buildServiceSearchFixture(t)
	repo := f.store.repo
	s, err := OpenWithGenerationPins(f.indexDir, f.store, &focusedindex.SearchGenerationPins{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.whole.invalidateShared(repo.Name, repo.IndexedRevisions)
	q, err := s.compile(t.Context(), "T343_NEEDLE")
	if err != nil {
		t.Fatal(err)
	}
	defer q.release()
	shard := &q.whole[0].searcher.(*staticFocusedSearcher).shards[0]
	alias := filepath.Join(t.TempDir(), "old")
	if err := os.Symlink(f.indexDir, alias); err != nil {
		t.Fatal(err)
	}
	shard.path = filepath.Join(alias, shard.name)
	next := append(slices.Clone(repo.IndexedRevisions), store.IndexedRevision{Selector: "stable", Branch: "release", Commit: repo.IndexedCommitHash})
	var finish func(bool)
	var transitionErr error
	publish := func() {
		finish, transitionErr = s.BeginRevisionChange(t.Context(), repo, next)
		if transitionErr == nil {
			transitionErr = os.Remove(alias)
		}
	}
	if mode != "partial" {
		shard.searcher = &crossingShard{Searcher: shard.searcher, publish: publish}
	}
	defer func() {
		if finish != nil {
			finish(false)
		}
	}()
	if mode == "search" {
		result, err := s.Search(t.Context(), "T343_NEEDLE", Options{})
		if transitionErr != nil || finish == nil || err != nil || len(result.Files) != 2 {
			t.Fatalf("handoff=%v query=%v result=%v", transitionErr, err, result)
		}
		return
	}
	next = slices.Clone(repo.IndexedRevisions)
	next[0].Commit = strings.Repeat("b", 40)
	delivered := 0
	_, err = s.Stream(t.Context(), "T343_NEEDLE", Options{}, func(batch *Result) {
		delivered += len(batch.Files)
		if mode == "partial" && finish == nil {
			// Lose the flat binding after delivery but before the final fence.
			publish()
			q.whole[0].invalidate()
		}
	})
	if transitionErr != nil || finish == nil || delivered != 2 ||
		(mode == "stream" && err != nil) || (mode == "partial" && !errors.Is(err, ErrWholeGenerationChanged)) {
		t.Fatalf("handoff=%v stream=%v delivered=%d", transitionErr, err, delivered)
	}
}
