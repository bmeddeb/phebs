package p6a

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/search"
)

type monoRig struct {
	root    string
	workers map[string]*processPeer
	dirs    map[string]string
	c       *monoCoordinator
	bin     string
	f       *corpus
	st      Catalog
}

func newMonoRig(t *testing.T, open func(testing.TB, string) Catalog) *monoRig {
	t.Helper()
	f := makeMonoCorpus(t)
	root := t.TempDir()
	st := open(t, root)
	t.Cleanup(func() { closeCatalog(t, st) })
	rig := &monoRig{root: root, st: st, bin: indexBinary(t), f: f, dirs: map[string]string{}, workers: map[string]*processPeer{}}
	f.seed(t, st)
	for _, id := range []string{"alpha", "beta"} {
		rig.dirs[id] = t.TempDir()
		rig.workers[id] = rig.start(t, id)
	}
	rig.open(t)
	t.Cleanup(func() {
		if rig.c != nil {
			must(t, rig.c.close())
		}
	})
	return rig
}

func (r *monoRig) start(t *testing.T, id string) *processPeer {
	// Only the independent whole-repository origin is provisioned on workers.
	other := r.f.sources[1].Repo
	return startProcess(t, id, r.dirs[id], r.bin, map[string]string{other: r.f.origins[other]})
}

func (r *monoRig) open(t *testing.T) {
	t.Helper()
	name := r.f.sources[0].Repo
	m, err := openMono(r.root, r.st, map[string]Peer{"alpha": r.workers["alpha"], "beta": r.workers["beta"]}, name, r.f.origins[name], 4)
	must(t, err)
	r.c = m
	must(t, m.addWhole(t.Context(), r.f.sources[1]))
}

func monoSample(ctx context.Context, reader search.ScopedSearcher, f *corpus) querySample {
	start := time.Now()
	r, err := reader.SearchScoped(ctx, search.ScopeSelector{}, "sharedNeedle file:^000", search.Options{})
	end := time.Now()
	s := querySample{latency: end.Sub(start), end: end, err: err}
	if err != nil {
		return s
	}
	if r == nil || len(r.Files) != 2 || r.Scope == nil || len(r.Scope.Revisions) != 2 {
		s.err = errors.New("incomplete mixed result")
		return s
	}
	for i, src := range f.sources {
		pos := slices.IndexFunc(r.Files, func(hit search.FileResult) bool { return hit.Repo == src.Repo })
		if pos < 0 || r.Files[pos].Path != "000.txt" || len(r.Files[pos].Chunks) != 1 {
			s.err = errors.New("wrong mixed result")
			return s
		}
		hit := r.Files[pos]
		text := "sharedNeedle initialToken\n"
		commit := src.Head
		if i == 0 {
			s.current = hit.Ref == src.Head
			if s.current {
				text = "sharedNeedle updatedToken\n"
			} else {
				text = "sharedNeedle initialToken baseline\n"
				commit = src.Commits["stable"]
			}
		}
		if hit.Ref != commit || hit.Chunks[0].Content != text {
			s.err = fmt.Errorf("mixed source for %s at %s", hit.Path, hit.Ref)
			return s
		}
	}
	return s
}

func logMono(t *testing.T, m *monoCoordinator, label string) {
	t.Helper()
	c := m.metrics
	var build, verify, ready int64
	for _, pub := range m.current.root.Buckets {
		r := pub.Partition
		build += r.BuildNanos
		verify += r.VerifyNanos
		ready += r.ReadyNanos
	}
	t.Logf("P6B %s entries=%v total=%s census=%s transfer_prep=%s build_sum=%s verify_sum=%s admission_sum=%s rpc_other_sum=%s final_validation_publish=%s bytes=%v", label, c.entries, c.wall, c.inventory, c.prep, time.Duration(build), time.Duration(verify), time.Duration(ready), c.transfer, c.check, c.perOwner)
}

func compareMonoFiles(t *testing.T, d *directServer, m *monoCoordinator, src Source, expr string, limit int) {
	t.Helper()
	fetch := func(reader search.ScopedSearcher) *search.Result {
		result, err := reader.SearchScoped(t.Context(), search.ScopeSelector{}, expr, search.Options{MaxMatches: limit})
		must(t, err)
		for _, hit := range result.Files {
			if hit.Repo == src.Repo && hit.Ref != src.Head {
				t.Fatalf("%s returned wrong commit %s", expr, hit.Ref)
			}
		}
		return result
	}
	want, got := fetch(d), fetch(m.View(readerID, false))
	if !reflect.DeepEqual(want.Scope, got.Scope) || !reflect.DeepEqual(want.Files, got.Files) {
		t.Fatalf("%s: differing files or citations (direct %d vs partitioned %d)", expr, len(want.Files), len(got.Files))
	}
}

