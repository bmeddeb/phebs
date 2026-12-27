package p6a

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/servicequery"
)

// View takes the authenticated identity from the embedding test server.
// The principal and traffic class cannot be selected in a query.
func (c *Coordinator) View(identity string, agent bool) search.ScopedSearcher {
	pool := c.interactive
	if agent {
		pool = c.agents
	}
	return &view{c, strings.ToLower(identity), pool}
}

// Keep counters only for admitted requests, never for queued clients.
type client struct {
	identity string
	pool     chan struct{}
}

func (v *view) admit() (func(), bool) {
	v.quota.Lock()
	defer v.quota.Unlock()
	key := client{v.identity, v.pool}
	if v.active[key] >= 2 {
		return nil, false
	}
	v.active[key]++
	return func() {
		v.quota.Lock()
		defer v.quota.Unlock()
		v.active[key]--
		if v.active[key] == 0 {
			delete(v.active, key)
		}
	}, true
}

type view struct {
	*Coordinator
	identity string
	pool     chan struct{}
}

func (v *view) SearchScoped(ctx context.Context, scope search.ScopeSelector, expr string, opts search.Options) (*search.Result, error) {
	return v.run(ctx, scope, expr, opts, nil)
}
func (v *view) StreamScoped(ctx context.Context, scope search.ScopeSelector, expr string, opts search.Options, sink func(*search.Result)) (*search.Stats, *search.ScopeReceipt, error) {
	if sink == nil {
		return nil, nil, search.ErrInvalidQuery
	}
	r, err := v.run(ctx, scope, expr, opts, sink)
	if err != nil {
		return nil, nil, err
	}
	return &r.Stats, r.Scope, nil
}

var unavailable = search.ErrWholeGenerationChanged

func (v *view) run(ctx context.Context, scope search.ScopeSelector, expr string, opts search.Options, sink func(*search.Result)) (*search.Result, error) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, rpcSearchTimeout)
	defer cancel()
	select {
	case v.pool <- struct{}{}:
		defer func() { <-v.pool }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	release, ok := v.admit()
	if !ok {
		return nil, unavailable
	}
	defer release()
	scope, rev, err := search.ResolveScope(ctx, v.st, scope, expr)
	if err != nil {
		if errors.Is(err, search.ErrInvalidQuery) || errors.Is(err, search.ErrInvalidScopeSelector) {
			return nil, err
		}
		return nil, unavailable
	}
	if opts.MaxMatches <= 0 {
		opts.MaxMatches = 50
	}
	opts.MaxMatches = min(opts.MaxMatches, 500)
	if v.mono != nil {
		r, err := v.mono.run(ctx, v, Query{Scope: scope, Expression: expr, Options: opts}, rev, sink)
		if err == nil {
			r.Stats.DurationMS = time.Since(start).Milliseconds()
		}
		return r, err
	}
	for attempt := 0; ; attempt++ {
		// Simultaneous updates to distinct repositories can otherwise
		// overtake both attempts. Never wait here behind a streaming sink.
		if attempt == 1 && sink == nil {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case v.publication <- struct{}{}:
				defer func() { <-v.publication }()
			}
		}
		plan, err := v.plan(ctx, scope, rev)
		if err != nil {
			return nil, err
		}
		q := Query{Scope: scope, Expression: expr, Options: opts}
		merged := &accumulator{sink: sink, limit: opts.MaxMatches}
		err = v.gather(ctx, q, rev, plan, merged)
		if err == nil {
			result, finishErr := merged.finish(q)
			if finishErr != nil {
				return nil, finishErr
			}
			if v.current(ctx, scope, rev, plan) {
				result.Stats.DurationMS = time.Since(start).Milliseconds()
				return result, nil
			}
			err = unavailable
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Retry only an overtaken generation, never a missing acknowledgement,
		// access error or stream that already emitted a batch.
		if attempt != 0 || merged.emitted || !errors.Is(err, unavailable) || !v.overtaken(plan) {
			return nil, err
		}
	}
}

type route struct {
	pub    Publication
	commit string
}
type routing map[string]route

func (v *view) plan(ctx context.Context, scope search.ScopeSelector, rev string) (routing, error) {
	repos, err := v.st.ListRepos(ctx)
	if err != nil || len(repos) > rpcTargetLimit {
		return nil, unavailable
	}
	allowed, err := v.st.ListPermittedRepos(ctx, []string{v.identity})
	if err != nil {
		return nil, unavailable
	}
	plan := routing{}
	for _, r := range repos {
		if r.Deleting || !slices.Contains(allowed, r.Name) || scope.Kind == search.ScopeService && scope.Repository != r.Name {
			continue
		}
		p, ok := v.registry.Current(r.Name)
		if !ok || p.Grant.Incarnation != r.TypedIncarnation || !p.flags(r.IsFork, r.IsArchived, r.IsPublic) || v.peer(p.Grant.Owner) == nil {
			return nil, unavailable
		}
		for _, entry := range p.Revisions {
			if entry.Selector == rev {
				plan[r.Name] = route{p, entry.Commit}
				break
			}
		}
	}
	if len(plan) == 0 {
		if scope.Kind == search.ScopeService {
			return nil, search.ErrScopeNotFound
		}
		if rev != "HEAD" {
			return nil, fmt.Errorf("revision %q is not indexed in any visible repository", rev)
		}
	}
	return plan, nil
}
func (v *view) current(ctx context.Context, s search.ScopeSelector, rev string, p routing) bool {
	next, err := v.plan(ctx, s, rev)
	return err == nil && reflect.DeepEqual(p, next) && !v.overtaken(p) && ctx.Err() == nil
}
func (v *view) overtaken(p routing) bool {
	for _, r := range p {
		if !v.registry.Valid(r.pub) {
			return true
		}
	}
	return false
}

