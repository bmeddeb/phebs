package p6a

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/search"
)

const restoreBudget = 600 << 10

func TestMonoRecovery(t *testing.T) { checkMonoRecovery(t, openSurreal) }

type monoReply struct {
	Peer
	alter func(Publication) Publication
}

func (p monoReply) Build(ctx context.Context, r BuildRequest) (Publication, error) {
	pub, err := p.Peer.Build(ctx, r)
	if err != nil {
		return Publication{}, err
	}
	return p.alter(pub), nil
}

func requireMonoHead(t *testing.T, m *monoCoordinator, head string) {
	t.Helper()
	r, err := m.View(restrictedID, false).SearchScoped(t.Context(), search.ScopeSelector{}, "sharedNeedle", search.Options{MaxMatches: 500})
	must(t, err)
	if len(r.Files) != 252 || r.Scope == nil || len(r.Scope.Revisions) != 1 {
		t.Fatal("missing coverage")
	}
	m.mu.RLock()
	stable := m.desired.Commits["stable"]
	m.mu.RUnlock()
	want := "sharedNeedle updatedToken\n"
	if head == stable {
		want = "sharedNeedle initialToken baseline\n"
	}
	seen := map[string]bool{}
	for _, f := range r.Files {
		if f.Repo != m.name || f.Ref != head || seen[f.Path] {
			t.Fatal("mixed HEAD or duplicate path")
		}
		seen[f.Path] = true
		if f.Path == "000.txt" && (len(f.Chunks) != 1 || f.Chunks[0].Content != want) {
			t.Fatal("wrong text for the cited HEAD")
		}
	}
	if !seen["000.txt"] {
		t.Fatal("missing edited path")
	}
}

func refuseMono(t *testing.T, m *monoCoordinator, expr string) {
	t.Helper()
	r, err := m.View(restrictedID, false).SearchScoped(t.Context(), search.ScopeSelector{}, expr, search.Options{})
	if r != nil || !search.RetryGeneration(err) {
		t.Fatalf("expected explicit unavailable, got %v", err)
	}
}

