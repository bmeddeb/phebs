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
	f := makeCorpus(t, 8)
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
		seen := map[string]bool{}
		for _, file := range r.Files {
			pub, ok := c.registry.Current(file.Repo)
			if !ok || file.Ref != pub.Head || seen[file.Repo] || file.Path != "000.txt" ||
				len(file.Chunks) != 1 || file.Chunks[0].Content != "sharedNeedle "+expr+"\n" ||
				(expr == "updatedToken" && (file.Repo != f.sources[1].Repo || file.Ref != f.sources[1].Head)) {
				t.Fatalf("wrong generation %+v", file)
			}
			seen[file.Repo] = true
		}
	}
	check(readerID, "initialToken", len(f.sources))
	name := f.sources[1].Repo
	old, ok := c.registry.Current(name)
	if !ok || old.Grant.Owner != "alpha" {
		t.Fatal("unexpected initial placement")
	}
	f.advance(t, 1)
	refreshOrigins(t, map[string]*processPeer{"alpha": a, "beta": b})
	// Hold the verified update before the coordinator commits it. The
	// previous HEAD must still serve reads while both readers are on disk.
	reply, release := make(chan Publication, 1), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	c.peers["alpha"] = &interruptedPeer{Peer: a, after: func(pub Publication) {
		reply <- pub
		select {
		case <-release:
		case <-ctx.Done():
		}
	}}
	done := make(chan error, 1)
	go func() { done <- c.Reconcile(ctx, f.sources) }()
	var late Publication
	select {
	case late = <-reply:
	case err := <-done:
		t.Fatalf("no delayed publication: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	check(readerID, "initialToken", len(f.sources))
	if !c.registry.Valid(old) || late.Head != f.sources[1].Head || late.Head == old.Head {
		t.Fatal("did not retain previous HEAD during handoff")
	}
	alpha, beta := a.Disk(t), b.Disk(t)
	t.Logf("P6A overlap alpha=%d beta=%d workers_disk=%d previous=%s pending=%s", alpha, beta, alpha+beta, old.Head, late.Head)
	lost := time.Now()
	a.Stop()
	r, err := c.View(readerID, false).SearchScoped(ctx, search.ScopeSelector{}, "initialToken", search.Options{})
	if r != nil || !search.RetryGeneration(err) {
		t.Fatal("missing worker reported success")
	}
	must(t, checkSurvivor(ctx, c.View(restrictedID, true), f.sources[0]))
	resume()
	must(t, <-done)
	check(readerID, "updatedToken", 1)
	next, ok := c.registry.Current(name)
	if !ok || next.Grant.Owner != "beta" || next.Grant.Epoch <= old.Grant.Epoch || next.Head != f.sources[1].Head {
		t.Fatal("failed to recover on surviving worker")
	}
	logRecovery(t, "P6A", "publication", lost)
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
	lost = loseStream(t, c, "alpha", a, readerID, f.sources)
	must(t, checkSurvivor(ctx, c.View(restrictedID, true), f.sources[0]))
	a = startProcess(t, "alpha", first, bin, f.origins)
	must(t, c.Replace(ctx, "alpha", a))
	peers["alpha"] = a
	if c.registry.Valid(current) {
		t.Fatal("replacement inherited an old grant")
	}
	must(t, c.Reconcile(ctx, f.sources))
	check(readerID, "updatedToken", 1)
	logRecovery(t, "P6A", "stream", lost)
	current, _ = c.registry.Current(name)
	lost = time.Now()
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
	logRecovery(t, "P6A", "coordinator_restart", lost)
	lost = time.Now()
	a.Stop()
	if err := c.Reconcile(ctx, f.sources); err == nil {
		t.Fatal("moved local-only repository")
	}
	if _, ok := c.registry.Current(name); ok {
		t.Fatal("pinned repository remained available")
	}
	check(restrictedID, "initialToken", 1)
	a = startProcess(t, "alpha", first, bin, f.origins)
	must(t, c.Replace(ctx, "alpha", a))
	must(t, c.Reconcile(ctx, f.sources))
	check(readerID, "updatedToken", 1)
	logRecovery(t, "P6A", "pinned_owner", lost)
}
