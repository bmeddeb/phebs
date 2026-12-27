package p6a

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sourcegraph/zoekt"
	"github.com/sourcegraph/zoekt/index"

	"github.com/bmeddeb/phebs/internal/repositoryindex"
	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/store"
)

func rankInput(path, body string, branches ...string) monoEntry {
	return monoEntry{
		SourceRecord: repositoryindex.SourceRecord{Path: path, Mode: "100644", Kind: "regular",
			ObjectID: monoHash("test-blob", body), Revisions: make([]int, len(branches))},
		Content: []byte(body), Branches: branches,
	}
}

func rankPlan(head string, entries []monoEntry) (monoPlan, []Publication) {
	p := monoPlan{
		Source: Source{Repo: "example.org/one", Head: head}, Digest: monoHash("source", head),
		Revisions: []store.IndexedRevision{
			{Selector: "HEAD", Branch: "HEAD", Commit: head},
			{Selector: "stable", Branch: "old", Commit: "A"},
		},
		Buckets: make([]monoInput, 4),
	}
	for _, e := range entries {
		i := monoBucket(e.Path, len(p.Buckets))
		p.Buckets[i].Entries = append(p.Buckets[i].Entries, e)
	}
	pubs := make([]Publication, len(p.Buckets))
	for i := range p.Buckets {
		b := &p.Buckets[i]
		b.Source, b.Revisions, b.Index, b.Count, b.SourceDigest = p.Source, p.Revisions, i, len(p.Buckets), p.Digest
		b.Digest = b.digest()
		pubs[i].Partition = &monoReceipt{Index: i, Count: b.Count, SourceDigest: p.Digest, Digest: b.Digest,
			SymbolCounts: make([]int, len(monoDocuments(*b)))}
	}
	return p, pubs
}

func rankShard(t *testing.T, in monoInput) zoekt.Searcher {
	t.Helper()
	opts := monoOptions(in)
	opts.IndexDir = t.TempDir()
	opts.DisableCTags = true
	builder, err := index.NewBuilder(opts)
	must(t, err)
	for _, doc := range monoDocuments(in) {
		// Provide real symbol sections even on hosts without Universal Ctags.
		if doc.Name == "z.go" {
			doc.Symbols = []index.DocumentSection{{Start: 0, End: 5}, {Start: 6, End: 10}}
			doc.SymbolsMetaData = []*zoekt.Symbol{{Kind: "function"}, {Kind: "function"}}
		}
		must(t, builder.Add(doc))
	}
	must(t, builder.Finish())
	f, err := os.Open(filepath.Join(opts.IndexDir, monoShardName()))
	must(t, err)
	idx, err := index.NewIndexFile(f)
	must(t, err)
	shard, err := index.NewSearcher(idx)
	must(t, err)
	t.Cleanup(shard.Close)
	return shard
}

func TestMonoRankAgainstUnpartitionedShard(t *testing.T) {
	var entries []monoEntry
	for _, path := range []string{"a.go", "b.go", "c.go", "z.go", "long.go", "test/sample.go", "vendor/pkg/file.go"} {
		entries = append(entries, rankInput(path, "Alpha Beta needle\n", "HEAD"))
	}
	entries = append(entries, rankInput("d.go", "needle\x00", "HEAD"), rankInput("e.go", "needle\n", "HEAD"))
	p, pubs := rankPlan("A", entries)
	all := p.Buckets[0]
	all.Entries = entries
	direct := rankShard(t, all)
	shards := make([]zoekt.Searcher, len(p.Buckets))
	for i, b := range p.Buckets {
		shards[i] = rankShard(t, b)
		counts, err := monoSymbolCounts(t.Context(), shards[i], b)
		must(t, err)
		pubs[i].Partition.SymbolCounts = counts
	}
	r, err := planMonoRanks(p, nil, pubs)
	must(t, err)
	if got := r.Files["HEAD"]["z.go"]; got.Ordinal != 0 || got.Symbols != 2 {
		t.Fatalf("lost indexed symbol count or order %+v", got)
	}
	st := &indexSnapshot{repo: store.Repo{Name: p.Source.Repo, IndexedRevisions: p.Revisions, IndexedCommitHash: "A"}}
	query := Query{Expression: "needle", Options: search.Options{MaxMatches: 1}}
	whole, err := searchMonoShard(t.Context(), direct, st, query, Publication{})
	must(t, err)
	want := map[string]float64{}
	for i, f := range whole.Result.Files {
		want[f.Path] = whole.Scores[i]
	}
	if len(want) != len(entries)-1 {
		t.Fatalf("unexpected complete results %v", want)
	}
	var got int
	different := false
	for i, s := range shards {
		b, err := searchMonoShard(t.Context(), s, st, query, pubs[i])
		must(t, err)
		for j, f := range b.Result.Files {
			different = different || b.Scores[j] != want[f.Path]
		}
		must(t, r.rank(&b, "HEAD", 500))
		for j, f := range b.Result.Files {
			if b.Scores[j] != want[f.Path] {
				t.Fatalf("%s score %.9f, want %.9f", f.Path, b.Scores[j], want[f.Path])
			}
			got++
		}
	}
	if got != len(want) || !different {
		t.Fatalf("insufficient parity exercise %d, local rank differs=%v", got, different)
	}
}

