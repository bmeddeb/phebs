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

	"github.com/bmeddeb/phebs/internal/focusedindex"
	"github.com/bmeddeb/phebs/internal/store"
)

type headHandoffFixture struct {
	serviceSearchFixture
	s           *Searcher
	prior, next store.Repo
	priorDigest string
	bound       *compiledSearch
	stop        func()
}

// Publish A then B and use the real B -> A reactivation to change HEAD.
// Keep one query bound before the marker and block the new cache load so
// tests can exercise both sides of the store commit without timing races.
func openHeadHandoff(t *testing.T) headHandoffFixture {
	t.Helper()
	f := buildServiceSearchFixture(t)
	next := f.store.repo
	previous := advanceServiceSearchGeneration(t, f)
	prior := f.store.repo
	s, err := OpenWithGenerationPins(f.indexDir, f.store, &focusedindex.SearchGenerationPins{})
	if err != nil {
		t.Fatal(err)
	}
	stop := sync.OnceFunc(s.Close)
	t.Cleanup(stop)
	for range cap(s.whole.loadSlots) {
		s.whole.loadSlots <- struct{}{}
	}
	return headHandoffFixture{
		serviceSearchFixture: f, s: s, prior: prior, next: next,
		priorDigest: previous.Digest, stop: stop,
	}
}

func (f *headHandoffFixture) publish(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	finish, err := f.s.BeginRevisionChange(ctx, f.prior, f.next.IndexedRevisions)
	if err != nil || finish == nil {
		t.Fatalf("begin HEAD handoff: %v", err)
	}
	committed := false
	defer func() { finish(committed) }()
	f.bound, err = f.s.compile(ctx, "T419_REPLACEMENT")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.bound.release)
	ok, err := focusedindex.ReactivatePriorSearchGeneration(ctx, f.indexDir, f.prior.Name, f.next.IndexedRevisions)
	if err != nil || !ok || !f.bound.wholeGenerationsCurrent(ctx, true) {
		t.Fatalf("reader lost across publication marker: reactivated=%t err=%v", ok, err)
	}
	f.store.repo = f.next
	if err := focusedindex.FinishPublication(f.indexDir, f.prior.Name); err != nil {
		t.Fatal(err)
	}
	committed = true
}

func (f headHandoffFixture) allowLoad() {
	for range cap(f.s.whole.loadSlots) {
		<-f.s.whole.loadSlots
	}
	f.s.handoffs.warming.Wait()
}

func (f headHandoffFixture) release(t *testing.T) {
	t.Helper()
	if !f.s.generationPins.Pinned(f.prior.Name, f.priorDigest) {
		t.Fatal("prior generation retired under a bound query")
	}
	f.bound.release()
	if f.s.generationPins.Pinned(f.prior.Name, f.priorDigest) {
		t.Fatal("prior generation remained pinned after last reader")
	}
}

func TestHeadHandoffRootReplacement(t *testing.T) {
	f := openHeadHandoff(t)
	changed := errors.New("in-place mutation")
	replaced := focusedindex.ErrControlFileReplaced
	for _, tc := range []struct {
		name   string
		first  error
		second error
		want   error
		calls  int
	}{
		{"publication", replaced, nil, nil, 2},
		{"repeated replacement", replaced, replaced, replaced, 2},
		{"invalid replacement", replaced, changed, changed, 2},
		{"mutation", changed, nil, changed, 1},
		{"absent", os.ErrNotExist, nil, os.ErrNotExist, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			root, err := readHandoffRoot(t.Context(), f.indexDir, f.prior.Name,
				func(ctx context.Context, dir, name string) (focusedindex.SearchGenerationRoot, error) {
					calls++
					if calls == 1 {
						if tc.want == nil {
							f.publish(t)
						}
						return focusedindex.SearchGenerationRoot{}, tc.first
					}
					if tc.second != nil {
						return focusedindex.SearchGenerationRoot{}, tc.second
					}
					return focusedindex.ReadSearchGenerationRootContext(ctx, dir, name)
				})
			if !errors.Is(err, tc.want) || calls != tc.calls {
				t.Fatalf("got error %v after %d reads", err, calls)
			}
			if err == nil && (root.Prior == nil || root.Prior.GenerationDigest != f.priorDigest ||
				!slices.Equal(root.Current.Revisions, f.next.IndexedRevisions)) {
				t.Fatal("reread did not return the committed pair")
			}
		})
	}
}

