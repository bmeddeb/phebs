package search

import (
	"context"
	"fmt"

	"github.com/sourcegraph/zoekt"
	"github.com/sourcegraph/zoekt/query"

	"github.com/bmeddeb/phebs/internal/store"
)

// PartitionCandidates runs the bounded P6B experiment on a single mapped
// shard. The coordinator supplies the authorized repository snapshot and,
// for a service, its exact path predicate. The shard is small enough to
// return every candidate before replacing the partition-local tiebreaker.
func PartitionCandidates(ctx context.Context, st store.Store, shard zoekt.Searcher, raw string, opts Options, paths query.Q) (*Result, []float64, error) {
	repos, err := st.ListRepos(ctx)
	if err != nil || len(repos) != 1 || repos[0].Deleting || repos[0].IndexedAnalysisUnit != nil {
		return nil, nil, ErrWholeGenerationChanged
	}
	repo := repos[0]
	q, selector, err := compileQuery(ctx, st, nil, raw)
	if err != nil {
		return nil, nil, err
	}
	if selector == "" {
		selector = "HEAD"
	}
	rev, ok := indexedRevision(repo, selector)
	if !ok {
		return nil, nil, ErrWholeGenerationChanged
	}
	if paths == nil {
		q = scopeQuery(map[string][]string{rev.Branch: {repo.Name}}, q)
		q = query.Simplify(query.NewAnd(q, query.NewRepoSet(repo.Name)))
	} else {
		// The service handler always uses HEAD and compiles the expression
		// directly. Do not rewrite service terms as repository metadata.
		if selector != "HEAD" {
			return nil, nil, ErrInvalidQuery
		}
		q, err = query.Parse(raw)
		if err != nil {
			return nil, nil, invalidQueryWrap(err)
		}
		q = query.Simplify(query.NewAnd(query.NewRepoSet(repo.Name),
			&query.Branch{Pattern: rev.Branch, Exact: true}, q, paths))
	}
	// A type:repo subquery requires a whole-repository expansion before
	// partition dispatch. Evaluating it locally could silently omit hits.
	unsupported := false
	query.Map(q, func(term query.Q) query.Q {
		if typed, ok := term.(*query.Type); ok && typed.Type == query.TypeRepo {
			unsupported = true
		}
		return term
	})
	if unsupported {
		return nil, nil, invalidQueryf("type:repo requires whole-repository expansion")
	}
	options := opts.zoektWithin(ctx)
	options.MaxDocDisplayCount = 500
	res, err := shard.Search(ctx, q, options)
	if err != nil {
		return nil, nil, fmt.Errorf("partition search: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if res == nil || res.Crashes != 0 || res.ShardsSkipped != 0 || res.FilesSkipped != 0 || len(res.Files) > options.MaxDocDisplayCount {
		return nil, nil, ErrWholeGenerationChanged
	}
	versions := map[string]string{repo.Name: rev.Commit}
	filterResultVersions(res, versions)
	scores := make([]float64, len(res.Files))
	for i, f := range res.Files {
		scores[i] = f.Score
	}
	return toResult(res, versions), scores, nil
}
