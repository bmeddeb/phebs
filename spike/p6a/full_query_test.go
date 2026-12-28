//go:build linux && phebs_p6_full

package p6a

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/servicequery"
)

// A single pinned checkpoint covers both hosts. A mutable ACL can still
// revoke this test principal during fan-out or inside a stream callback.
type fullView struct {
	mu               sync.RWMutex
	current, service *fullGeneration
	peers            [2]*fullPeer
	denied           atomic.Bool
}

func (v *fullView) SearchScoped(ctx context.Context, scope search.ScopeSelector, expr string, opts search.Options) (*search.Result, error) {
	return v.run(ctx, scope, expr, opts, nil)
}

func (v *fullView) StreamScoped(ctx context.Context, scope search.ScopeSelector, expr string, opts search.Options, sink func(*search.Result)) (*search.Stats, *search.ScopeReceipt, error) {
	if sink == nil {
		return nil, nil, search.ErrInvalidQuery
	}
	r, err := v.run(ctx, scope, expr, opts, sink)
	if err != nil {
		return nil, nil, err
	}
	return &r.Stats, r.Scope, nil
}

func (v *fullView) run(ctx context.Context, scope search.ScopeSelector, expr string, opts search.Options, sink func(*search.Result)) (*search.Result, error) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	v.mu.RLock()
	defer v.mu.RUnlock()
	g := v.current
	if scope.Kind == search.ScopeService {
		g = v.service
	}
	if v.denied.Load() || g == nil || g.cp == nil || g.cp.Plan == nil || !g.cp.Plan.valid() || !fullHex(g.root) {
		return nil, unavailable
	}
	cp := g.cp
	scope, rev, err := search.ResolveScope(ctx, fullSearchSnapshot(cp.Repo, cp.Plan.Commit), scope, expr)
	if err != nil {
		return nil, err
	}
	if rev != "HEAD" || opts.ContextLines != 0 {
		return nil, search.ErrInvalidQuery
	}
	if opts.MaxMatches <= 0 {
		opts.MaxMatches = 50
	}
	opts.MaxMatches = min(opts.MaxMatches, 500)
	req := fullRequest{Op: "query", Repo: cp.Repo, Commit: cp.Plan.Commit, Expression: expr, Limit: opts.MaxMatches}
	var auth servicequery.Authority
	if scope.Kind == search.ScopeService {
		var ok bool
		auth, ok = g.bindings[[2]string{scope.ServiceKey, expr}]
		req.Paths = g.paths[scope.ServiceKey]
		if !ok || scope.Repository != cp.Repo || auth.Repository != cp.Repo || auth.ServiceKey != scope.ServiceKey ||
			auth.RevisionCommit != req.Commit || auth.RepositorySearchGeneration != "sha256:"+g.root ||
			len(req.Paths) == 0 || len(req.Paths) != auth.PathCount ||
			auth.PathDigest != monoHash("phebs-service-query-paths-v1", req.Paths) ||
			auth.ExpressionDigest != fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("phebs-service-query-expression-v1\x00"+expr))) ||
			servicequery.ValidatePartitionAuthority(auth) != nil {
			return nil, search.ErrScopeNotFound
		}
	}
	var leases [2]string
	for i, p := range v.peers {
		if p == nil {
			return nil, unavailable
		}
		leases[i] = p.grant()
		if leases[i] == "" {
			return nil, unavailable
		}
	}
	valid := func() bool {
		return !v.denied.Load() && ctx.Err() == nil && leases[0] == v.peers[0].grant() && leases[1] == v.peers[1].grant()
	}
	if !valid() {
		return nil, unavailable
	}
	var replies [2]fullMatches
	if err := bothPeers(ctx, v, func(ctx context.Context, i int, p *fullPeer) error {
		q := req
		q.Lease = leases[i]
		r, err := p.rpc(ctx, q)
		if err != nil {
			return fmt.Errorf("%w: query owner %d: %w", unavailable, i, err)
		}
		replies[i] = r.Matches
		return nil
	}); err != nil {
		return nil, err
	}
	result, err := fullMerge(cp, req, replies)
	if err != nil {
		return nil, err
	}
	if scope.Kind == search.ScopeService {
		receipt, err := search.PartitionServiceReceipt(scope, expr, result, auth)
		if err != nil {
			return nil, err
		}
		result.Scope = &receipt
	}
	result.Stats.DurationMS = time.Since(start).Milliseconds()
	if !valid() {
		return nil, unavailable
	}
	// A single ranked batch can only be emitted after full coverage.
	if sink != nil && len(result.Files) > 0 {
		sink(result)
		if !valid() {
			return nil, unavailable
		}
	}
	return result, nil
}

