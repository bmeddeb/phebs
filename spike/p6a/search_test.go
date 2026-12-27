package p6a

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/store"
)

type routingCatalog struct {
	Catalog
	repos   []store.Repo
	revoked atomic.Bool
}

func (s *routingCatalog) ListRepos(context.Context) ([]store.Repo, error) {
	return s.repos, nil
}

func (s *routingCatalog) ListPermittedRepos(_ context.Context, identities []string) ([]string, error) {
	if !slices.Equal(identities, []string{"reader"}) || s.revoked.Load() {
		return nil, nil
	}
	var names []string
	for _, repo := range s.repos {
		names = append(names, repo.Name)
	}
	return names, nil
}

func publishHead(r *Registry, repo, commit string) error {
	g, err := r.Claim(repo)
	if err != nil {
		return err
	}
	_, err = r.Publish(Publication{Grant: g, Head: commit, Digest: "root-" + commit,
		Revisions: []store.IndexedRevision{{Selector: "HEAD", Branch: "HEAD", Commit: commit}}})
	return err
}

func routingFixture(t *testing.T, owners ...string) (*Coordinator, *routingCatalog) {
	t.Helper()
	st := &routingCatalog{}
	peers := map[string]Peer{}
	for _, owner := range owners {
		peers[owner] = rpcTestPeer{}
	}
	c, err := NewCoordinator(t.TempDir(), st, peers, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	for i, owner := range owners {
		name := fmt.Sprintf("repo-%d", i)
		st.repos = append(st.repos, store.Repo{Name: name, TypedIncarnation: "current"})
		if _, _, err := c.registry.Place(name, "current", owner, []string{owner}); err != nil {
			t.Fatal(err)
		}
		if err := publishHead(c.registry, name, strings.Repeat("a", 40)); err != nil {
			t.Fatal(err)
		}
	}
	return c, st
}

func hitBatch(p Publication) Batch {
	file := search.FileResult{Repo: p.Grant.Repo, Path: "needle.go", Ref: p.Head}
	return Batch{Target: p, Result: search.Result{Files: []search.FileResult{file}, Stats: search.Stats{FileCount: 1}}, Scores: []float64{1}}
}

func TestSearchRequiresCoverageAfterCap(t *testing.T) {
	for _, fault := range []string{"missing", "duplicate", "owner", "epoch", "commit", "repository", "score", "late-error"} {
		t.Run(fault, func(t *testing.T) {
			c, _ := routingFixture(t, "one", "one")
			c.peers["one"] = rpcTestPeer{query: func(_ context.Context, q Query, emit func(Batch) error) error {
				if len(q.Targets) != 2 {
					t.Error("targets for one owner were split")
					return unavailable
				}
				if err := emit(hitBatch(q.Targets[0])); err != nil {
					return err
				}
				b := hitBatch(q.Targets[1])
				switch fault {
				case "missing":
					return nil
				case "duplicate":
					b = hitBatch(q.Targets[0])
				case "owner":
					b.Target.Grant.Owner = "foreign"
				case "epoch":
					b.Target.Grant.Epoch++
				case "commit":
					b.Result.Files[0].Ref = "old"
				case "repository":
					b.Result.Files[0].Repo = "hidden"
				case "score":
					b.Scores[0] = math.NaN()
				}
				if err := emit(b); err != nil {
					return err
				}
				if fault == "late-error" {
					return errors.New("private worker path")
				}
				return nil
			}}
			v := c.View("reader", false)
			scope, opts := search.ScopeSelector{}, search.Options{MaxMatches: 1}
			if got, err := v.SearchScoped(t.Context(), scope, "needle", opts); got != nil || err != search.ErrWholeGenerationChanged {
				t.Fatalf("ranked query returned %+v, %v", got, err)
			}
			var emitted int
			stats, receipt, err := v.StreamScoped(t.Context(), scope, "needle", opts, func(b *search.Result) {
				emitted += len(b.Files)
			})
			if emitted != 1 || stats != nil || receipt != nil || err != search.ErrWholeGenerationChanged {
				t.Fatalf("stream emitted %d, stats %v, receipt %v, error %v", emitted, stats, receipt, err)
			}
		})
	}
}

func TestSearchDeliveryFence(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		stream, before, revoke, twice bool
		wantCalls, wantEmitted        int
		wantSuccess                   bool
	}{
		{name: "ranked revoke after last reply", revoke: true, wantCalls: 1},
		{name: "revoke before emission", stream: true, before: true, revoke: true, wantCalls: 1},
		{name: "revoke before receipt", stream: true, revoke: true, wantCalls: 1, wantEmitted: 1},
		{name: "ranked retry after last reply", wantCalls: 2, wantSuccess: true},
		{name: "stream retry before delivery", stream: true, before: true, wantCalls: 2, wantEmitted: 1, wantSuccess: true},
		{name: "stream never retries after delivery", stream: true, wantCalls: 1, wantEmitted: 1},
		{name: "retry limit", twice: true, wantCalls: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, st := routingFixture(t, "one")
			calls := 0
			newHead := strings.Repeat("b", 40)
			c.peers["one"] = rpcTestPeer{query: func(_ context.Context, q Query, emit func(Batch) error) error {
				calls++
				mutate := func() error {
					if tc.revoke {
						st.revoked.Store(true)
						return nil
					}
					if calls == 1 || tc.twice {
						return publishHead(c.registry, q.Targets[0].Grant.Repo, newHead)
					}
					return nil
				}
				if tc.before {
					if err := mutate(); err != nil {
						t.Error(err)
					}
				}
				if err := emit(hitBatch(q.Targets[0])); err != nil {
					return err
				}
				if !tc.before {
					if err := mutate(); err != nil {
						t.Error(err)
					}
				}
				return nil
			}}
			v := c.View("reader", false)
			var err error
			var got *search.Result
			emitted := 0
			if tc.stream {
				var st *search.Stats
				var receipt *search.ScopeReceipt
				st, receipt, err = v.StreamScoped(t.Context(), search.ScopeSelector{}, "needle", search.Options{}, func(b *search.Result) { emitted++; got = b })
				if (st != nil) != tc.wantSuccess || (receipt != nil) != tc.wantSuccess {
					t.Fatalf("unexpected stream completion %v, %v", st, receipt)
				}
			} else {
				got, err = v.SearchScoped(t.Context(), search.ScopeSelector{}, "needle", search.Options{})
				if !tc.wantSuccess && got != nil {
					t.Fatal("ranked result escaped")
				}
			}
			if calls != tc.wantCalls || emitted != tc.wantEmitted {
				t.Fatalf("%d calls, %d batches", calls, emitted)
			}
			if tc.wantSuccess {
				if err != nil || got == nil || len(got.Files) != 1 || got.Files[0].Ref != newHead {
					t.Fatalf("wrong retry result %v, %v", got, err)
				}
			} else if err != search.ErrWholeGenerationChanged {
				t.Fatalf("unexpected final status: %v", err)
			}
		})
	}
}

