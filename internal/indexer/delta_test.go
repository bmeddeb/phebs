package indexer_test

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sourcegraph/zoekt"
	"github.com/sourcegraph/zoekt/index"
	"github.com/sourcegraph/zoekt/query"

	"github.com/bmeddeb/phebs/internal/focusedindex"
	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/sync"
)

type deltaFixture struct {
	origin, name string
}

func newDeltaFixture(t *testing.T, ctx context.Context, st store.Store, dataDir string) deltaFixture {
	t.Helper()
	origin := t.TempDir()
	gitc(t, origin, "init", "-b", "main")
	for name, body := range map[string]string{
		"main.go":  "package main\n\nfunc phebsNeedle() {}\n",
		"other.go": "package main\n\nconst deltaOld = \"phebsDeltaOldValue\"\n",
		"keep.go":  "package main\n\nconst keep = \"phebsDeltaKeep\"\n",
	} {
		if err := os.WriteFile(filepath.Join(origin, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Enough files that two tombstoned paths stay under the compaction
	// share (DeltaMaxTombstonePercent).
	for index := range 40 {
		body := fmt.Sprintf("package main\n\nconst filler%02d = %d\n", index, index)
		if err := os.WriteFile(filepath.Join(origin, fmt.Sprintf("filler%02d.go", index)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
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
	return deltaFixture{origin: origin, name: name}
}

func (f deltaFixture) commit(t *testing.T, ctx context.Context, dataDir, path, body string) {
	t.Helper()
	if body == "" {
		gitc(t, f.origin, "rm", "-q", path)
	} else {
		if err := os.WriteFile(filepath.Join(f.origin, path), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		gitc(t, f.origin, "add", path)
	}
	gitc(t, f.origin, "commit", "-q", "-m", "change "+path)
	if err := sync.Mirror(ctx, "file://"+f.origin, sync.RepoDir(dataDir, f.name)); err != nil {
		t.Fatal(err)
	}
}

func currentGeneration(t *testing.T, indexDir, name string) (focusedindex.SearchGenerationRoot, string, focusedindex.WholeManifest) {
	t.Helper()
	root, err := focusedindex.ReadSearchGenerationRoot(indexDir, name)
	if err != nil {
		t.Fatal(err)
	}
	controls, err := focusedindex.ReadSearchGenerationControls(context.Background(), indexDir, name, root.Current.GenerationDigest)
	if err != nil {
		t.Fatal(err)
	}
	whole, err := focusedindex.ReadWholeManifest(controls.Directory, name, root.Current.Revisions)
	if err != nil {
		t.Fatal(err)
	}
	return root, controls.Directory, whole
}

func generationMatches(t *testing.T, directory string, whole focusedindex.WholeManifest, needle string) int {
	t.Helper()
	matches := 0
	for _, member := range whole.Members {
		file, err := os.Open(filepath.Join(directory, member.Name))
		if err != nil {
			t.Fatal(err)
		}
		indexFile, err := index.NewIndexFile(file)
		if err != nil {
			t.Fatal(err)
		}
		searcher, err := index.NewSearcher(indexFile)
		if err != nil {
			t.Fatal(err)
		}
		result, err := searcher.Search(context.Background(), &query.Substring{Pattern: needle, Content: true}, &zoekt.SearchOptions{})
		searcher.Close()
		if err != nil {
			t.Fatal(err)
		}
		matches += len(result.Files)
	}
	return matches
}

// PHEBS-63: a one-file commit publishes a new immutable generation that
// hard-links every unchanged shard of the current one, writes only the
// delta shard and sidecars, leaves the prior generation's bytes intact, and
// serves exactly the new content.
func TestOneFileCommitPublishesDeltaGeneration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	ix, st, dataDir := newIndexer(t, ctx)
	indexDir := filepath.Join(dataDir, "index")
	fixture := newDeltaFixture(t, ctx, st, dataDir)
	if err := ix.Index(ctx, store.Repo{Name: fixture.name}, false); err != nil {
		t.Fatal(err)
	}
	firstRoot, firstDir, firstWhole := currentGeneration(t, indexDir, fixture.name)
	if firstWhole.DeltaBuilds != 0 || firstWhole.Members[0].MetaDigest != "" {
		t.Fatalf("first build is not a plain full build: %+v", firstWhole)
	}
	firstShard, err := os.Lstat(filepath.Join(firstDir, firstWhole.Members[0].Name))
	if err != nil {
		t.Fatal(err)
	}

	// A reader bound to the current generation must keep answering through
	// the delta publication: linking its inodes into the new generation and
	// relinking the flat view move only their ctime, through attested
	// link-count operations.
	reader, err := search.OpenExactGenerationReader(ctx, indexDir, fixture.name, firstRoot.Current.GenerationDigest)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	readOld := func(when string) {
		t.Helper()
		result, err := reader.Search(ctx, &query.Substring{Pattern: "phebsDeltaOldValue", Content: true}, search.Options{})
		if err != nil || len(result.Files) != 1 {
			t.Fatalf("bound current reader %s: %v (files=%v)", when, err, result)
		}
	}
	readOld("before the delta")
	fixture.commit(t, ctx, dataDir, "other.go", "package main\n\nconst deltaNew = \"phebsDeltaNewValue\"\n")
	var logs bytes.Buffer
	ix.Verbose, ix.Logger = true, log.New(&logs, "", 0)
	if err := ix.Index(ctx, store.Repo{Name: fixture.name}, false); err != nil {
		t.Fatal(err)
	}
	ix.Verbose, ix.Logger = false, nil
	readOld("after the delta publication")
	for _, want := range []string{"incremental source census reused", "delta=true", "delta build inherited 1 shards"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("delta index log lacks %q:\n%s", want, logs.String())
		}
	}
	root, directory, whole := currentGeneration(t, indexDir, fixture.name)
	if whole.DeltaBuilds != 1 || len(whole.Members) != len(firstWhole.Members)+1 {
		t.Fatalf("delta manifest = %d builds, %d members; first had %d", whole.DeltaBuilds, len(whole.Members), len(firstWhole.Members))
	}
	inherited, err := os.Lstat(filepath.Join(directory, whole.Members[0].Name))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(firstShard, inherited) || whole.Members[0].ContentDigest != firstWhole.Members[0].ContentDigest {
		t.Fatal("unchanged shard was not inherited by hard link with its digest")
	}
	if whole.Members[0].MetaDigest == "" || whole.Members[len(whole.Members)-1].MetaDigest != "" {
		t.Fatalf("sidecars = %+v, want one on each inherited shard only", whole.Members)
	}
	if root.Prior == nil || root.Prior.GenerationDigest != firstRoot.Current.GenerationDigest ||
		root.Current.InheritedFrom != firstRoot.Current.GenerationDigest ||
		(root.Current.AllocatedState == "exact" && root.Current.InheritedAllocatedBytes <= 0) {
		t.Fatalf("lifecycle root = %+v, want prior %s shared once", root, firstRoot.Current.GenerationDigest)
	}
	// Both generations still validate every byte, so the prior was never
	// written through the shared inode and the new one is complete.
	for _, digest := range []string{firstRoot.Current.GenerationDigest, root.Current.GenerationDigest} {
		if _, err := focusedindex.ValidateSearchGeneration(ctx, indexDir, fixture.name, digest); err != nil {
			t.Fatalf("validate generation %s: %v", digest, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(firstDir, firstWhole.Members[0].MetaName())); !os.IsNotExist(err) {
		t.Fatalf("delta wrote a sidecar into the prior generation: %v", err)
	}
	if got := generationMatches(t, directory, whole, "phebsDeltaOldValue"); got != 0 {
		t.Fatalf("tombstoned content matched %d files", got)
	}
	if got := generationMatches(t, directory, whole, "phebsDeltaNewValue"); got != 1 {
		t.Fatalf("new content matched %d files, want 1", got)
	}
	if got := generationMatches(t, directory, whole, "phebsDeltaKeep"); got != 1 {
		t.Fatalf("unchanged content matched %d files, want 1", got)
	}
	if got := generationMatches(t, firstDir, firstWhole, "phebsDeltaOldValue"); got != 1 {
		t.Fatalf("prior generation lost its content: %d matches", got)
	}

	// A deletion stacks a second delta on the first.
	fixture.commit(t, ctx, dataDir, "keep.go", "")
	if err := ix.Index(ctx, store.Repo{Name: fixture.name}, false); err != nil {
		t.Fatal(err)
	}
	_, directory, whole = currentGeneration(t, indexDir, fixture.name)
	if whole.DeltaBuilds != 2 {
		t.Fatalf("second delta builds = %d, want 2", whole.DeltaBuilds)
	}
	if got := generationMatches(t, directory, whole, "phebsDeltaKeep"); got != 0 {
		t.Fatalf("deleted file still matched %d times", got)
	}
	if got := generationMatches(t, directory, whole, "phebsDeltaNewValue"); got != 1 {
		t.Fatalf("first delta content matched %d files, want 1", got)
	}

	// Force is the explicit compaction lever: a full build without sidecars.
	if err := ix.Index(ctx, store.Repo{Name: fixture.name}, true); err != nil {
		t.Fatal(err)
	}
	_, directory, whole = currentGeneration(t, indexDir, fixture.name)
	if whole.DeltaBuilds != 0 {
		t.Fatalf("forced build delta count = %d, want a full build", whole.DeltaBuilds)
	}
	for _, member := range whole.Members {
		if member.MetaDigest != "" {
			t.Fatalf("full build carries a sidecar: %+v", member)
		}
	}
	if got := generationMatches(t, directory, whole, "phebsDeltaNewValue"); got != 1 {
		t.Fatalf("compacted content matched %d files, want 1", got)
	}
}

// An undeclared sidecar beside a full-build shard is refused: zoekt would
// read it in place of the shard's own metadata.
func TestUndeclaredSidecarIsRefused(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	ix, st, dataDir := newIndexer(t, ctx)
	indexDir := filepath.Join(dataDir, "index")
	fixture := newDeltaFixture(t, ctx, st, dataDir)
	if err := ix.Index(ctx, store.Repo{Name: fixture.name}, false); err != nil {
		t.Fatal(err)
	}
	root, directory, whole := currentGeneration(t, indexDir, fixture.name)
	sidecar := filepath.Join(directory, whole.Members[0].MetaName())
	if err := os.WriteFile(sidecar, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := focusedindex.ValidateSearchGeneration(ctx, indexDir, fixture.name, root.Current.GenerationDigest); err == nil {
		t.Fatal("generation with an undeclared sidecar validated")
	}
}

// zoekt refuses a delta that touches .sourcegraph/ignore and falls back to a full
// build inside the same child; the seeded links are then gone and the
// ordinary full publication proceeds.
func TestDeltaInternalFallbackPublishesFullBuild(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	ix, st, dataDir := newIndexer(t, ctx)
	indexDir := filepath.Join(dataDir, "index")
	fixture := newDeltaFixture(t, ctx, st, dataDir)
	if err := ix.Index(ctx, store.Repo{Name: fixture.name}, false); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(fixture.origin, ".sourcegraph"), 0o755); err != nil {
		t.Fatal(err)
	}
	fixture.commit(t, ctx, dataDir, ".sourcegraph/ignore", "filler00.go\n")
	if err := ix.Index(ctx, store.Repo{Name: fixture.name}, false); err != nil {
		t.Fatal(err)
	}
	root, directory, whole := currentGeneration(t, indexDir, fixture.name)
	if whole.DeltaBuilds != 0 || root.Current.InheritedFrom != "" {
		t.Fatalf("fallback published a delta: builds=%d inherited=%q", whole.DeltaBuilds, root.Current.InheritedFrom)
	}
	for _, member := range whole.Members {
		if member.MetaDigest != "" {
			t.Fatalf("fallback carries a sidecar: %+v", member)
		}
	}
	if got := generationMatches(t, directory, whole, "phebsDeltaKeep"); got != 1 {
		t.Fatalf("fallback content matched %d files, want 1", got)
	}
	// zoekt's own cleanup removed only the seeded links, never their targets.
	if root.Prior == nil {
		t.Fatal("fallback dropped the prior generation")
	}
	if _, err := focusedindex.ValidateSearchGeneration(ctx, indexDir, fixture.name, root.Prior.GenerationDigest); err != nil {
		t.Fatalf("prior generation after fallback: %v", err)
	}
}

// A current shard whose bytes no longer match its manifest is never
// inherited: the delta is refused and logged, and the publication that must
// validate the current generation fails closed instead of carrying it on.
func TestCorruptCurrentGenerationIsNotInherited(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	ix, st, dataDir := newIndexer(t, ctx)
	indexDir := filepath.Join(dataDir, "index")
	fixture := newDeltaFixture(t, ctx, st, dataDir)
	if err := ix.Index(ctx, store.Repo{Name: fixture.name}, false); err != nil {
		t.Fatal(err)
	}
	root, directory, whole := currentGeneration(t, indexDir, fixture.name)
	path := filepath.Join(directory, whole.Members[0].Name)
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	one := make([]byte, 1)
	if _, err := file.ReadAt(one, info.Size()/2); err != nil {
		t.Fatal(err)
	}
	one[0] ^= 0x01
	if _, err := file.WriteAt(one, info.Size()/2); err != nil {
		t.Fatal(err)
	}
	_ = file.Close()
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	fixture.commit(t, ctx, dataDir, "other.go", "package main\n\nconst deltaNew = \"phebsDeltaNewValue\"\n")
	var logs bytes.Buffer
	ix.Logger = log.New(&logs, "", 0)
	if err := ix.Index(ctx, store.Repo{Name: fixture.name}, false); err == nil {
		t.Fatal("publication over a corrupt current generation succeeded")
	}
	if !strings.Contains(logs.String(), "does not match its manifest") {
		t.Fatalf("corruption was not surfaced:\n%s", logs.String())
	}
	after, _, _ := currentGeneration(t, indexDir, fixture.name)
	if after.Current.GenerationDigest != root.Current.GenerationDigest {
		t.Fatal("a generation was published over the corrupt current one")
	}
}