// Every owner must acknowledge each physical shard in receipt order,
// including a shard with no hits or with all hits below the local cap.
// The response also binds the complete receipt list, so a valid ID alone
// cannot stand in for a different file, input, or metadata generation.
func fullMerge(cp *fullCheckpoint, q fullRequest, replies [2]fullMatches) (*search.Result, error) {
	count := len(cp.Plan.Cold) + cp.Plan.Epoch
	if count <= 0 || count > fullMaxShards || q.Commit != cp.Plan.Commit || q.Repo != cp.Repo || q.Limit <= 0 || q.Limit > 500 {
		return nil, unavailable
	}
	var seen [fullMaxShards]bool
	paths := make(map[string]bool)
	acc := accumulator{limit: q.Limit}
	total := 0
	for owner, reply := range replies {
		expected := cp.Receipts[owner]
		if len(expected) == 0 || len(expected) != len(reply.IDs) || len(reply.Files) > q.Limit || reply.ReceiptDigest != fullReceiptDigest(expected) {
			return nil, unavailable
		}
		for i, r := range expected {
			if r.ID != reply.IDs[i] || r.ID < 0 || r.ID >= count || seen[r.ID] || r.Repo != cp.Repo || r.Commit != q.Commit {
				return nil, unavailable
			}
			seen[r.ID] = true
			total++
		}
		for _, f := range reply.Files {
			if paths[f.Path] || len(q.Paths) > 0 && !inMonoScope(q.Paths, f.Path) {
				return nil, unavailable
			}
			paths[f.Path] = true
		}
		b := Batch{Target: Publication{Grant: Grant{Repo: q.Repo}}, Result: search.Result{Files: reply.Files}, Scores: reply.Scores}
		if err := acc.accept(b, q.Commit, Query{}); err != nil {
			return nil, err
		}
	}
	if total != count {
		return nil, unavailable
	}
	return acc.finish(Query{Expression: q.Expression})
}

func TestFullQueryCoverage(t *testing.T) {
	const repo = "fixture"
	commit := fullHistory[0].commit
	cp := &fullCheckpoint{Repo: repo, Plan: &fullPlan{Commit: commit, Cold: make([]fullShard, 2)}}
	req := fullRequest{Repo: repo, Commit: commit, Expression: "needle", Limit: 1}
	var replies [2]fullMatches
	for i, path := range []string{"z.go", "a.go"} {
		cp.Receipts[i] = []fullReceipt{{ID: i, Repo: repo, Commit: commit}}
		replies[i] = fullMatches{IDs: []int{i}, ReceiptDigest: fullReceiptDigest(cp.Receipts[i]),
			Files: []search.FileResult{{Repo: repo, Ref: commit, Path: path}}, Scores: []float64{1}}
	}
	r, err := fullMerge(cp, req, replies)
	must(t, err)
	if len(r.Files) != 1 || r.Files[0].Path != "a.go" {
		t.Fatal("equal-score order changed at the global limit")
	}
	for _, alter := range []func(*fullMatches){
		func(m *fullMatches) { m.ReceiptDigest = replies[0].ReceiptDigest },
		func(m *fullMatches) { m.IDs = nil },
		func(m *fullMatches) { m.IDs = []int{0} },
		func(m *fullMatches) { m.Scores = nil },
		func(m *fullMatches) { m.Files = replies[0].Files },
	} {
		bad := replies
		alter(&bad[1])
		if r, err := fullMerge(cp, req, bad); err == nil || r != nil {
			t.Fatal("accepted invalid owner reply")
		}
	}
	v := &fullView{}
	if st, receipt, err := v.StreamScoped(t.Context(), search.ScopeSelector{}, req.Expression, search.Options{}, func(*search.Result) { t.Fatal("emitted unavailable batch") }); err == nil || st != nil || receipt != nil {
		t.Fatal("stream completed without a generation")
	}
}