func TestSearchCancelsAndJoinsOtherOwners(t *testing.T) {
	c, _ := routingFixture(t, "one", "two")
	started, stopped := make(chan struct{}), make(chan struct{})
	c.peers["one"] = rpcTestPeer{query: func(ctx context.Context, _ Query, _ func(Batch) error) error {
		close(started)
		<-ctx.Done()
		close(stopped)
		return ctx.Err()
	}}
	c.peers["two"] = rpcTestPeer{query: func(ctx context.Context, _ Query, _ func(Batch) error) error {
		select {
		case <-started:
			return errors.New("private failure")
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	got, err := c.View("reader", false).SearchScoped(ctx, search.ScopeSelector{}, "needle", search.Options{})
	if ctx.Err() != nil || err != search.ErrWholeGenerationChanged || got != nil {
		t.Fatalf("failed to cancel: %v, %v", got, err)
	}
	select {
	case <-stopped:
	default:
		t.Fatal("search returned before sibling worker stopped")
	}
}

func TestSearchAdmissionSeparatesTraffic(t *testing.T) {
	c, _ := routingFixture(t, "one")
	started := make(chan struct{}, cap(c.agents))
	c.peers["one"] = rpcTestPeer{query: func(ctx context.Context, q Query, emit func(Batch) error) error {
		if q.Expression == "hold" {
			started <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		}
		return emit(Batch{Target: q.Targets[0]})
	}}
	query := func(ctx context.Context, agent bool, expr string) (*search.Result, error) {
		return c.View("reader", agent).SearchScoped(ctx, search.ScopeSelector{}, expr, search.Options{})
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	full, release := context.WithCancel(ctx)
	defer release()
	done := make(chan error, cap(c.agents))
	for range cap(c.agents) {
		go func() { _, err := query(full, true, "hold"); done <- err }()
	}
	for range cap(c.agents) {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("agent lane did not fill")
		}
	}
	canceled, stop := context.WithCancel(ctx)
	stop()
	if got, err := query(canceled, true, "next"); !errors.Is(err, context.Canceled) || got != nil {
		t.Fatalf("accepted waiting agent: %v, %v", got, err)
	}
	if got, err := query(ctx, false, "next"); err != nil || got == nil || got.Scope == nil || got.Stats.FileCount != 0 {
		t.Fatalf("interactive query blocked: %v, %v", got, err)
	}
	release()
	for range cap(c.agents) {
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("agent cancellation: %v", err)
		}
	}
	if len(c.agents) != 0 || len(c.interactive) != 0 {
		t.Fatal("leaked admission slot")
	}
}

// The smaller repository name arrives last. Equal scores must still pick
// that repository when there is only one slot for the ranked result.
func TestSearchOutOfOrderTie(t *testing.T) {
	c, _ := routingFixture(t, "late", "early")
	early := make(chan struct{})
	c.peers["early"] = rpcTestPeer{query: func(_ context.Context, q Query, emit func(Batch) error) error {
		defer close(early)
		return emit(hitBatch(q.Targets[0]))
	}}
	c.peers["late"] = rpcTestPeer{query: func(ctx context.Context, q Query, emit func(Batch) error) error {
		select {
		case <-early:
			return emit(hitBatch(q.Targets[0]))
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	got, err := c.View("reader", false).SearchScoped(t.Context(), search.ScopeSelector{}, "needle", search.Options{MaxMatches: 1})
	if err != nil || got == nil || len(got.Files) != 1 || got.Files[0].Repo != "repo-0" || got.Scope == nil || len(got.Scope.Revisions) != 1 || got.Scope.Revisions[0].Repository != "repo-0" {
		t.Fatalf("bad ranked result or scope: %+v %v", got, err)
	}
}

func TestSearchRejectsInvalidAdmission(t *testing.T) {
	c, _ := routingFixture(t, "one")
	// This peer has no Search implementation. No request may reach it.
	v := c.View("reader", true)
	scope, opts := search.ScopeSelector{}, search.Options{}
	if stats, receipt, err := v.StreamScoped(t.Context(), scope, "needle", opts, nil); err == nil || stats != nil || receipt != nil {
		t.Fatalf("nil sink: %v %v %v", stats, receipt, err)
	}
	if got, err := v.SearchScoped(t.Context(), scope, "rev:first rev:second needle", opts); got != nil || !errors.Is(err, search.ErrInvalidQuery) {
		t.Fatalf("invalid revisions: %v %v", got, err)
	}
	service := search.ScopeSelector{Kind: search.ScopeService, Repository: "repo-0", ServiceKey: "orders"}
	if got, err := c.View("other", false).SearchScoped(t.Context(), service, "needle", opts); got != nil || !errors.Is(err, search.ErrScopeNotFound) {
		t.Fatalf("hidden service: %v %v", got, err)
	}
}

func TestMetadataAndClientFences(t *testing.T) {
	c, st := routingFixture(t, "alpha")
	v := c.View("reader", false).(*view)
	first, ok := v.admit()
	if !ok {
		t.Fatal("first client slot unavailable")
	}
	defer first()
	second, ok := c.View("READER", false).(*view).admit()
	if !ok {
		t.Fatal("second client slot unavailable")
	}
	if _, ok := v.admit(); ok {
		t.Fatal("client exceeded its budget")
	}
	second()
	st.repos[0].IsFork = true
	got, err := v.SearchScoped(t.Context(), search.ScopeSelector{}, "needle fork:no", search.Options{})
	if got != nil || !search.RetryGeneration(err) {
		t.Fatal("metadata no longer matches the worker")
	}
}

// Only a retried ranked read can delay the next publication. It must
// release that reservation even when the caller's deadline expires.
func TestRetryPublicationTurn(t *testing.T) {
	c, _ := routingFixture(t, "one")
	calls := 0
	var pending Publication
	c.peers["one"] = rpcTestPeer{query: func(ctx context.Context, q Query, emit func(Batch) error) error {
		calls++
		if calls == 1 {
			if err := publishHead(c.registry, "repo-0", strings.Repeat("a", 40)); err != nil {
				return err
			}
		} else {
			g, err := c.registry.Claim("repo-0")
			if err != nil {
				return err
			}
			pending = q.Targets[0]
			pending.Grant = g
			wait, cancel := context.WithTimeout(ctx, 5*time.Millisecond)
			defer cancel()
			if _, err := c.publish(wait, pending); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("retry did not hold a bounded publication turn: %v", err)
			}
		}
		return emit(hitBatch(q.Targets[0]))
	}}
	got, err := c.View("reader", false).SearchScoped(t.Context(), search.ScopeSelector{}, "needle", search.Options{})
	if err != nil || got == nil || calls != 2 {
		t.Fatalf("expected one retry, got %+v, %v, calls=%d", got, err, calls)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := c.publish(ctx, pending); err != nil {
		t.Fatal(err)
	}
}