// Each worker is called once. A serialized callback bounds completed
// messages to one per worker. Reaching the display cap never cancels the
// remaining coverage checks. Always cancel and join on failure.
func (v *view) gather(ctx context.Context, q Query, rev string, plan routing, a *accumulator) error {
	return v.collectBatches(ctx, q, plan, func(b Batch, target route) error {
		if !v.registry.Valid(b.Target) || (a.sink != nil && len(b.Result.Files) > 0 && !v.current(ctx, q.Scope, rev, plan)) {
			return unavailable
		}
		return a.accept(b, target.commit, q)
	})
}

func (v *view) collectBatches(ctx context.Context, q Query, plan routing, accept func(Batch, route) error) error {
	groups := map[string][]Publication{}
	for _, r := range plan {
		id := r.pub.Grant.Owner
		groups[id] = append(groups[id], r.pub)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var failure error
	seen := map[string]bool{}
	for id, targets := range groups {
		wg.Go(func() {
			request := q
			request.Targets = targets
			err := v.peer(id).Search(ctx, request, func(b Batch) error {
				mu.Lock()
				defer mu.Unlock()
				g := b.Target.Grant
				target, ok := plan[g.Repo]
				if ctx.Err() != nil || !ok || g.Owner != id || seen[g.Repo] || !reflect.DeepEqual(target.pub, b.Target) {
					return unavailable
				}
				if err := accept(b, target); err != nil {
					return err
				}
				seen[g.Repo] = true
				return nil
			})
			if err != nil {
				mu.Lock()
				if failure == nil {
					failure = unavailable
					if errors.Is(err, search.ErrInvalidQuery) {
						failure = search.ErrInvalidQuery
					}
					if errors.Is(err, search.ErrScopeNotFound) {
						failure = search.ErrScopeNotFound
					}
					cancel()
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if failure != nil {
		return failure
	}
	if len(seen) != len(plan) {
		return unavailable
	}
	return ctx.Err()
}

type rankedFile struct {
	file  search.FileResult
	score float64
}
type accumulator struct {
	limit   int
	sink    func(*search.Result)
	emitted bool
	files   []rankedFile
	service *search.Result
}

func (a *accumulator) accept(b Batch, commit string, q Query) error {
	if len(b.Result.Files) > a.limit {
		return unavailable
	}
	paths := map[string]bool{}
	for _, file := range b.Result.Files {
		if file.Repo != b.Target.Grant.Repo || file.Ref != commit || file.Path == "" || paths[file.Path] {
			return unavailable
		}
		paths[file.Path] = true
	}
	if q.Scope.Kind == search.ScopeService {
		receipt := b.Result.Scope
		counts := stats(b.Result.Files)
		if !search.ValidServiceReceipt(q.Scope, q.Expression, &b.Result) || counts.FileCount != b.Result.Stats.FileCount || counts.MatchCount != b.Result.Stats.MatchCount {
			return unavailable
		}
		auth := receipt.Authority
		if auth.Repository != q.Scope.Repository || auth.ServiceKey != q.Scope.ServiceKey || auth.RevisionCommit != commit ||
			auth.RepositorySearchGeneration != b.Target.Digest || servicequery.ValidateAuthority(*auth) != nil {
			return unavailable
		}
		a.service = &b.Result
		if a.sink != nil && len(b.Result.Files) > 0 {
			a.emitted = true
			a.sink(&b.Result)
		}
		return nil
	}
	if len(b.Result.Files) != len(b.Scores) {
		return unavailable
	}
	for i, f := range b.Result.Files {
		score := b.Scores[i]
		if math.IsNaN(score) || math.IsInf(score, 0) {
			return unavailable
		}
		if a.sink == nil {
			a.files = append(a.files, rankedFile{f, score})
		}
	}
	if a.sink == nil {
		// Every (repository,path) occurs at most once. These are the first
		// three keys of boundFileBefore, so they fully order this merge.
		slices.SortFunc(a.files, func(x, y rankedFile) int {
			return cmp.Or(cmp.Compare(y.score, x.score), cmp.Compare(x.file.Repo, y.file.Repo), cmp.Compare(x.file.Path, y.file.Path))
		})
		if len(a.files) > a.limit {
			clear(a.files[a.limit:])
			a.files = a.files[:a.limit]
		}
		return nil
	}
	n := min(a.limit-len(a.files), len(b.Result.Files))
	if n > 0 {
		files := b.Result.Files[:n]
		for _, f := range files {
			a.files = append(a.files, rankedFile{file: f})
		}
		a.emitted = true
		a.sink(&search.Result{Files: files, Stats: stats(files)})
	}
	return nil
}

func stats(files []search.FileResult) search.Stats {
	s := search.Stats{FileCount: len(files)}
	for _, f := range files {
		for _, ch := range f.Chunks {
			s.MatchCount += len(ch.Ranges)
		}
	}
	return s
}

func (a *accumulator) finish(q Query) (*search.Result, error) {
	if q.Scope.Kind == search.ScopeService {
		if a.service == nil {
			return nil, unavailable
		}
		return a.service, nil
	}
	r := &search.Result{Files: make([]search.FileResult, len(a.files))}
	for i, f := range a.files {
		r.Files[i] = f.file
	}
	r.Stats = stats(r.Files)
	receipt, err := search.AllCodeReceipt(q.Expression, r)
	if err != nil {
		return nil, err
	}
	r.Scope = &receipt
	return r, nil
}
