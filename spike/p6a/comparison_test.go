package p6a

import (
	"context"
	"fmt"
	"io/fs"
	"math"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/search"
)

type costs struct {
	mu    sync.Mutex
	queue []time.Duration
	bytes map[string]int64
}

func (c *costs) build(owner string, delay time.Duration, n int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.queue = append(c.queue, delay)
	if c.bytes == nil {
		c.bytes = map[string]int64{}
	}
	c.bytes[owner] += n
}

func percentile95(values []time.Duration) time.Duration {
	if len(values) == 0 {
		return 0
	}
	slices.Sort(values)
	return values[int(math.Ceil(.95*float64(len(values))))-1]
}

func disk(t testing.TB, root string) int64 {
	t.Helper()
	var size int64
	seen := map[[2]uint64]bool{}
	must(t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		st := info.Sys().(*syscall.Stat_t)
		id := [2]uint64{uint64(st.Dev), st.Ino}
		if !seen[id] {
			size += info.Size()
			seen[id] = true
		}
		return nil
	}))
	return size
}

func localUsage(t testing.TB) (time.Duration, int64) {
	var self, children syscall.Rusage
	must(t, syscall.Getrusage(syscall.RUSAGE_SELF, &self))
	must(t, syscall.Getrusage(syscall.RUSAGE_CHILDREN, &children))
	peak := max(self.Maxrss, children.Maxrss)
	if runtime.GOOS == "linux" {
		peak *= 1024
	}
	return time.Duration(self.Utime.Nano() + self.Stime.Nano() + children.Utime.Nano() + children.Stime.Nano()), peak
}

type querySample struct {
	end     time.Time
	latency time.Duration
	current bool
	err     error
}

// Every response must cover all repositories once. A previous commit
// remains legitimate only with its original text and reference.
func sample(ctx context.Context, reader search.ScopedSearcher, sources []Source) querySample {
	start := time.Now()
	r, err := reader.SearchScoped(ctx, search.ScopeSelector{}, "sharedNeedle file:000", search.Options{})
	end := time.Now()
	s := querySample{end: end, latency: end.Sub(start), err: err}
	if err != nil {
		return s
	}
	if r == nil || r.Scope == nil || len(r.Files) != len(sources) || len(r.Scope.Revisions) != len(sources) {
		s.err = fmt.Errorf("incomplete result")
		return s
	}
	s.current = true
	for _, src := range sources {
		i := slices.IndexFunc(r.Files, func(file search.FileResult) bool { return file.Repo == src.Repo })
		if i < 0 || r.Files[i].Path != "000.txt" || len(r.Files[i].Chunks) != 1 {
			s.err = fmt.Errorf("invalid match for %s", src.Repo)
			return s
		}
		file := r.Files[i]
		text := "sharedNeedle updatedToken\n"
		if file.Ref != src.Head {
			s.current = false
			text = "sharedNeedle initialToken\n"
			if file.Ref != src.Commits["stable"] {
				s.err = fmt.Errorf("invalid commit")
				return s
			}
		}
		if file.Chunks[0].Content != text {
			s.err = fmt.Errorf("text %q mismatches %s", file.Chunks[0].Content, file.Ref)
			return s
		}
	}
	return s
}

func measure(t *testing.T, label string, f *corpus, cost *costs, readers []search.ScopedSearcher, build func(context.Context, []Source) error) {
	t.Helper()
	measureUpdates(t, "P6A "+label, len(f.sources), cost, readers,
		func(ctx context.Context, reader search.ScopedSearcher) querySample {
			return sample(ctx, reader, f.sources)
		},
		func(ctx context.Context) error { return build(ctx, f.sources) })
}