// Stall the final receipt. A query admitted on A is still using its exact
// readers after B is installed. Explicit retirement must wait for this pin.
func checkMonoHandoff(t *testing.T, rig *monoRig) {
	t.Helper()
	m, f := rig.c, rig.f
	initial := m.current
	f.advance(t, 0)
	entered, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	old, unpin := m.pin()
	drain := sync.OnceFunc(unpin)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	completed := make(chan error, 1)
	beta := rig.workers["beta"]
	m.c.peers["beta"] = monoReply{beta, func(p Publication) Publication {
		if p.Partition.Index == 3 {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return p
	}}
	go func() { completed <- m.update(ctx, f.sources[0], "") }()
	defer func() { resume(); drain() }()
	select {
	case <-entered:
	case err := <-completed:
		t.Fatalf("no slow bucket: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	requireMonoHead(t, m, initial.root.Revisions[0].Commit)
	t.Logf("P6B delayed bucket=3 previous=%s pending=%s", initial.root.Revisions[0].Commit, f.sources[0].Head)
	resume()
	for {
		m.mu.RLock()
		moved := m.current != initial
		m.mu.RUnlock()
		if moved {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case err := <-completed:
			t.Fatalf("returned before publication/drain: %v", err)
		case <-time.After(5 * time.Millisecond):
		}
	}
	requireMonoHead(t, m, f.sources[0].Head)
	must(t, m.ready(ctx, old.root))
	var overlap int64
	for id, worker := range rig.workers {
		n := worker.Disk(t)
		overlap += n
		t.Logf("P6B overlap %s disk=%d", id, n)
	}
	t.Logf("P6B overlap workers_disk=%d", overlap)
	drain()
	must(t, <-completed)
	m.c.peers["beta"] = beta
	for _, p := range old.root.Buckets {
		q := Query{Targets: []Publication{p}, Expression: "sharedNeedle"}
		if m.c.peer(p.Grant.Owner).Search(ctx, q, func(Batch) error { return nil }) == nil {
			t.Fatal("retired grant still readable")
		}
	}
}

func checkMonoRecovery(t *testing.T, open func(testing.TB, string) Catalog) {
	t.Helper()
	ctx := t.Context()
	rig := newMonoRig(t, open)
	f, m := rig.f, rig.c
	const companionID = "fixture:companion"
	must(t, rig.st.SetRepoPermissions(ctx, f.sources[1].Repo, []string{readerID, companionID}))
	a := f.sources[0]
	must(t, m.update(ctx, a, ""))
	checkMonoHandoff(t, rig)
	b := m.current
	checkpoint, err := os.ReadFile(m.path)
	must(t, err)
	unchanged := func() {
		data, err := os.ReadFile(m.path)
		must(t, err)
		if m.current != b || !slices.Equal(data, checkpoint) {
			t.Fatal("failed build advanced the pointer")
		}
	}
	beta := rig.workers["beta"]
	// A bad checksum from a current owner cannot be hidden by good peers.
	corrupted := false
	m.c.peers["beta"] = monoReply{beta, func(p Publication) Publication {
		corrupted = true
		p.Partition.MetadataDigest = p.Partition.ContentDigest
		return p
	}}
	if m.update(ctx, f.sources[0], "") == nil || !corrupted {
		t.Fatal("corrupt metadata accepted")
	}
	m.c.peers["beta"] = beta
	unchanged()
	requireMonoHead(t, m, f.sources[0].Head)

	// A verified old result is safe only while selectors still match.
	invalid := f.sources[0]
	invalid.Refs = map[string]string{"other": "refs/tags/absent"}
	invalid.Commits = map[string]string{"other": a.Head}
	if m.update(ctx, invalid, "") == nil {
		t.Fatal("selected an absent revision")
	}
	unchanged()
	refuseMono(t, m, "initialToken rev:stable")

	// The requested A input cannot be recovered from a source that names B.
	if m.update(ctx, a, "") == nil {
		t.Fatal("resumed at a different source HEAD")
	}
	unchanged()
	gitFixture(t, f.dirs[0], "reset", "--hard", a.Head)
	f.sources[0] = a
	var delayed Publication
	var lost time.Time
	m.c.peers["beta"] = &interruptedPeer{Peer: beta, after: func(p Publication) {
		delayed = p
		lost = time.Now()
		beta.Stop()
	}}
	if m.update(ctx, a, "") == nil || lost.IsZero() {
		t.Fatal("lost owner published")
	}
	unchanged()
	refuseMono(t, m, "absentToken")
	must(t, checkSurvivor(ctx, m.View(companionID, true), f.sources[1]))
	// The next reconciliation reassigns every missing bucket from the
	// recovered mirror. No dead-reader acknowledgements are reused.
	must(t, m.update(ctx, a, ""))
	requireMonoHead(t, m, a.Head)
	logRecovery(t, "P6B", "publication", lost)
	for _, p := range m.current.root.Buckets {
		if p.Grant.Owner != "alpha" {
			t.Fatal("missing owner retained")
		}
	}
	if _, err := m.c.registry.Publish(delayed); !errors.Is(err, ErrFenced) {
		t.Fatal("delayed response accepted")
	}
	rig.workers["beta"] = rig.start(t, "beta")
	must(t, m.replace(ctx, "beta", rig.workers["beta"]))
	must(t, m.update(ctx, a, ""))
	requireMonoHead(t, m, a.Head)
	if _, err := m.c.registry.Publish(delayed); !errors.Is(err, ErrFenced) {
		t.Fatal("stale rejoin accepted")
	}
	if len(m.metrics.perOwner) != 2 {
		t.Fatal("bucket ownership did not rebalance")
	}
	lost = loseStream(t, m.c, "beta", rig.workers["beta"], restrictedID, f.sources[:1])
	must(t, checkSurvivor(ctx, m.View(companionID, true), f.sources[1]))
	rig.workers["beta"] = rig.start(t, "beta")
	must(t, m.replace(ctx, "beta", rig.workers["beta"]))
	refuseMono(t, m, "sharedNeedle")
	must(t, m.update(ctx, a, ""))
	requireMonoHead(t, m, a.Head)
	logRecovery(t, "P6B", "stream", lost)
	root := m.current.root
	data, err := os.ReadFile(m.path)
	must(t, err)
	lost = time.Now()
	must(t, m.close())
	rig.c = nil
	// Lose both worker directories and the original local source. Restore
	// from the saved control and an independently verified Git origin.
	for id, w := range rig.workers {
		w.Stop()
		rig.dirs[id] = t.TempDir()
		rig.workers[id] = rig.start(t, id)
	}
	must(t, os.Rename(m.sourceDir, filepath.Join(rig.root, "lost-source")))
	rig.open(t)
	m = rig.c
	m.shardBudget = restoreBudget
	refuseMono(t, m, "sharedNeedle")
	for _, change := range []string{"gap", "duplicate", "stale", "metadata"} {
		var broken monoManifest
		must(t, json.Unmarshal(data, &broken))
		switch change {
		case "gap":
			broken.Buckets = broken.Buckets[:3]
		case "duplicate":
			broken.Buckets[1] = broken.Buckets[0]
		case "stale":
			broken.Buckets[0].Grant.Epoch--
		case "metadata":
			broken.Buckets[1].Partition.MetadataDigest = "damaged"
		}
		broken.Digest = broken.checksum()
		bad, err := json.Marshal(broken)
		must(t, err)
		must(t, os.WriteFile(m.path, bad, 0600))
		if m.update(ctx, a, broken.Digest) == nil || m.current != nil {
			t.Fatalf("restored %s checkpoint", change)
		}
	}
	must(t, os.WriteFile(m.path, data, 0600))
	if m.update(ctx, a, "wrong root") == nil || m.current != nil {
		t.Fatal("untrusted root accepted")
	}
	m.shardBudget = 1
	if m.update(ctx, a, root.Digest) == nil || m.current != nil {
		t.Fatal("partial restore exceeded storage budget")
	}
	m.shardBudget = restoreBudget
	must(t, os.Rename(m.sourceDir, filepath.Join(rig.root, "scratch-source")))
	start := time.Now()
	cpu, _ := localUsage(t)
	sent := map[string]uint64{}
	for id, p := range rig.workers {
		sent[id] = p.Bytes()
	}
	must(t, m.update(ctx, a, root.Digest))
	requireMonoHead(t, m, a.Head)
	elapsed := time.Since(start)
	logRecovery(t, "P6B", "coordinator_restart_including_negative_checks", lost)
	used, peak := localUsage(t)
	if m.current.root.Buckets[0].Grant.Epoch <= root.Buckets[0].Grant.Epoch || m.current.root.Digest == root.Digest {
		t.Fatal("restart reused old assignment")
	}
	if m.ready(ctx, root) == nil {
		t.Fatal("pre-restart root remained readable")
	}
	both := disk(t, m.sourceDir) + disk(t, m.path)
	var total uint64
	for id, p := range rig.workers {
		n := p.Disk(t)
		both += n
		amount := p.Bytes() - sent[id]
		total += amount
		p.Stop()
		workerCPU, workerPeak := p.Usage()
		t.Logf("P6B restore %s shard_bytes=%d disk=%d rpc=%d lifetime_cpu=%s peak=%d", id, m.metrics.perOwner[id], n, amount, workerCPU, workerPeak)
	}
	t.Logf("P6B partition_restore=%s shard_budget=%d total_disk=%d rpc=%d local_cpu=%s peak=%d", elapsed, restoreBudget, both, total, used-cpu, peak)
}