func TestMonoComparison(t *testing.T) {
	rig := newMonoRig(t, openSurreal)
	f, m, ctx := rig.f, rig.c, t.Context()
	local := t.TempDir()
	baseline := openSurreal(t, local)
	defer closeCatalog(t, baseline)
	f.seed(t, baseline)
	d := newDirect(t, local, rig.bin, f.origins, baseline, []string{readerID})
	defer d.Close()
	must(t, d.Build(ctx, f.sources[1:]))
	var directSource string
	var physical int64
	d.profile = func(_ string, elapsed, verify time.Duration, source string, size int64) {
		directSource = source
		physical = size
		t.Logf("P6B direct index_and_publish=%s standalone_reverification=%s shard_bytes=%d", elapsed, verify, size)
	}
	checkSource := func() {
		if directSource != m.current.root.SourceDigest {
			t.Fatal("partition coverage differs from direct inventory")
		}
	}
	cold := time.Now()
	must(t, d.Build(ctx, f.sources))
	load := time.Now()
	_, err := d.Search(ctx, "file:^$", search.Options{MaxMatches: 1})
	must(t, err)
	t.Logf("P6B cold direct=%s first_read=%s", load.Sub(cold), time.Since(load))
	must(t, m.update(ctx, f.sources[0], ""))
	checkSource()
	logMono(t, m, "cold")
	var largest int64
	for _, n := range m.metrics.perOwner {
		largest = max(largest, n)
	}
	if len(m.metrics.perOwner) != 2 || largest > restoreBudget || restoreBudget >= physical {
		t.Fatalf("no lower storage envelope: direct %d distributed %v", physical, m.metrics.perOwner)
	}
	compareMonoFiles(t, d, m, f.sources[0], "tieNeedle", 3)
	priorInputs := m.metrics.inputs
	f.advance(t, 0)
	probe := func(ctx context.Context, reader search.ScopedSearcher) querySample { return monoSample(ctx, reader, f) }
	direct := &costs{}
	d.observe = direct.build
	measureUpdates(t, "P6B direct", 1, direct, []search.ScopedSearcher{d, d}, probe, func(ctx context.Context) error { return d.Build(ctx, f.sources) })
	d.observe = nil
	split := &costs{}
	before := map[string]uint64{}
	for id, w := range rig.workers {
		before[id] = w.Bytes()
	}
	measureUpdates(t, "P6B partitioned", 4, split, []search.ScopedSearcher{m.View(readerID, false), m.View(readerID, true)}, probe, func(ctx context.Context) error {
		err := m.update(ctx, f.sources[0], "")
		split.queue, split.bytes = slices.Clone(m.metrics.wait), m.metrics.perOwner
		return err
	})
	checkSource()
	logMono(t, m, "edit")
	var rpc uint64
	for id, w := range rig.workers {
		delta := w.Bytes() - before[id]
		rpc += delta
		t.Logf("P6B %s update_rpc=%d", id, delta)
	}
	coordBytes := disk(t, m.sourceDir) + disk(t, m.path)
	t.Logf("P6B total_update_rpc=%d edit_source_and_manifest=%d direct_git_and_index=%d", rpc, coordBytes, disk(t, filepath.Join(local, "repos"))+disk(t, filepath.Join(local, "index")))
	for id, dir := range rig.dirs {
		t.Logf("P6B %s edit_disk=%d", id, disk(t, dir))
	}
	for i, digest := range priorInputs {
		if (digest != m.metrics.inputs[i]) != (monoBucket("000.txt", 4) == i) {
			t.Fatalf("unexpected content change in bucket %d", i)
		}
	}
	checkMonoParity(t, f, d, m)
	checkMonoFences(t, f, m)
	renameMono(t, f)
	must(t, d.Build(ctx, f.sources))
	must(t, m.update(ctx, f.sources[0], ""))
	checkSource()
	logMono(t, m, "move-delete")
	compareMonoFiles(t, d, m, f.sources[0], "tieNeedle", 3)
	compareMonoFiles(t, d, m, f.sources[0], "movedMarker", 10)
	compareMonoFiles(t, d, m, f.sources[0], "deletedMarker", 10)
	// Return to the original commit, exercising direct generation reuse.
	a := f.sources[0].Commits["stable"]
	gitFixture(t, f.dirs[0], "reset", "--hard", a)
	f.sources[0].Head = a
	must(t, d.Build(ctx, f.sources))
	must(t, m.update(ctx, f.sources[0], ""))
	checkSource()
	compareMonoFiles(t, d, m, f.sources[0], "sharedNeedle", 500)
	compareMonoFiles(t, d, m, f.sources[0], "tieNeedle", 3)
	compareMonoFiles(t, d, m, f.sources[0], "deletedMarker", 10)
	var cpu time.Duration
	var peak, bytes int64
	for id, w := range rig.workers {
		w.Stop()
		used, rss := w.Usage()
		size := disk(t, rig.dirs[id])
		t.Logf("P6B %s lifetime_cpu=%s peak=%d disk=%d", id, used, rss, size)
		cpu += used
		peak += rss
		bytes += size
	}
	coord := disk(t, m.sourceDir) + disk(t, m.path)
	t.Logf("P6B workers_cpu=%s sum_of_peaks=%d workers_disk=%d source_and_manifest=%d total_partition_disk=%d direct_disk=%d", cpu, peak, bytes, coord, bytes+coord, disk(t, filepath.Join(local, "repos"))+disk(t, filepath.Join(local, "index")))
	// Roll back to a freshly opened verified direct reader with both peers dead.
	restored := newDirect(t, local, rig.bin, f.origins, baseline, []string{readerID})
	defer restored.Close()
	r, err := restored.Search(ctx, "initialToken", search.Options{})
	must(t, err)
	if len(r.Files) != 2 {
		t.Fatal("incomplete direct rollback")
	}
	for _, hit := range r.Files {
		if hit.Repo == m.name && hit.Ref != a {
			t.Fatal("rollback did not restore A")
		}
	}
}