func TestHeadHandoffRetirement(t *testing.T) {
	f := openHeadHandoff(t)
	f.publish(t)
	ctx := t.Context()
	current := f.store.repo
	f.s.Visible = func(context.Context) func(store.Repo) bool {
		return func(r store.Repo) bool { return r.IndexedCommitHash == current.IndexedCommitHash && !r.IsArchived }
	}
	// A repository scan predating the commit must authorize against the
	// fresh row, but the search still has to report the previous commit.
	stale, err := f.s.acquireHandoff(ctx, f.prior)
	if err != nil || stale == nil {
		t.Fatalf("scan spanning commit: %v", err)
	}
	stale.release()
	var hits []FileResult
	stats, scope, err := f.s.StreamScoped(ctx, ScopeSelector{Kind: ScopeAllCode}, "T419_REPLACEMENT", Options{}, func(batch *Result) {
		hits = append(hits, batch.Files...)
	})
	want := []ScopeRevision{{Repository: current.Name, Commit: f.prior.IndexedCommitHash}}
	if err != nil || stats.FileCount != 2 || len(hits) != 2 || !slices.Equal(scope.Revisions, want) {
		t.Fatalf("prior stream: stats=%+v scope=%+v err=%v", stats, scope, err)
	}
	for _, hit := range hits {
		if hit.Ref != f.prior.IndexedCommitHash {
			t.Fatalf("prior content mislabeled %q", hit.Ref)
		}
	}

	f.store.repo.IsArchived = true
	if f.bound.wholeGenerationsCurrent(ctx, true) {
		t.Fatal("reader survived authorization revocation")
	}
	if lease, err := f.s.acquireHandoff(ctx, f.prior); lease != nil || !errors.Is(err, ErrWholeGenerationChanged) {
		t.Fatalf("old scan bypassed current visibility: %v", err)
	}
	f.store.repo = current
	f.allowLoad()
	result, err := f.s.Search(ctx, "T343_NEEDLE", Options{})
	if err != nil || len(result.Files) != 2 || result.Files[0].Ref != current.IndexedCommitHash {
		t.Fatalf("new reader: result=%+v err=%v", result, err)
	}
	old, err := runBoundSearch(ctx, f.s.z, f.bound, Options{})
	if err != nil || len(old.Files) != 2 || old.Files[0].Version != f.prior.IndexedCommitHash {
		t.Fatalf("query crossing handoff: result=%+v err=%v", old, err)
	}
	f.release(t)
}