func measureUpdates(t *testing.T, label string, expected int, cost *costs, readers []search.ScopedSearcher, probe func(context.Context, search.ScopedSearcher) querySample, build func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	started := make(chan struct{}, len(readers))
	finished := make(chan []querySample, len(readers))
	cpu, _ := localUsage(t)
	start := time.Now()
	for _, reader := range readers {
		go func() {
			var samples []querySample
			defer func() { finished <- samples }()
			for {
				s := probe(ctx, reader)
				samples = append(samples, s)
				if len(samples) == 1 {
					started <- struct{}{}
				}
				if s.err != nil || s.current {
					return
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(40 * time.Millisecond):
				}
			}
		}()
	}
	for range readers {
		<-started
	}
	launch := time.Now()
	err := build(ctx)
	buildDuration := time.Since(launch)
	var latest time.Time
	if err != nil {
		cancel()
	}
	var durations []time.Duration
	failures, previous := 0, 0
	for range readers {
		samples := <-finished
		for _, s := range samples {
			if s.err != nil {
				failures++
				t.Errorf("%s update query: %v", label, s.err)
			}
			if !s.current && s.err == nil {
				previous++
			}
			durations = append(durations, s.latency)
		}
		last := samples[len(samples)-1]
		if last.end.After(latest) {
			latest = last.end
		}
		if !last.current {
			t.Errorf("%s did not converge", label)
		}
	}
	must(t, err)
	elapsed := latest.Sub(start)
	current := latest.Sub(launch)
	used, rss := localUsage(t)
	if len(cost.queue) != expected {
		t.Fatalf("%s built %d of %d", label, len(cost.queue), expected)
	}
	qps := float64(len(durations)-failures) / elapsed.Seconds()
	p95, queue := percentile95(durations), percentile95(cost.queue)
	t.Logf("%s queries=%d failed=%d previous=%d qps=%.2f p95=%s queue_p95=%s both_current=%s build_elapsed=%s local_cpu=%s lifetime_high_water_bytes=%d updated_shard_bytes=%v targets_met=%t",
		label, len(durations), failures, previous, qps, p95, queue, current, buildDuration, used-cpu, rss, cost.bytes, qps >= 2 && p95 < time.Second && queue < 10*time.Second && current < 20*time.Second && failures == 0)
}

// TestFleetComparison runs two real worker processes and a coordinator
// on loopback. These bounded timings are observations, never CI cutoffs.
func TestFleetComparison(t *testing.T) {
	bin := indexBinary(t)
	ctx := t.Context()
	f := makeCorpus(t, 8)
	root, local := t.TempDir(), t.TempDir()
	st, baseline := openSurreal(t, root), openSurreal(t, local)
	defer closeCatalog(t, st)
	defer closeCatalog(t, baseline)
	f.seed(t, st)
	f.seed(t, baseline)
	direct := newDirect(t, local, bin, f.origins, baseline, []string{readerID})
	defer direct.Close()
	paths := map[string]string{"alpha": t.TempDir(), "beta": t.TempDir()}
	workers := map[string]*processPeer{}
	peers := map[string]Peer{}
	for id, dir := range paths {
		p := startProcess(t, id, dir, bin, f.origins)
		workers[id] = p
		peers[id] = p
	}
	c, err := NewCoordinator(root, st, peers, nil)
	must(t, err)
	defer func() { must(t, c.Close()) }()
	start := time.Now()
	must(t, direct.Build(ctx, f.sources))
	t.Logf("P6A cold standalone %s", time.Since(start))
	start = time.Now()
	must(t, c.Reconcile(ctx, f.sources))
	t.Logf("P6A cold distributed %s", time.Since(start))
	for i := range f.sources {
		f.advance(t, i)
	}
	var single, fleet, copied costs
	direct.observe = func(_ string, wait time.Duration, n int64) { single.build("standalone", wait, n) }
	c.observe = func(g Grant, wait time.Duration, p Publication) {
		fleet.build(g.Owner, wait, p.Bytes)
		copied.build(g.Owner, wait, p.CopiedBytes)
	}
	measure(t, "standalone", f, &single, []search.ScopedSearcher{direct, direct}, direct.Build)
	before := map[string]uint64{}
	for id, w := range workers {
		before[id] = w.Bytes()
	}
	measure(t, "distributed", f, &fleet, []search.ScopedSearcher{c.View(readerID, false), c.View(readerID, true)}, c.Reconcile)
	t.Logf("P6A staged_prior_shard_bytes=%v", copied.bytes)
	if len(fleet.bytes) != 2 {
		t.Fatal("one worker did all the work")
	}
	var total uint64
	for id, w := range workers {
		bytes := w.Bytes() - before[id]
		total += bytes
		t.Logf("P6A worker=%s update_rpc_payload=%d", id, bytes)
	}
	must(t, c.Reconcile(ctx, f.sources))
	if len(fleet.queue) != len(f.sources) {
		t.Fatal("no-op rebuilt a repository")
	}
	checkParity(t, f, direct, c)
	// Standalone serves the current commits without either worker.
	var cpu time.Duration
	var peaks, storage int64
	for id, w := range workers {
		w.Stop()
		used, peak := w.Usage()
		data := disk(t, paths[id])
		t.Logf("P6A worker=%s lifetime_cpu=%s peak_bytes=%d disk_bytes=%d", id, used, peak, data)
		cpu += used
		peaks += peak
		storage += data
	}
	t.Logf("P6A workers lifetime_cpu=%s sum_of_peaks=%d disk_bytes=%d update_rpc_payload=%d standalone_disk=%d coordinator_disk=%d", cpu, peaks, storage, total, disk(t, local), disk(t, root))
	if s := sample(ctx, direct, f.sources); s.err != nil || !s.current {
		t.Fatalf("standalone rollback failed: %+v", s)
	}
}
