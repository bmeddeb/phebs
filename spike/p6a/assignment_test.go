package p6a

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
)

func testRegistry(t *testing.T, dir string) *Registry {
	t.Helper()
	r, err := OpenRegistry(dir, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func testClaim(t *testing.T, r *Registry) Grant {
	t.Helper()
	g, err := r.Claim("repo")
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestRegistryRendezvousAndLimits(t *testing.T) {
	r := testRegistry(t, t.TempDir())
	seen := make(map[string]bool)
	for i := range 64 {
		repo := fmt.Sprintf("repo-%d", i)
		owner, _, err := r.Place(repo, "id", "", []string{"a", "b"})
		if err != nil || owner == "" {
			t.Fatalf("owner %q: %v", owner, err)
		}
		reordered, _, err := r.Place(repo, "id", "", []string{"b", "a"})
		if err != nil || owner != reordered {
			t.Fatalf("unstable owner %q -> %q: %v", owner, reordered, err)
		}
		moved, _, err := r.Place(repo, "id", "", []string{"a", "c", "b"})
		if err != nil || (owner != moved && moved != "c") {
			t.Fatalf("unexpected movement %q -> %q: %v", owner, moved, err)
		}
		seen[moved] = true
	}
	if len(seen) != 3 {
		t.Fatal("placement skipped a peer")
	}
	if _, _, err := r.Place("overflow", "id", "", nil); !errors.Is(err, ErrFenced) {
		t.Fatal("repository bound bypassed")
	}
	r.Retire("repo-0")
	for _, peers := range [][]string{{"", "a"}, {"a", "a"}, {strings.Repeat("a", 65)}, {"1", "2", "3", "4", "5", "6", "7", "8", "9"}} {
		if _, _, err := r.Place("repo", "id", "", peers); err == nil {
			t.Fatalf("accepted invalid membership %q", peers)
		}
	}
}

func TestRegistryClaimAndPublish(t *testing.T) {
	r := testRegistry(t, t.TempDir())
	now := time.Now()
	r.now = func() time.Time { return now }
	if _, _, err := r.Place("repo", "id", "", []string{"a"}); err != nil {
		t.Fatal(err)
	}
	first := testClaim(t, r)
	now = now.Add(30 * time.Second)
	if err := r.Renew(first); err != nil {
		t.Fatal(err)
	}
	now = now.Add(30 * time.Second)
	if _, err := r.Claim("repo"); !errors.Is(err, ErrClaimed) {
		t.Fatal("renewal failed to protect an active lease")
	}
	now = now.Add(30 * time.Second) // exact expiry
	if !errors.Is(r.Renew(first), ErrFenced) {
		t.Fatal("revived an expired grant")
	}
	if _, err := r.Publish(Publication{Grant: first}); !errors.Is(err, ErrFenced) {
		t.Fatal("expired grant committed")
	}
	next := testClaim(t, r)
	if next.Lease == first.Lease || next.Epoch != first.Epoch || !errors.Is(r.Abort(first), ErrFenced) {
		t.Fatal("attempt identity was reused or failed to protect its successor")
	}
	a := Publication{Grant: next, Head: "a", Revisions: []store.IndexedRevision{{Selector: "HEAD", Commit: "a"}}}
	if retired, err := r.Publish(a); err != nil || retired != nil {
		t.Fatal("first publication failed", err)
	}
	if retired, err := r.Publish(a); err != nil || retired != nil {
		t.Fatal("duplicate publication was not idempotent", err)
	}
	a.Revisions[0].Commit = "tampered"
	if _, err := r.Publish(a); !errors.Is(err, ErrFenced) || r.Valid(a) {
		t.Fatal("changed completion replayed")
	}
	current, ok := r.Current("repo")
	if !ok || current.Revisions[0].Commit != "a" {
		t.Fatal("publication aliased input")
	}
	current.Revisions[0].Commit = "tampered"
	if r.Valid(current) {
		t.Fatal("current leaked mutable reference")
	}
	if err := r.Abort(testClaim(t, r)); err != nil {
		t.Fatal(err)
	}
	b := Publication{Grant: testClaim(t, r), Head: "b"}
	a.Revisions[0].Commit = "a"
	if !r.Valid(a) || r.Valid(b) {
		t.Fatal("pending build replaced the verified reader")
	}
	old, err := r.Publish(b)
	if err != nil || old == nil || *old != a.Grant || r.Valid(a) || !r.Valid(b) {
		t.Fatal("handoff failed", err)
	}
	if old, err := r.Publish(b); err != nil || old != nil {
		t.Fatal("duplicate completion repeated retirement")
	}
}

func TestRegistryLossAndRejoin(t *testing.T) {
	r := testRegistry(t, t.TempDir())
	owner, _, err := r.Place("repo", "id", "a", []string{"a", "b"})
	if err != nil || owner != "a" {
		t.Fatal("pinned source placement failed", err)
	}
	a := Publication{Grant: testClaim(t, r)}
	if _, err := r.Publish(a); err != nil {
		t.Fatal(err)
	}
	pending := testClaim(t, r)
	owner, retired, err := r.Place("repo", "id", "a", []string{"b"})
	if err != nil || owner != "" || !slices.Equal(retired, []Grant{a.Grant, pending}) || r.Valid(a) {
		t.Fatal("pinned repository did not fence the stale worker")
	}
	if _, err := r.Claim("repo"); !errors.Is(err, ErrFenced) {
		t.Fatal("moved local-only repository")
	}
	if _, _, err := r.Place("repo", "id", "", []string{"b"}); err != nil {
		t.Fatal(err)
	}
	b := testClaim(t, r)
	if b.Owner != "b" || b.Epoch <= pending.Epoch || !errors.Is(r.Renew(pending), ErrFenced) {
		t.Fatal("incorrect failover grant")
	}
	if _, err := r.Publish(Publication{Grant: pending}); !errors.Is(err, ErrFenced) {
		t.Fatal("late worker committed")
	}
	if drops := r.Retire("repo"); !slices.Equal(drops, []Grant{b}) || len(r.Retire("repo")) != 0 {
		t.Fatal("incorrect retirement")
	}
	if _, _, err := r.Place("repo", "new", "", []string{"a"}); err != nil {
		t.Fatal(err)
	}
	newGrant := testClaim(t, r)
	if newGrant.Epoch <= b.Epoch || !errors.Is(r.Abort(pending), ErrFenced) || r.Valid(a) {
		t.Fatal("removed grant affected a recreated repository")
	}
	r.epoch |= math.MaxUint32
	if _, _, err := r.Place("repo", "new", "", nil); !errors.Is(err, ErrFenced) || !errors.Is(r.Renew(newGrant), ErrFenced) {
		t.Fatal("epoch overflow did not fail closed")
	}
}

func TestRegistryRestart(t *testing.T) {
	dir := t.TempDir()
	r := testRegistry(t, dir)
	if _, err := OpenRegistry(dir, time.Minute); err == nil {
		t.Fatal("acquired a second live registry")
	}
	if _, _, err := r.Place("repo", "id", "", []string{"a"}); err != nil {
		t.Fatal(err)
	}
	g := testClaim(t, r)
	if err := r.Close(); err != nil || !errors.Is(r.Renew(g), ErrFenced) {
		t.Fatal("closed coordinator retained authority")
	}
	r = testRegistry(t, dir)
	if _, _, err := r.Place("repo", "id", "", []string{"a"}); err != nil {
		t.Fatal(err)
	}
	if testClaim(t, r).Epoch <= g.Epoch {
		t.Fatal("restarted coordinator reused epoch")
	}
	if _, err := r.Publish(Publication{Grant: g}); !errors.Is(err, ErrFenced) {
		t.Fatal("accepted completion from previous coordinator")
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "p6a-assignments", "session")
	if err := os.WriteFile(path, []byte("corrupt!"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRegistry(dir, time.Minute); err == nil {
		t.Fatal("accepted corrupt counter")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRegistry(dir, time.Minute); err == nil {
		t.Fatal("accepted missing counter")
	}
}

func TestRegistryConcurrentClaims(t *testing.T) {
	r := testRegistry(t, t.TempDir())
	if _, _, err := r.Place("repo", "id", "", []string{"a"}); err != nil {
		t.Fatal(err)
	}
	claims := make(chan Grant, 16)
	var wg sync.WaitGroup
	for range cap(claims) {
		wg.Go(func() {
			g, err := r.Claim("repo")
			if err == nil {
				claims <- g
			} else if !errors.Is(err, ErrClaimed) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(claims) != 1 {
		t.Fatalf("concurrent claims admitted %d attempts", len(claims))
	}
}