func TestHeadHandoffRefusals(t *testing.T) {
	t.Run("replaced prior shard", func(t *testing.T) {
		f := openHeadHandoff(t)
		f.publish(t)
		entry := f.bound.whole[0].entry
		shard := entry.searcher.(*staticFocusedSearcher).shards[0]
		data, err := os.ReadFile(shard.path)
		if err != nil {
			t.Fatal(err)
		}
		replacement := filepath.Join(t.TempDir(), "replacement")
		if err := os.WriteFile(replacement, data, 0600); err != nil {
			t.Fatal(err)
		}
		stamp := shard.identity.info.ModTime()
		if err := os.Chtimes(replacement, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(replacement, shard.path); err != nil {
			t.Fatal(err)
		}
		if f.bound.wholeGenerationsCurrent(t.Context(), true) {
			t.Fatal("accepted byte-identical replacement inode")
		}
		if result, err := f.s.Search(t.Context(), "T419_REPLACEMENT", Options{}); result != nil || !errors.Is(err, ErrWholeGenerationChanged) {
			t.Fatalf("new query accepted replaced shard: result=%+v err=%v", result, err)
		}
	})

	t.Run("superseded load", func(t *testing.T) {
		f := openHeadHandoff(t)
		f.publish(t)
		f.store.repo.IndexedCommitHash = strings.Repeat("f", 40)
		if f.bound.wholeGenerationsCurrent(t.Context(), true) {
			t.Fatal("accepted inconsistent durable HEAD")
		}
		f.store.repo.IndexedRevisions = slices.Clone(f.store.repo.IndexedRevisions)
		f.store.repo.IndexedRevisions[0].Commit = f.store.repo.IndexedCommitHash
		if f.bound.wholeGenerationsCurrent(t.Context(), true) {
			t.Fatal("accepted unrelated durable HEAD")
		}

		// Move the publication back to B while the load for A is queued.
		// Although B matches the original query again, its failed handoff
		// may no longer authorize that reader.
		ok, err := focusedindex.ReactivatePriorSearchGeneration(t.Context(), f.indexDir, f.prior.Name, f.prior.IndexedRevisions)
		if err != nil || !ok {
			t.Fatalf("superseding publication: reactivated=%t err=%v", ok, err)
		}
		f.store.repo = f.prior
		if err := focusedindex.FinishPublication(f.indexDir, f.prior.Name); err != nil {
			t.Fatal(err)
		}
		f.allowLoad()
		if f.bound.wholeGenerationsCurrent(t.Context(), true) {
			t.Fatal("superseded load authorized a stale lease")
		}
		f.release(t)
		result, err := f.s.Search(t.Context(), "T419_REPLACEMENT", Options{})
		if err != nil || len(result.Files) != 2 || result.Files[0].Ref != f.prior.IndexedCommitHash {
			t.Fatalf("latest publication: result=%+v err=%v", result, err)
		}
	})

	t.Run("failed validation", func(t *testing.T) {
		f := openHeadHandoff(t)
		f.publish(t)
		path := filepath.Join(f.indexDir, focusedindex.WholeManifestName(f.prior.Name))
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		f.allowLoad()
		if f.bound.wholeGenerationsCurrent(t.Context(), true) {
			t.Fatal("failed fill left prior reader active")
		}
		f.release(t)
		if result, err := f.s.Search(t.Context(), "T419_REPLACEMENT", Options{}); result != nil || err == nil || f.store.repairs != 1 {
			t.Fatalf("invalid current publication: result=%+v err=%v repairs=%d", result, err, f.store.repairs)
		}
	})

	t.Run("restart during load", func(t *testing.T) {
		f := openHeadHandoff(t)
		f.publish(t)
		f.stop()
		f.release(t)
		s, err := OpenWithGenerationPins(f.indexDir, f.store, f.s.generationPins)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		result, err := s.Search(t.Context(), "T343_NEEDLE", Options{})
		if err != nil || len(result.Files) != 2 || result.Files[0].Ref != f.store.repo.IndexedCommitHash {
			t.Fatalf("restarted reader: result=%+v err=%v", result, err)
		}
	})
}

// The first query after startup can be waiting on validation of B when
// publication cancels the shared reader's validation. The caller remains
// active. Hold both slots so A cannot become ready first.
func TestHeadHandoffAcrossStartupValidation(t *testing.T) {
	f := openHeadHandoff(t)
	repo := f.s.whole.repos[f.prior.Name]
	if repo == nil || repo.shared == nil {
		t.Fatal("startup did not capture the shared reader")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan struct{})
	var result *Result
	var searchErr error
	go func() {
		defer close(done)
		result, searchErr = f.s.Search(ctx, "T419_REPLACEMENT", Options{})
	}()
	for {
		repo.mu.Lock()
		pending := repo.validation != nil
		repo.mu.Unlock()
		if pending {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("startup validation never started")
		case <-done:
			t.Fatalf("search returned before publication: %v", searchErr)
		case <-time.After(time.Millisecond):
		}
	}

	f.publish(t)
	<-done
	if searchErr != nil || len(result.Files) != 2 || result.Files[0].Ref != f.prior.IndexedCommitHash || f.store.repairs != 0 {
		t.Fatalf("crossing startup validation: result=%+v err=%v repairs=%d", result, searchErr, f.store.repairs)
	}
}
