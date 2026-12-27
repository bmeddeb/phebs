package p6a

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"

	"github.com/sourcegraph/zoekt/ignore"
	"github.com/sourcegraph/zoekt/index"

	"github.com/bmeddeb/phebs/internal/focusedindex"
	"github.com/bmeddeb/phebs/internal/store"
)

// monoRanks describes the direct layout's document positions. A direct
// delta keeps old documents in their original shards, including the old
// denominator. The history therefore belongs to the published manifest,
// even though the experiment rebuilds the physical buckets on every edit.
type monoRanks struct {
	Repo, Digest string
	Revisions    []store.IndexedRevision
	// Selector -> path -> placement. Excluded files have no rank.
	Files           map[string]map[string]monoPosition
	Tombstones      map[string]bool
	Deltas, Offered int
}

type monoPosition struct {
	Object, Mode                string
	Symbols, Ordinal, Documents int
}

// Reproduce the pinned Zoekt builder order using metadata only. A bounded
// source (at most 16 buckets of 512 KiB) fits one 100 MiB direct shard per
// build, including the names of skipped documents. The physical shards
// need not share order, sizes, or boundaries with that logical shard.
type monoOrder struct {
	name                             string
	selectors                        []string
	skipped, category, symbols, size int
}

func compareMonoOrder(a, b monoOrder) int {
	return cmp.Or(cmp.Compare(a.skipped, b.skipped), cmp.Compare(a.category, b.category),
		cmp.Compare(len(a.name), len(b.name)), cmp.Compare(b.symbols, a.symbols),
		cmp.Compare(a.size, b.size), cmp.Compare(len(b.selectors), len(a.selectors)),
		cmp.Compare(a.name, b.name))
}

func (r *monoRanks) deltaBase(prior *monoRanks) bool {
	if prior == nil || r.Repo != prior.Repo || len(r.Revisions) != len(prior.Revisions) {
		return false
	}
	for i, rev := range r.Revisions {
		old := prior.Revisions[i]
		if rev.Selector != old.Selector || rev.Branch != old.Branch ||
			r.Files[rev.Selector][ignore.IgnoreFile].Object != prior.Files[rev.Selector][ignore.IgnoreFile].Object {
			return false
		}
	}
	return r.Digest == prior.Digest || (prior.Deltas < focusedindex.DeltaMaxBuilds &&
		(len(prior.Tombstones) == 0 || len(prior.Tombstones)*100 < prior.Offered*focusedindex.DeltaMaxTombstonePercent))
}

