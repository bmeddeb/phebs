package p6a

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/servicequery"
)

// Keep the previous HEAD only across routine edits. A selector, service
// catalog, assignment or incarnation change fences the affected request.
func (m *monoCoordinator) pin() (*monoGeneration, func()) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	g := m.current
	if g != nil {
		g.pins.Add(1)
		return g, g.pins.Done
	}
	return nil, func() {}
}

func (m *monoCoordinator) valid(g *monoGeneration, scope search.ScopeSelector) bool {
	if g == nil {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	desired := m.desired
	if m.current == nil || len(g.root.Revisions) != len(desired.Refs)+1 {
		return false
	}
	if scope.Kind == search.ScopeService && (g != m.current || g.root.Revisions[0].Commit != desired.Head || g.root.CatalogDigest != m.desiredCatalog) {
		return false
	}
	if len(desired.Commits) != len(desired.Refs) {
		return false
	}
	for _, rev := range g.root.Revisions[1:] {
		branch := desired.Refs[rev.Selector]
		if strings.HasPrefix(branch, "refs/tags/") {
			branch += "^{commit}"
		}
		if branch != rev.Branch || desired.Commits[rev.Selector] != rev.Commit {
			return false
		}
	}
	reg := m.c.registry
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	for _, p := range g.root.Buckets {
		a := reg.slots[p.Grant.Repo]
		if a == nil || a.grant.Epoch != p.Grant.Epoch || a.grant.Owner != p.Grant.Owner {
			return false
		}
	}
	return true
}

func (m *monoCoordinator) routes(ctx context.Context, v *view, g *monoGeneration, scope search.ScopeSelector, rev string) (routing, error) {
	rows, err := m.c.st.ListRepos(ctx)
	if err != nil || len(rows)+m.count > rpcTargetLimit {
		return nil, unavailable
	}
	allowed, err := m.c.st.ListPermittedRepos(ctx, []string{v.identity})
	if err != nil {
		return nil, unavailable
	}
	result := routing{}
	for _, row := range rows {
		if row.Deleting || !slices.Contains(allowed, row.Name) || scope.Kind == search.ScopeService && row.Name != scope.Repository {
			continue
		}
		if row.IndexedAnalysisUnit != nil {
			return nil, unavailable
		}
		var targets []Publication
		if row.Name == m.name {
			if !m.valid(g, scope) {
				return nil, unavailable
			}
			targets = g.root.Buckets
		} else {
			if scope.Kind == search.ScopeService {
				return nil, search.ErrScopeNotFound
			}
			p, ok := m.c.registry.Current(row.Name)
			if !ok || p.Partition != nil {
				return nil, unavailable
			}
			targets = []Publication{p}
		}
		for _, p := range targets {
			if p.Grant.Incarnation != row.TypedIncarnation || !p.flags(row.IsFork, row.IsArchived, row.IsPublic) || m.c.peer(p.Grant.Owner) == nil {
				return nil, unavailable
			}
			for _, r := range p.Revisions {
				if r.Selector == rev {
					result[p.Grant.Repo] = route{p, r.Commit}
					break
				}
			}
		}
	}
	if len(result) == 0 {
		if scope.Kind == search.ScopeService {
			return nil, search.ErrScopeNotFound
		}
		if rev != "HEAD" {
			return nil, fmt.Errorf("revision %q is not indexed in any visible repository", rev)
		}
	}
	return result, ctx.Err()
}

func inMonoScope(paths []string, path string) bool {
	for _, parent := range paths {
		if path == parent || strings.HasPrefix(path, parent+"/") {
			return true
		}
	}
	return false
}

func (m *monoCoordinator) run(ctx context.Context, v *view, q Query, rev string, sink func(*search.Result)) (*search.Result, error) {
	g, release := m.pin()
	defer release()
	plan, err := m.routes(ctx, v, g, q.Scope, rev)
	if err != nil {
		return nil, err
	}
	valid := func() bool {
		next, err := m.routes(ctx, v, g, q.Scope, rev)
		return err == nil && ctx.Err() == nil && maps.EqualFunc(plan, next, func(a, b route) bool { return reflect.DeepEqual(a, b) })
	}
	var auth servicequery.Authority
	// Service search has a single ranked result batch, even over SSE.
	a := &accumulator{limit: q.Options.MaxMatches, sink: sink}
	if q.Scope.Kind == search.ScopeService {
		if rev != "HEAD" || g == nil {
			return nil, search.ErrScopeNotFound
		}
		prepared, ok := g.services[q.Scope.ServiceKey]
		if !ok {
			return nil, search.ErrScopeNotFound
		}
		auth, q.Paths, err = prepared.Bind(q.Expression)
		if err != nil {
			return nil, search.ErrInvalidQuery
		}
		a.sink = nil
	}
	// Use the same bounded score merge as a fleet of whole repositories,
	// after replacing the physical ordinal and verifying every citation.
	all := Query{Scope: search.ScopeSelector{Kind: search.ScopeAllCode}, Expression: q.Expression, Options: q.Options}
	err = v.collectBatches(ctx, q, plan, func(b Batch, target route) error {
		if b.Target.Partition != nil {
			if g == nil {
				return unavailable
			}
			if q.Scope.Kind == search.ScopeService {
				for _, f := range b.Result.Files {
					if !inMonoScope(q.Paths, f.Path) {
						return unavailable
					}
				}
			}
			if err := g.root.Ranks.rank(&b, rev, a.limit); err != nil {
				return err
			}
			b.Target.Grant.Repo = m.name
		} else if !m.c.registry.Valid(b.Target) {
			return unavailable
		}
		if a.sink != nil && len(b.Result.Files) > 0 && !valid() {
			return unavailable
		}
		return a.accept(b, target.commit, all)
	})
	if err != nil {
		return nil, err
	}
	result, err := a.finish(all)
	if err != nil {
		return nil, err
	}
	if q.Scope.Kind == search.ScopeService {
		receipt, err := search.PartitionServiceReceipt(q.Scope, q.Expression, result, auth)
		if err != nil {
			return nil, err
		}
		result.Scope = &receipt
	}
	if !valid() {
		return nil, unavailable
	}
	if sink != nil && a.sink == nil && len(result.Files) > 0 {
		sink(result)
		if !valid() {
			return nil, unavailable
		}
	}
	return result, nil
}