func TestMonoRankHistory(t *testing.T) {
	var entries []monoEntry
	for i := range 16 {
		entries = append(entries, rankInput(fmt.Sprintf("%02d.go", i), "old body", "HEAD", "old"))
	}
	a, ap := rankPlan("A", entries)
	initial, err := planMonoRanks(a, nil, ap)
	must(t, err)
	edited := append(slices.Clone(entries[:15]), rankInput("15.go", "newer body", "HEAD"), rankInput("15.go", "old body", "old"))
	b, bp := rankPlan("B", edited)
	next, err := planMonoRanks(b, initial, bp)
	must(t, err)
	if next.Files["HEAD"]["00.go"] != initial.Files["HEAD"]["00.go"] || next.Files["HEAD"]["15.go"].Documents != 2 ||
		next.Files["HEAD"]["15.go"].Ordinal != 1 || next.Files["stable"]["15.go"].Ordinal != 0 {
		t.Fatal("changed path must rank all versions together and keep prior positions on untouched paths")
	}
	data, err := json.Marshal(next)
	must(t, err)
	var checkpoint monoRanks
	must(t, json.Unmarshal(data, &checkpoint))
	restarted, err := planMonoRanks(b, &checkpoint, bp)
	must(t, err)
	if !reflect.DeepEqual(next, restarted) {
		t.Fatal("same source restart changed rank history")
	}
	back, err := planMonoRanks(a, restarted, ap)
	must(t, err)
	if back.Files["HEAD"]["15.go"].Documents != 1 || back.Files["stable"]["15.go"].Ordinal != 0 || back.Deltas != 2 {
		t.Fatal("return to original HEAD lost delta history")
	}
	k := monoBucket("15.go", 4)
	batch := Batch{Target: ap[k]}
	for _, e := range entries {
		if monoBucket(e.Path, 4) == k {
			batch.Result.Files = append(batch.Result.Files, search.FileResult{Repo: a.Source.Repo, Path: e.Path, Ref: "A"})
			batch.Scores = append(batch.Scores, math.Pi)
		}
	}
	if len(batch.Scores) < 2 {
		t.Fatal("need a tied pair")
	}
	must(t, back.rank(&batch, "HEAD", 1))
	if len(batch.Result.Files) != 1 || batch.Scores[0] != 10 || batch.Result.Files[0].Path != "15.go" {
		t.Fatalf("delta top hit %+v", batch)
	}
}

func TestMonoRankRejectsAmbiguityAndInvalidScores(t *testing.T) {
	p, pubs := rankPlan("B", []monoEntry{rankInput("same", "head", "HEAD"), rankInput("same", "prev", "old")})
	if _, err := planMonoRanks(p, nil, pubs); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("unstable tie accepted: %v", err)
	}
	p, pubs = rankPlan("A", []monoEntry{rankInput("same", "head", "HEAD")})
	r, err := planMonoRanks(p, nil, pubs)
	must(t, err)
	for _, score := range []float64{0, -1, math.Inf(1), math.NaN(), 11} {
		b := Batch{Target: pubs[monoBucket("same", 4)], Scores: []float64{score}, Result: search.Result{Files: []search.FileResult{{Repo: p.Source.Repo, Ref: "A", Path: "same"}}}}
		if r.rank(&b, "HEAD", 1) == nil {
			t.Fatalf("invalid native score %v", score)
		}
	}
}
