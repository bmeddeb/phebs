package p6a

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/bmeddeb/phebs/internal/repositoryindex"
	"github.com/bmeddeb/phebs/internal/store"
)

func TestMonoSourceCensus(t *testing.T) {
	f := makeCorpus(t, 1)
	dir, src := f.dirs[0], f.sources[0]
	must(t, os.Mkdir(filepath.Join(dir, ".sourcegraph"), 0700))
	for path, content := range map[string][]byte{
		".sourcegraph/ignore": []byte("001.txt\nexcluded\n"),
		"excluded":            []byte("must never cross the wire"),
		"large":               make([]byte, monoFileLimit+1),
	} {
		must(t, os.WriteFile(filepath.Join(dir, path), content, 0600))
	}
	must(t, os.Symlink("001.txt", filepath.Join(dir, "link")))
	gitFixture(t, dir, "add", "--all")
	gitFixture(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+src.Head+",submodule")
	gitFixture(t, dir, "commit", "-qm", "add exclusions")
	src.Head = gitFixture(t, dir, "rev-parse", "HEAD")
	p, err := planMono(t.Context(), t.TempDir(), f.origins[src.Repo], src, 4)
	must(t, err)
	// Independently inventory the original working repository using the
	// production census and compare its entire root to the mirrored one.
	direct, err := repositoryindex.BuildSourceGeneration(t.Context(), dir, filepath.Join(t.TempDir(), "direct"), src.Repo, p.Revisions)
	must(t, err)
	if p.Digest != direct.Digest || p.Manifest.OwnerCount != 7 || p.Manifest.PlacementCount != 9 {
		t.Fatalf("wrong coverage %s / %s, owners %d placements %d", p.Digest, direct.Digest, p.Manifest.OwnerCount, p.Manifest.PlacementCount)
	}
	for _, tc := range []struct {
		path     string
		branches []string
		content  string
	}{
		{"000.txt", []string{"HEAD", "refs/tags/stable^{commit}"}, "sharedNeedle initialToken\n"},
		{"001.txt", []string{"refs/tags/stable^{commit}"}, "sharedNeedle document 001\n"},
		{"link", []string{"HEAD"}, "001.txt"},
		{"large", []string{"HEAD"}, ""},
		{"submodule", nil, ""},
		{"excluded", nil, ""},
	} {
		b := p.Buckets[monoBucket(tc.path, 4)]
		if len(b.Source.Catalog) != 0 {
			t.Fatal("catalog was sent to worker")
		}
		k := slices.IndexFunc(b.Entries, func(e monoEntry) bool { return e.Path == tc.path })
		if k < 0 {
			t.Fatalf("omitted owner %s", tc.path)
		}
		e := b.Entries[k]
		if !slices.Equal(e.Branches, tc.branches) || string(e.Content) != tc.content || e.TooLarge != (tc.path == "large") {
			t.Fatalf("invalid inclusion for %s: %v, %d bytes", tc.path, e.Branches, len(e.Content))
		}
	}
}

func TestMonoSourceCoverageFences(t *testing.T) {
	f := makeCorpus(t, 1)
	src := f.sources[0]
	p, err := planMono(t.Context(), t.TempDir(), f.origins[src.Repo], src, 4)
	must(t, err)
	data, err := json.Marshal(p)
	must(t, err)
	for _, tc := range []struct {
		name   string
		mutate func(*monoInput)
	}{
		{"missing", func(b *monoInput) { b.Entries = nil }},
		{"duplicate", func(b *monoInput) { b.Entries = append(b.Entries, b.Entries[0]) }},
		{"blob", func(b *monoInput) { b.Entries[0].Content[0] ^= 1 }},
		{"mode", func(b *monoInput) { b.Entries[0].Mode = "100755" }},
		{"exclusion", func(b *monoInput) { b.Entries[0].Branches = nil; b.Entries[0].Content = nil }},
		{"placement", func(b *monoInput) {
			b.Entries[0].Revisions = []int{1}
			b.Entries[0].Branches = b.Entries[0].Branches[1:]
		}},
		{"bucket", func(b *monoInput) { b.Index = 0 }},
		{"source", func(b *monoInput) { b.Source.Head = b.Entries[0].ObjectID }},
		{"wrong path", func(b *monoInput) { b.Entries[0].Path = "001.txt" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var copyPlan monoPlan
			must(t, json.Unmarshal(data, &copyPlan))
			must(t, validateMonoPlan(copyPlan))
			b := &copyPlan.Buckets[monoBucket("000.txt", 4)]
			tc.mutate(b)
			// A worker-local checksum is insufficient. Recompute both and
			// still require the original full census to agree.
			b.ContentDigest = b.contents()
			b.Digest = b.digest()
			if validateMonoPlan(copyPlan) == nil {
				t.Fatal("accepted corrupt plan")
			}
		})
	}
}

func TestMonoSourceRecoveryAndReuse(t *testing.T) {
	for path, want := range map[string]int{"000.txt": 2, "001.txt": 3, "ソース": 1, "D/→.go": 0} {
		if got := monoBucket(path, 4); got != want {
			t.Fatalf("%s moved to %d", path, got)
		}
	}
	f := makeCorpus(t, 1)
	dir, old := t.TempDir(), f.sources[0]
	origin := f.origins[old.Repo]
	release, err := store.ClaimDataDirectory(dir)
	must(t, err)
	_, err = planMono(t.Context(), dir, origin, old, 4)
	release()
	if err == nil {
		t.Fatal("second source owner admitted")
	}
	before, err := planMono(t.Context(), dir, origin, old, 4)
	must(t, err)
	f.advance(t, 0)
	if _, err := planMono(t.Context(), t.TempDir(), origin, old, 4); err == nil {
		t.Fatal("replacement owner substituted a newer HEAD")
	}
	after, err := planMono(t.Context(), dir, origin, f.sources[0], 4)
	must(t, err)
	recovered, err := planMono(t.Context(), t.TempDir(), origin, f.sources[0], 4)
	must(t, err)
	for i, b := range after.Buckets {
		if b.Digest != recovered.Buckets[i].Digest || b.Digest == before.Buckets[i].Digest ||
			(b.ContentDigest == before.Buckets[i].ContentDigest) == (i == monoBucket("000.txt", 4)) {
			t.Fatalf("incorrect input or reuse identity for bucket %d", i)
		}
	}
	// A valid, indexable file too large for the transfer budget must
	// reject the generation rather than disappear from search results.
	must(t, os.WriteFile(filepath.Join(f.dirs[0], "over"), make([]byte, monoMaxBucketBytes+1), 0600))
	gitFixture(t, f.dirs[0], "add", "over")
	gitFixture(t, f.dirs[0], "commit", "-qm", "over transfer budget")
	f.sources[0].Head = gitFixture(t, f.dirs[0], "rev-parse", "HEAD")
	if _, err := planMono(t.Context(), dir, origin, f.sources[0], 4); err == nil {
		t.Fatal("transfer budget exceeded")
	}
}
