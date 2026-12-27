package p6a

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/bmeddeb/phebs/internal/focusedindex"
	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/store"
)

// directService binds the same explicit fixture to the standalone index.
// Only the catalog file is staged separately from that server's data.
func directService(t testing.TB, dir string, repo store.Repo, catalog []byte) *search.Searcher {
	t.Helper()
	indexDir := filepath.Join(dir, "index")
	manifest, _, err := focusedindex.ReadRepositorySearchGenerationContext(t.Context(), indexDir, repo.Name, repo.IndexedRevisions)
	if err != nil {
		t.Fatal(err)
	}
	st := &indexSnapshot{repo: repo, searchDigest: manifest.Digest}
	if err := st.ingest(t.Context(), dir, filepath.Join(t.TempDir(), "catalog.json"), catalog); err != nil {
		t.Fatal(err)
	}
	reader, err := search.OpenWithGenerationPins(indexDir, st, &focusedindex.SearchGenerationPins{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	return reader
}

func TestWorkerImmutableGrants(t *testing.T) {
	ctx := t.Context()
	f := makeCorpus(t, 1)
	tag := f.sources[0].Head
	gitFixture(t, f.dirs[0], "tag", "-a", "-m", "stable", "v1")
	f.advance(t, 0)
	src := f.sources[0]
	src.Refs["stable"] = "refs/tags/v1"
	src.IsPublic, src.IsArchived, src.IsFork = true, true, true
	head, repo := src.Head, src.Repo
	w, err := NewWorker("a", t.TempDir(), indexBinary(t), f.origins)
	must(t, err)
	t.Cleanup(func() { must(t, w.Close()) })
	r := BuildRequest{
		Grant:  Grant{Repo: repo, Owner: "a", Incarnation: "first", Lease: "one", Epoch: 1},
		Source: src,
	}
	p, err := w.Build(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	if !matchesBuild(r.Source, r.Grant, p) || p.Bytes == 0 {
		t.Fatalf("bad receipt: %+v", p)
	}
	check := func(target Publication, scope search.ScopeSelector, text, ref string, count int) {
		t.Helper()
		calls := 0
		err := w.Search(ctx, Query{Targets: []Publication{target}, Scope: scope, Expression: text}, func(b Batch) error {
			calls++
			if len(b.Result.Files) != count {
				t.Fatalf("%q: %+v", text, b.Result)
			}
			for _, f := range b.Result.Files {
				if f.Repo != repo || f.Ref != ref {
					t.Fatalf("wrong binding: %+v", f)
				}
			}
			if scope.Kind == search.ScopeService {
				if b.Result.Scope == nil || b.Result.Scope.ServiceKey != "orders" || b.Result.Files[0].Path != "000.txt" {
					t.Fatalf("service: %+v", b.Result)
				}
			} else if len(b.Scores) != count {
				t.Fatalf("%d rank scores for %d files", len(b.Scores), count)
			}
			return nil
		})
		if err != nil || calls != 1 {
			t.Fatalf("search %q calls=%d err=%v", text, calls, err)
		}
	}
	all := search.ScopeSelector{Kind: search.ScopeAllCode}
	check(p, all, "sharedNeedle", head, 2)
	check(p, all, "initialToken rev:stable", tag, 1)
	check(p, all, "sharedNeedle public:yes fork:yes archived:yes", head, 2)
	check(p, all, "sharedNeedle archived:no", head, 0)
	check(p, all, "initialToken", head, 0)
	check(p, search.ScopeSelector{Kind: search.ScopeService, Repository: repo, ServiceKey: "orders"}, "sharedNeedle", head, 1)
	again, err := w.Build(ctx, r)
	if err != nil || again.Digest != p.Digest {
		t.Fatalf("retry: %+v %v", again, err)
	}
	again.Revisions[0].Commit = tag
	reject := func(pub Publication) {
		t.Helper()
		err := w.Search(ctx, Query{Targets: []Publication{pub}, Expression: "sharedNeedle"}, func(Batch) error { t.Fatal("served stale grant"); return nil })
		if err == nil {
			t.Fatal("wanted error for stale grant")
		}
	}
	reject(again)
	changed := p
	changed.IsPublic = !p.IsPublic
	reject(changed)
	bad := r
	bad.Source.Head = tag
	if _, err := w.Build(ctx, bad); !errors.Is(err, errIndexGrant) {
		t.Fatalf("changed request under same lease: %v", err)
	}
	bad.Grant.Lease = "other"
	if _, err := w.Build(ctx, bad); !errors.Is(err, errIndexGrant) {
		t.Fatalf("unmatched head: %v", err)
	}
	check(p, all, "sharedNeedle", head, 2)
	oldDir := w.attempts[p.Grant].dir
	next := r
	next.Grant.Lease = "two"
	next.Grant.Epoch++
	newer, err := w.Build(ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	reject(p)
	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Fatal("stale epoch left behind after reassignment")
	}
	for range 2 {
		if err := w.Drop(ctx, p.Grant); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.Build(ctx, r); !errors.Is(err, errIndexGrant) {
		t.Fatalf("replayed lease: %v", err)
	}
	check(newer, all, "sharedNeedle", head, 2)
	path := filepath.Join(w.attempts[newer.Grant].dir, "index", focusedindex.SearchGenerationRootName(repo))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	reject(newer)
	if err := w.Drop(ctx, newer.Grant); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(w.root)
	if err != nil || len(files) != 0 {
		t.Fatalf("leaked index attempts %v %v", files, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := w.Search(cancelled, Query{Targets: []Publication{p}}, func(Batch) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestWorkerRestartReapsOnlyPrivateAttempts(t *testing.T) {
	root := t.TempDir()
	open := func() *Worker {
		t.Helper()
		w, err := NewWorker("a", root, "/unused", nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := w.Close(); err != nil {
				t.Error(err)
			}
		})
		return w
	}
	w := open()
	attempt := func(id string) string {
		t.Helper()
		dir, err := os.MkdirTemp(w.root, "index-")
		if err != nil {
			t.Fatal(err)
		}
		if id != "" {
			if err := os.WriteFile(filepath.Join(dir, ".p6a-owner"), []byte(id), 0600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	old, other, unknown := attempt("a"), attempt("b"), attempt("")
	link := filepath.Join(w.root, "index-link")
	if err := os.Symlink(old, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(old, ".p6a-owner"), filepath.Join(unknown, ".p6a-owner")); err != nil {
		t.Fatal(err)
	}
	if duplicate, err := NewWorker("a", root, "/unused", nil); err == nil {
		_ = duplicate.Close()
		t.Fatal("second worker took live root")
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	open()
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("old attempt survived: %v", err)
	}
	for _, name := range []string{other, unknown, link} {
		if _, err := os.Lstat(name); err != nil {
			t.Fatalf("unowned path %q changed: %v", name, err)
		}
	}
}

func TestWorkerDeltaSeed(t *testing.T) {
	ctx := t.Context()
	f := makeCorpus(t, 1)
	w, err := NewWorker("a", t.TempDir(), indexBinary(t), f.origins)
	must(t, err)
	t.Cleanup(func() { must(t, w.Close()) })
	r := BuildRequest{
		Grant:  Grant{Repo: f.sources[0].Repo, Owner: "a", Incarnation: "first", Lease: "one", Epoch: 1},
		Source: f.sources[0],
	}
	old, err := w.Build(ctx, r)
	must(t, err)
	f.advance(t, 0)
	r.Source, r.Grant.Lease = f.sources[0], "two"
	bad := old
	bad.CopiedBytes++
	r.Previous = &bad
	if _, err := w.Build(ctx, r); !errors.Is(err, errIndexGrant) {
		t.Fatalf("accepted mismatched seed: %v", err)
	}
	r.Previous = &old
	next, err := w.Build(ctx, r)
	must(t, err)
	if next.Bytes == 0 || next.CopiedBytes != old.Bytes || next.Head != r.Source.Head {
		t.Fatalf("bad delta accounting: old=%+v new=%+v", old, next)
	}
	indexDir := func(p Publication) string { return filepath.Join(w.attempts[p.Grant].dir, "index") }
	whole, err := focusedindex.ReadWholeManifestContext(ctx, indexDir(old), old.Grant.Repo, old.Revisions)
	must(t, err)
	delta, err := focusedindex.ReadWholeManifestContext(ctx, indexDir(next), next.Grant.Repo, next.Revisions)
	must(t, err)
	if len(delta.Members) != len(whole.Members)+1 || delta.Members[len(whole.Members)].ContentBytes != next.Bytes {
		t.Fatalf("expected one new delta shard, got %+v", delta.Members)
	}
	for _, member := range whole.Members {
		first, err := os.Lstat(filepath.Join(indexDir(old), member.Name))
		must(t, err)
		second, err := os.Lstat(filepath.Join(indexDir(next), member.Name))
		must(t, err)
		if os.SameFile(first, second) {
			t.Fatal("shared live shard with old attempt")
		}
	}
	check := func(target Publication, text string) {
		t.Helper()
		must(t, w.Search(ctx, Query{Targets: []Publication{target}, Expression: text}, func(b Batch) error {
			if len(b.Result.Files) != 1 || b.Result.Files[0].Ref != target.Head {
				t.Fatalf("wrong result for %q: %+v", text, b.Result)
			}
			return nil
		}))
	}
	check(old, "initialToken")
	must(t, w.Drop(ctx, old.Grant))
	check(next, "updatedToken")
	r.Grant.Lease = "three"
	if _, err := w.Build(ctx, r); !errors.Is(err, errIndexGrant) {
		t.Fatalf("accepted retired generation: %v", err)
	}
	// Replace only the flat seed to avoid modifying a live mapped inode.
	_, source, err := focusedindex.ReadRepositorySearchGenerationContext(ctx, indexDir(next), next.Grant.Repo, next.Revisions)
	must(t, err)
	member := filepath.Join(indexDir(next), source.Members[0].Name)
	info, err := os.Lstat(member)
	must(t, err)
	must(t, os.Remove(member))
	must(t, os.WriteFile(member, make([]byte, info.Size()), 0600))
	r.Previous = &next
	if _, err := w.Build(ctx, r); err == nil {
		t.Fatal("accepted invalid source in copied publication")
	}
}
