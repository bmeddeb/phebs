package p6a

import (
	"context"

	"github.com/sourcegraph/zoekt"
	"github.com/sourcegraph/zoekt/query"

	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/servicequery"
)

// Read symbol counts once at admission, using the actual indexer's output.
// The coordinator receives only counters, not another set of symbol tables.
func monoSymbolCounts(ctx context.Context, shard zoekt.Searcher, in monoInput) ([]int, error) {
	docs := monoDocuments(in)
	counts := make([]int, len(docs))
	if len(docs) == 0 {
		return counts, ctx.Err()
	}
	type key struct{ path, branch string }
	ids := make(map[key]int, len(docs))
	for i, doc := range docs {
		for _, branch := range doc.Branches {
			ids[key{doc.Name, branch}] = i
		}
	}
	q, err := query.Parse("sym:.*")
	if err != nil {
		return nil, err
	}
	res, err := shard.Search(ctx, q, &zoekt.SearchOptions{ChunkMatches: true})
	if err != nil {
		return nil, err
	}
	if res == nil || res.FilesSkipped != 0 || res.ShardsSkipped != 0 || res.Crashes != 0 {
		return nil, unavailable
	}
	for _, f := range res.Files {
		if f.Repository != in.Source.Repo || len(f.Branches) == 0 {
			return nil, unavailable
		}
		id, ok := ids[key{f.FileName, f.Branches[0]}]
		if !ok || counts[id] != 0 {
			return nil, unavailable
		}
		for _, chunk := range f.ChunkMatches {
			counts[id] += len(chunk.Ranges)
		}
	}
	return counts, ctx.Err()
}

func searchMonoShard(ctx context.Context, shard zoekt.Searcher, st *indexSnapshot, q Query, p Publication) (Batch, error) {
	var paths query.Q
	switch q.Scope.Kind {
	case "", search.ScopeAllCode:
		if len(q.Paths) > 0 {
			return Batch{}, search.ErrInvalidScopeSelector
		}
	case search.ScopeService:
		if q.Scope.Repository != st.repo.Name || q.Scope.ServiceKey == "" {
			return Batch{}, search.ErrScopeNotFound
		}
		var err error
		paths, err = servicequery.PartitionPaths(q.Paths)
		if err != nil || paths == nil {
			return Batch{}, search.ErrScopeNotFound
		}
	default:
		return Batch{}, search.ErrInvalidScopeSelector
	}
	result, scores, err := search.PartitionCandidates(ctx, st, shard, q.Expression, q.Options, paths)
	if err != nil {
		return Batch{}, err
	}
	return Batch{Target: p, Result: *result, Scores: scores}, nil
}
