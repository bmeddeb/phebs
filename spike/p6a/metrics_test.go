package p6a

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/search"
)

// The worker is a separate test process. Keep profiling off the RPC
// contract and never write measurements to the control channel.
func logWholeBuild(g Grant, build, verify time.Duration) {
	fmt.Fprintf(os.Stderr, "whole worker=%s repo=%s epoch=%d index=%s verify_and_admit=%s\n", g.Owner, g.Repo, g.Epoch, build, verify)
}

// At a quiet boundary compare a capped stream to all published grants,
// including the companion and buckets whose results no longer fit. Use
// the same validated RPC batches as normal search, outside timed probes.
func checkCappedCoverage(t *testing.T, label string, c *Coordinator, sources []Source) {
	t.Helper()
	expected := make(map[Grant]string)
	for _, src := range sources {
		if c.mono != nil && src.Repo == c.mono.name {
			for _, p := range c.mono.current.root.Buckets {
				expected[p.Grant] = src.Head
			}
			continue
		}
		p, ok := c.registry.Current(src.Repo)
		if !ok {
			t.Fatalf("missing grant for %s", src.Repo)
		}
		expected[p.Grant] = src.Head
	}
	original := c.peers
	c.peers = make(map[string]Peer, len(original))
	defer func() { c.peers = original }()
	// collectBatches opens one stream per peer. Each callback appends to
	// its own slice and the caller joins all streams before reading them.
	seen := map[string]*[]Publication{}
	for id, p := range original {
		var replies []Publication
		seen[id] = &replies
		c.peers[id] = monoFaultPeer{p, func(b Batch, send func(Batch) error) error {
			if err := send(b); err != nil {
				return err
			}
			replies = append(replies, b.Target)
			return nil
		}}
	}
	visible := 0
	stats, scope, err := c.View(readerID, false).StreamScoped(t.Context(), search.ScopeSelector{}, "sharedNeedle", search.Options{MaxMatches: 1}, func(r *search.Result) {
		visible += len(r.Files)
	})
	must(t, err)
	if visible != 1 || stats == nil || stats.FileCount != 1 || scope == nil || scope.ResultFiles != 1 {
		t.Fatal("expected a complete stream with a one-file limit")
	}
	for id, replies := range seen {
		if len(*replies) == 0 {
			t.Fatalf("no query acknowledgements from %s", id)
		}
		for _, p := range *replies {
			g := p.Grant
			if g.Owner != id || g.Epoch == 0 || g.Lease == "" || p.Head == "" || expected[g] != p.Head {
				t.Fatalf("unexpected, stale or duplicate acknowledgement from %s for %s", id, g.Repo)
			}
			delete(expected, g)
			t.Logf("%s cap=1 ack_worker=%s target=%s epoch=%d head=%s publication=%s", label, id, g.Repo, g.Epoch, p.Head, p.Digest)
		}
	}
	if len(expected) != 0 {
		t.Fatalf("%d missing acknowledgements", len(expected))
	}
}

type workerSnapshot struct {
	rpc, wire uint64
	disk      int64
}

func snapshotWorkers(t *testing.T, workers map[string]*processPeer) map[string]workerSnapshot {
	t.Helper()
	snapshot := make(map[string]workerSnapshot, len(workers))
	for id, p := range workers {
		snapshot[id] = workerSnapshot{p.Bytes(), p.WireBytes(), p.Disk(t)}
	}
	return snapshot
}

// Old attempts are dropped only after the new ones are built. Each lives
// in its own directory, including copies of delta seeds. Count the retained
// overlap without timing a remote directory walk in the publication path.
// This excludes transient build scratch and counts a static companion once.
func logEditCosts(t *testing.T, label string, workers map[string]*processPeer, fixed, before map[string]workerSnapshot, coord, direct int64) {
	t.Helper()
	var rpc, wire uint64
	var storage, overlap int64
	for id, now := range snapshotWorkers(t, workers) {
		delta, sent := now.rpc-before[id].rpc, now.wire-before[id].wire
		both := now.disk + before[id].disk - fixed[id].disk
		if delta == 0 || sent < delta || before[id].disk <= fixed[id].disk || now.disk <= fixed[id].disk {
			t.Fatalf("missing build or traffic measurements for %s", id)
		}
		t.Logf("%s worker=%s update_rpc_payload=%d update_tls_bytes=%d edit_disk=%d retained_overlap=%d", label, id, delta, sent, now.disk, both)
		rpc += delta
		wire += sent
		storage += now.disk
		overlap += both
	}
	t.Logf("%s update_rpc_payload=%d update_tls_bytes=%d coordinator_disk=%d edit_disk_total=%d retained_overlap_total=%d direct_git_and_index=%d", label, rpc, wire, coord, coord+storage, coord+overlap, direct)
}

func directDisk(t *testing.T, root string) int64 {
	return disk(t, filepath.Join(root, "repos")) + disk(t, filepath.Join(root, "index"))
}

// Capture parent usage before reaping local peers, so child CPU is added
// exactly once. The parent includes direct, coordinator, client and helpers,
// excluding running database processes. Individual peaks need not coincide.
func stopComparison(t *testing.T, label string, workers map[string]*processPeer, startCPU time.Duration) {
	t.Helper()
	cpu, peak := localUsage(t)
	cpu -= startCPU
	t.Logf("%s driver_cpu=%s driver_lifetime_peak_bytes=%d", label, cpu, peak)
	var rpc, wire uint64
	for id, w := range workers {
		size := w.Disk(t)
		w.Stop()
		used, rss := w.Usage()
		if used <= 0 || rss <= 0 {
			t.Fatalf("missing usage for %s", id)
		}
		t.Logf("%s worker=%s lifetime_cpu=%s peak_bytes=%d disk_bytes=%d rpc_payload=%d tls_bytes=%d", label, id, used, rss, size, w.Bytes(), w.WireBytes())
		cpu += used
		peak += rss
		rpc += w.Bytes()
		wire += w.WireBytes()
	}
	t.Logf("%s driver_and_workers_cpu=%s sum_of_peaks=%d total_rpc_payload=%d total_tls_bytes=%d", label, cpu, peak, rpc, wire)
}