func planMonoRanks(plan monoPlan, prior *monoRanks, pubs []Publication) (*monoRanks, error) {
	r := &monoRanks{Repo: plan.Source.Repo, Digest: plan.Digest, Revisions: slices.Clone(plan.Revisions),
		Files: make(map[string]map[string]monoPosition), Tombstones: make(map[string]bool)}
	selector := make(map[string]string)
	for _, rev := range r.Revisions {
		selector[rev.Branch] = rev.Selector
		r.Files[rev.Selector] = make(map[string]monoPosition)
	}
	for _, in := range plan.Buckets {
		for _, e := range in.Entries {
			if e.Kind == "regular" {
				r.Offered += len(e.Revisions)
			}
			for _, br := range e.Branches {
				r.Files[selector[br]][e.Path] = monoPosition{Object: e.ObjectID, Mode: e.Mode}
			}
		}
	}

	// A changed or removed old placement tombstones the entire path
	// across all direct shards. Reinsert every remaining version together.
	changed := make(map[string]bool)
	if r.deltaBase(prior) {
		maps.Copy(r.Tombstones, prior.Tombstones)
		r.Deltas = prior.Deltas
		if prior.Digest != r.Digest {
			r.Deltas++
		}
		for sel, files := range prior.Files {
			for path, prev := range files {
				cur := r.Files[sel][path]
				if cur.Object != prev.Object || cur.Mode != prev.Mode {
					changed[path], r.Tombstones[path] = true, true
				}
			}
		}
	} else {
		prior = nil
	}

	receipts := make(map[int]*monoReceipt)
	for _, pub := range pubs {
		if p := pub.Partition; p != nil {
			if receipts[p.Index] != nil || p.SourceDigest != r.Digest {
				return nil, unavailable
			}
			receipts[p.Index] = p
		}
	}
	var pending []monoOrder
	var checker index.DocChecker
	for _, in := range plan.Buckets {
		docs := monoDocuments(in)
		p := receipts[in.Index]
		if p == nil || p.Digest != in.Digest || len(p.SymbolCounts) != len(docs) {
			return nil, unavailable
		}
		for i, doc := range docs {
			order := monoOrder{name: doc.Name, symbols: p.SymbolCounts[i], size: len(doc.Content)}
			if order.symbols < 0 || order.symbols > order.size {
				return nil, unavailable
			}
			for _, branch := range doc.Branches {
				sel := selector[branch]
				if prior != nil && !changed[doc.Name] {
					if prev, ok := prior.Files[sel][doc.Name]; ok {
						if prev.Symbols != order.symbols || prev.Ordinal < 0 || prev.Ordinal >= prev.Documents {
							return nil, unavailable
						}
						r.Files[sel][doc.Name] = prev
						continue
					}
				}
				order.selectors = append(order.selectors, sel)
			}
			if len(order.selectors) == 0 {
				continue
			}
			if skip := checker.Check(doc.Content, 20000, false); skip != index.SkipReasonNone {
				doc.SkipReason = skip
			}
			index.DetermineFileCategory(&doc)
			if doc.SkipReason != index.SkipReasonNone {
				order.skipped, order.size = 1, 0
			}
			switch doc.Category {
			case index.FileCategoryTest:
				order.category = 1
			case index.FileCategoryVendored:
				order.category = 2
			case index.FileCategoryGenerated:
				order.category = 3
			}
			pending = append(pending, order)
		}
	}
	slices.SortFunc(pending, compareMonoOrder)
	for i, d := range pending {
		if i > 0 && compareMonoOrder(pending[i-1], d) == 0 {
			// Different blobs at the same path could tie on all sort keys.
			// Direct Git indexing then depends on map iteration order.
			return nil, fmt.Errorf("ambiguous direct document order: %w", unavailable)
		}
		for _, sel := range d.selectors {
			pos := r.Files[sel][d.name]
			pos.Symbols, pos.Ordinal, pos.Documents = d.symbols, i, len(pending)
			r.Files[sel][d.name] = pos
		}
	}
	return r, nil
}

// In the pinned Zoekt scorer the integer relevance and repository terms
// are multiples of 100. Only the final (0,10] term encodes shard order.
// Replace this term before applying any display limit, so a partition-local
// cutoff can never hide a better candidate in the direct order.
func (r *monoRanks) rank(batch *Batch, selector string, limit int) error {
	p := batch.Target.Partition
	files := batch.Result.Files
	if r == nil || p == nil || p.Count < 2 || p.SourceDigest != r.Digest || r.Files[selector] == nil ||
		len(files) > monoMaxBucketEntries || len(batch.Scores) != len(files) || limit <= 0 {
		return unavailable
	}
	var commit string
	for _, rev := range r.Revisions {
		if rev.Selector == selector {
			commit = rev.Commit
		}
	}
	ranked := make([]rankedFile, len(files))
	seen := make(map[string]bool, len(files))
	for i, f := range files {
		pos := r.Files[selector][f.Path]
		score := batch.Scores[i]
		base := math.Floor(score/100) * 100
		if f.Repo != r.Repo || f.Ref != commit || commit == "" || seen[f.Path] || monoBucket(f.Path, p.Count) != p.Index ||
			pos.Ordinal < 0 || pos.Ordinal >= pos.Documents || pos.Documents > monoMaxEntries ||
			math.IsNaN(score) || math.IsInf(score, 0) || score <= base || score > base+10 || score < 0 {
			return unavailable
		}
		seen[f.Path] = true
		ranked[i] = rankedFile{f, base + 10*(1-float64(pos.Ordinal)/float64(pos.Documents+1))}
	}
	slices.SortFunc(ranked, func(a, b rankedFile) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.file.Path, b.file.Path))
	})
	n := min(limit, len(files))
	for i, hit := range ranked[:n] {
		files[i], batch.Scores[i] = hit.file, hit.score
	}
	clear(files[n:])
	batch.Result.Files, batch.Scores = files[:n], batch.Scores[:n]
	batch.Result.Stats = stats(files[:n])
	return nil
}
