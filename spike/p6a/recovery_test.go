package p6a

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/search"
)

// Interrupt only the reply path. The real process has verified the new
// index, but no assignment has yet committed it. Deliver its late reply.
type interruptedPeer struct {
	Peer
	once  sync.Once
	after func(Publication)
}

func (p *interruptedPeer) Build(ctx context.Context, req BuildRequest) (Publication, error) {
	pub, err := p.Peer.Build(ctx, req)
	if err == nil {
		p.once.Do(func() { p.after(pub) })
	}
	return pub, err
}

func TestFleetRecovery(t *testing.T) {
	checkRecovery(t, openSurreal)
}

func checkRecovery(t *testing.T, open func(testing.TB, string) Catalog) {
	ctx := t.Context()
	dir, first, second := t.TempDir(), t.TempDir(), t.TempDir()
	st := open(t, dir)
	defer func() { closeCatalog(t, st) }()
	f := makeCorpus(t, 3)
	f.seed(t, st)
	bin := indexBinary(t)
	a := startProcess(t, "alpha", first, bin, f.origins)
	b := startProcess(t, "beta", second, bin, f.origins)
	peers := map[string]Peer{"alpha": a, "beta": b}
	c, err := NewCoordinator(dir, st, peers, nil)
	must(t, err)
	defer func() {
		if c != nil {
			must(t, c.Close())
		}
	}()
	must(t, c.Reconcile(ctx, f.sources))
	check := func(identity, expr string, want int) {
		t.Helper()
		r, err := c.View(identity, false).SearchScoped(ctx, search.ScopeSelector{}, expr, search.Options{})
		must(t, err)
		if r.Scope == nil || len(r.Files) != want {
			t.Fatalf("%s: %d files, want %d", expr, len(r.Files), want)
		}
		for _, file := range r.Files {
			pub, ok := c.registry.Current(file.Repo)
			if !ok || file.Ref != pub.Head {
				t.Fatalf("wrong generation %+v", file)
			}
		}
	}
	check(readerID, "initialToken", 3)
	name := f.sources[1].Repo
	old, ok := c.registry.Current(name)
	if !ok || old.Grant.Owner != "alpha" {
		t.Fatal("unexpected initial placement")
	}
	f.advance(t, 1)
	var late Publication
	var lost time.Time
	var outage error
	c.peers["alpha"] = &interruptedPeer{Peer: a, after: func(pub Publication) {
		late = pub
		lost = time.Now()
		a.Stop()
		_, err := c.View(readerID, false).SearchScoped(ctx, search.ScopeSelector{}, "initialToken", search.Options{})
		if !search.RetryGeneration(err) {
			outage = errors.New("missing worker reported success")
		}
		r, err := c.View(restrictedID, true).SearchScoped(ctx, search.ScopeSelector{}, "initialToken", search.Options{})
		if err != nil || len(r.Files) != 1 {
			outage = errors.New("unrelated repository unavailable")
		}
	}}
	must(t, c.Reconcile(ctx, f.sources))
	must(t, outage)
	check(readerID, "updatedToken", 1)
	next, ok := c.registry.Current(name)
	if !ok || lost.IsZero() || next.Grant.Owner != "beta" || next.Grant.Epoch <= old.Grant.Epoch || next.Head != f.sources[1].Head {
		t.Fatal("failed to recover on surviving worker")
	}
	t.Logf("owner loss through first verified current query %s", time.Since(lost))
	if _, err := c.registry.Publish(late); !errors.Is(err, ErrFenced) {
		t.Fatal("late publication accepted")
	}
	a = startProcess(t, "alpha", first, bin, f.origins)
	must(t, c.Replace(ctx, "alpha", a))
	peers["alpha"] = a
	must(t, c.Reconcile(ctx, f.sources))
	if c.registry.Valid(late) || c.registry.Valid(next) {
		t.Fatal("old assignment survived rejoin")
	}
	check(readerID, "updatedToken", 1)
	current, _ := c.registry.Current(name)
	// Replacing the same logical ID between ticks still needs a new grant.
	a.Stop()
	a = startProcess(t, "alpha", first, bin, f.origins)
	must(t, c.Replace(ctx, "alpha", a))
	peers["alpha"] = a
	if c.registry.Valid(current) {
		t.Fatal("replacement inherited an old grant")
	}
	must(t, c.Reconcile(ctx, f.sources))
	check(readerID, "updatedToken", 1)
	current, _ = c.registry.Current(name)
	must(t, c.Close())
	closeCatalog(t, st)
	st = open(t, dir)
	c, err = NewCoordinator(dir, st, peers, map[string]string{name: "alpha"})
	must(t, err)
	if c.registry.Valid(current) {
		t.Fatal("old assignment survived coordinator restart")
	}
	if _, err := c.View(readerID, false).SearchScoped(ctx, search.ScopeSelector{}, "initialToken", search.Options{}); !search.RetryGeneration(err) {
		t.Fatal("restart skipped missing assignments")
	}
	must(t, c.Reconcile(ctx, f.sources))
	check(readerID, "updatedToken", 1)
	a.Stop()
	if err := c.Reconcile(ctx, f.sources); err == nil {
		t.Fatal("moved local-only repository")
	}
	if _, ok := c.registry.Current(name); ok {
		t.Fatal("pinned repository remained available")
	}
	check(restrictedID, "initialToken", 1)
}
