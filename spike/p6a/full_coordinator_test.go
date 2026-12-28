//go:build linux && phebs_p6_full

package p6a

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/search"
)

// Only the native control can advance Git. Its marker publishes an immutable
// commit and a clock shared with the partition coordinator on this host.
type fullRun struct {
	dir    string
	mode   string
	v      *fullView
	client parityClient
	pause  sync.Mutex
}

func (r *fullRun) marker(ctx context.Context, n int, phase string) (comparisonEpoch, error) {
	var m comparisonEpoch
	for {
		err := fullRead(filepath.Join(r.dir, "sync", fmt.Sprintf("%s-%d.json", phase, n)), &m)
		if err == nil {
			if m.Mode != r.mode || m.Epoch != n || m.Commit != fullHistory[n-1].commit || m.Repo == "" || m.Bare != filepath.Join(r.dir, "work", "source.git") || m.Import <= 0 || phase != "import" && m.Start <= 0 {
				return m, errors.New("incorrect native marker")
			}
			return m, nil
		}
		if !os.IsNotExist(err) {
			return m, err
		}
		if _, err := os.Stat(filepath.Join(r.dir, "native-exit")); err == nil {
			return m, fmt.Errorf("native exited before %s-%d", phase, n)
		}
		select {
		case <-ctx.Done():
			return m, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

type fullNodeTimes struct {
	Host                                                     string
	Transfer, Build, Verify, Admission, Queue, Wall, Restore float64
	Input, Reused, Built, Disk, CPUUS, Peak                  int64
	Wire, Payload                                            uint64
}
type fullMetric struct {
	Epoch                                                                  int
	Commit, Mode, Manifest, Root                                           string
	Census, Imported, Prepared, Published, Bound, Recovery, Restore, Final float64
	Nodes                                                                  [2]fullNodeTimes
	Bytes, UniqueBytes                                                     int64
	Paths, Unique, Services, Current                                       int
	Renamed, Source, Observation, Extraction                               string
	Buckets                                                                [4]int64
}

func bothPeers(ctx context.Context, v *fullView, fn func(context.Context, int, *fullPeer) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	var errs [2]error
	for i, p := range v.peers {
		wg.Go(func() {
			if err := fn(ctx, i, p); err != nil {
				errs[i] = err
				cancel()
			}
		})
	}
	wg.Wait()
	return errors.Join(errs[:]...)
}
func (r *fullRun) restore(ctx context.Context, c *fullCheckpoint, x *fullMetric) error {
	return bothPeers(ctx, r.v, func(ctx context.Context, i int, p *fullPeer) error {
		start := time.Now()
		_, err := p.rpc(ctx, fullRequest{Op: "restore", Repo: c.Repo, Commit: c.Plan.Commit, Receipts: c.Receipts[i]})
		x.Nodes[i].Restore = time.Since(start).Seconds()
		return err
	})
}
func (r *fullRun) build(ctx context.Context, c, old *fullCheckpoint, x *fullMetric) error {
	var prev string
	if old != nil {
		prev = old.Plan.Commit
	}
	queued := time.Now()
	return bothPeers(ctx, r.v, func(ctx context.Context, i int, p *fullPeer) error {
		node := &x.Nodes[i]
		node.Host = p.p.Host
		var fresh []fullReceipt
		for _, sh := range c.Plan.Shards {
			if sh.Bucket%2 != i {
				continue
			}
			// There is only one outstanding input per owner. Queue is the sum
			// of page waits, and overlaps execution on the same owner.
			node.Queue += time.Since(queued).Seconds()
			out, err := p.rpc(ctx, fullRequest{Op: "build", Repo: c.Repo, Commit: c.Plan.Commit, Shard: sh})
			if err != nil {
				return err
			}
			if out.Bytes != sh.Bytes || out.Receipt.Input != sh.Digest || out.Receipt.ID != sh.ID {
				return errors.New("missing input acknowledgment")
			}
			node.Transfer += float64(out.TransferNS) / 1e9
			node.Input += out.Bytes
			fresh = append(fresh, out.Receipt)
			if len(fresh)%10 == 0 {
				fmt.Printf("%s %s built %d pages in %.1fs\n", c.Plan.Commit[:8], node.Host, len(fresh), time.Since(queued).Seconds())
			}
		}
		out, err := p.rpc(ctx, fullRequest{Op: "prepare", Repo: c.Repo, Commit: c.Plan.Commit, Previous: prev, Changed: c.Plan.Changed, Receipts: fresh})
		if err != nil {
			return err
		}
		node.Wall = time.Since(queued).Seconds()
		c.Receipts[i] = out.Receipts
		for _, rc := range out.Receipts {
			node.Build += float64(rc.BuildNanos) / 1e9
			node.Verify += float64(rc.VerifyNanos) / 1e9
			node.Admission += float64(rc.ReadyNanos) / 1e9
			node.Built += rc.Bytes - rc.Reused
			node.Reused += rc.Reused
		}
		return nil
	})
}
func checkFullCandidate(ctx context.Context, v *fullView, m comparisonEpoch) error {
	for _, q := range comparisonProbes[:3] {
		res, err := v.SearchScoped(ctx, search.ScopeSelector{Kind: search.ScopeAllCode}, q.Query, search.Options{MaxMatches: q.Limit})
		if err != nil {
			return fmt.Errorf("candidate %s: %w", q.Name, err)
		}
		if !q.valid(m.Repo, m.Commit, res) {
			return fmt.Errorf("candidate %s wrong result", q.Name)
		}
	}
	return nil
}
func (r *fullRun) recover(ctx context.Context, dir, root string, m comparisonEpoch, x *fullMetric) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	c, err := loadCheckpoint(dir, root)
	if err != nil {
		return err
	}
	first := c.Plan.Cold[0]
	first.Path = c.FirstPath
	p := r.v.peers[0]
	start := time.Now()
	// Kill the process during a speculative rebuild of the exact first A
	// page. This owner is required even when the other one satisfies a cap.
	r.pause.Lock()
	defer r.pause.Unlock()
	out, err := p.rpc(ctx, fullRequest{Op: "interrupt", Shard: first, Repo: c.Repo, Commit: first.Commit})
	if err == nil || out.Error != "" {
		return fmt.Errorf("build interruption not observed: %v", err)
	}
	s := search.ScopeSelector{Kind: search.ScopeAllCode}
	got, err := r.v.SearchScoped(ctx, s, comparisonProbes[0].Query, search.Options{MaxMatches: 1})
	if got != nil || err == nil {
		return errors.New("partial success during loss")
	}
	if err := p.enroll(ctx); err != nil {
		return err
	}
	bad := append([]fullReceipt(nil), c.Receipts[0]...)
	bad[0].Metadata = fmt.Sprintf("%064x", 0)
	if out, err := p.rpc(ctx, fullRequest{Op: "restore", Repo: c.Repo, Commit: c.Plan.Commit, Receipts: bad}); err == nil || out.Error == "" {
		return errors.New("incorrect restore accepted")
	}
	restore := time.Now()
	if _, err := p.rpc(ctx, fullRequest{Op: "restore", Repo: c.Repo, Commit: c.Plan.Commit, Receipts: c.Receipts[0]}); err != nil {
		return err
	}
	x.Restore = time.Since(restore).Seconds()
	if err := checkFullCandidate(ctx, r.v, m); err != nil {
		return err
	}
	x.Recovery = time.Since(start).Seconds()
	return nil
}
func (r *fullRun) path(s string, n int) string {
	return filepath.Join(r.dir, "partition", fmt.Sprintf("%s-%d", s, n))
}

func (r *fullRun) epoch(parent context.Context, t *testing.T, n int, old *fullCheckpoint) *fullCheckpoint {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, fullPhase)
	defer cancel()
	m, err := r.marker(ctx, n, "import")
	must(t, err)
	origin := time.Unix(0, m.Import)
	live := r.mode == "continuous" && n > 1
	if !live {
		m, err = r.marker(ctx, n, "launch")
		must(t, err)
		origin = time.Unix(0, m.Start)
	}
	elapsed := func() float64 { return time.Since(origin).Seconds() }
	stop := startComparisonMonitor(ctx, t, r.client, m, filepath.Join(r.dir, "partition"), origin, cancel)
	defer func() {
		if stop != nil {
			_ = stop()
		}
	}()
	if live {
		m, err = r.marker(ctx, n, "launch")
		must(t, err)
		if m.Start != m.Import {
			t.Fatal("inconsistent live clock")
		}
	}
	x := fullMetric{Mode: r.mode, Epoch: n, Commit: m.Commit, Imported: elapsed()}
	var prev *fullPlan
	if old != nil {
		prev = old.Plan
		if old.Repo != m.Repo || prev.Epoch != n-2 {
			t.Fatal("invalid prior generation")
		}
		if !live {
			must(t, r.restore(ctx, old, &x))
		}
	}
	begin := time.Now()
	plan, err := fullInventory(ctx, m.Bare, r.path("inventory", n), m.Commit, prev)
	must(t, err)
	x.Census = time.Since(begin).Seconds()
	x.Manifest, x.Paths, x.Bytes, x.Unique, x.UniqueBytes = plan.Manifest, plan.Count, plan.ContentBytes, plan.Unique, plan.UniqueBytes
	fmt.Printf("epoch %d census paths=%d manifest=%s in %.3fs\n", n, plan.Count, plan.Manifest, x.Census)
	cp := &fullCheckpoint{Plan: plan, Repo: m.Repo}
	if old != nil {
		cp.FirstPath = old.FirstPath
	} else {
		cp.FirstPath = plan.Shards[0].Path
	}
	must(t, r.build(ctx, cp, old, &x))
	x.Prepared = elapsed()
	root, err := saveCheckpoint(r.path("checkpoint", n), cp, old)
	must(t, err)
	x.Root = root
	verified, err := loadCheckpoint(r.path("checkpoint", n), root)
	must(t, err)
	for _, set := range verified.Receipts {
		for _, rc := range set {
			x.Buckets[rc.Bucket] += rc.Bytes
		}
	}
	gen := &fullGeneration{cp: verified, root: root}
	must(t, checkFullCandidate(ctx, &fullView{current: gen, peers: r.v.peers}, m))
	r.v.mu.Lock()
	r.v.current = gen
	r.v.mu.Unlock()
	x.Published = elapsed()
	fmt.Printf("epoch %d published %s after %.3fs\n", n, root, x.Published)
	must(t, fullWrite(r.path("metric", n)+".json", x))
	ready, err := r.marker(ctx, n, "ready")
	must(t, err)
	if m.Start != ready.Start || m.Import != ready.Import {
		t.Fatal("native clock changed")
	}
	svc, err := gen.bind(ready)
	must(t, err)
	r.v.mu.Lock()
	r.v.service = svc
	r.v.mu.Unlock()
	x.Bound = elapsed()
	x.Services, x.Current, x.Renamed = ready.ServiceCount, ready.CurrentCount, ready.Renamed
	x.Source, x.Observation, x.Extraction = ready.Source, ready.Observation, ready.Extraction
	// Include a full cadence after service admission even if the reference
	// completed before the remote publication.
	select {
	case <-time.After(2500 * time.Millisecond):
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	err = stop()
	stop = nil
	must(t, err)
	compareFullResults(t, r.client, ready, r.path("results", n)+".json")
	must(t, r.equalScores(ctx, ready))
	checkFullDenial(t, r.v)
	if old != nil {
		must(t, bothPeers(ctx, r.v, func(ctx context.Context, i int, p *fullPeer) error {
			_, err := p.rpc(ctx, fullRequest{Op: "retire", Commit: prev.Commit})
			return err
		}))
	}
	if n == 3 {
		must(t, r.recover(ctx, r.path("checkpoint", n), root, ready, &x))
		compareFullResults(t, r.client, ready, r.path("recovered", n)+".json")
	}
	for i, p := range r.v.peers {
		out, err := p.rpc(ctx, fullRequest{Op: "stats"})
		must(t, err)
		node := &x.Nodes[i]
		node.CPUUS, node.Peak, node.Disk = out.CPUUS, out.Peak, out.Disk
		node.Payload, node.Wire = p.payload.Load(), p.wire.Load()
	}
	x.Final = elapsed()
	must(t, fullWrite(r.path("metric", n)+".json", x))
	fmt.Printf("epoch %d full parity verified %.3fs, recovery %.3fs\n", n, x.Final, x.Recovery)
	return verified
}

// Each restart process receives the preceding content address from the
// supervising script. No live reader or worker grant survives a restart.
func TestFullComparison(t *testing.T) {
	dir := fullEnv(t, "ROOT")
	n, err := strconv.Atoi(fullEnv(t, "EPOCH"))
	must(t, err)
	var targets []fullEndpoint
	must(t, fullRead(filepath.Join(dir, "clients.json"), &targets))
	if len(targets) != 2 || targets[0].Host == targets[1].Host || targets[0].Addr == targets[1].Addr || targets[0].Mode != targets[1].Mode {
		t.Fatal("invalid peers")
	}
	mode := targets[0].Mode
	if n < 1 || n > 3 || mode == "continuous" && n != 1 || mode != "continuous" && mode != "restart" {
		t.Fatal("invalid mode")
	}
	exe, err := os.Executable()
	must(t, err)
	v := &fullView{}
	r := fullRun{dir: dir, mode: mode, v: v, client: newParityClient(t, v, v)}
	var old *fullCheckpoint
	var grants [2]string
	if n > 1 {
		root := fullEnv(t, "PRIOR")
		old, err = loadCheckpoint(r.path("checkpoint", n-1), root)
		must(t, err)
		must(t, fullRead(filepath.Join(dir, "grants.json"), &grants))
		if grants[0] == "" || grants[1] == "" || old.Plan.Epoch != n-2 {
			t.Fatal("missing restart state")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var peers [2]*fullPeer
	for i, p := range targets {
		if p.Binary != fileHash(t, exe) || p.Tags != fileHash(t, filepath.Join(filepath.Dir(exe), "universal-ctags")) {
			t.Fatal("tool identity")
		}
		peers[i] = openFullPeer(t, p)
		peers[i].token = grants[i]
		enroll, done := context.WithTimeout(ctx, time.Minute)
		err = peers[i].enroll(enroll)
		done()
		must(t, err)
		grants[i] = peers[i].grant()
	}
	v.peers = peers
	cleanup := true
	defer func() {
		if !cleanup {
			return
		}
		timeout, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		for _, p := range peers {
			_, _ = p.rpc(timeout, fullRequest{Op: "stop"})
		}
	}()

	// Only the fault interval tolerates the deliberate loss of a grant.
	leaseCtx, stop := context.WithCancel(ctx)
	defer stop()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for {
			select {
			case <-leaseCtx.Done():
				return
			case <-time.After(20 * time.Second):
			}
			for _, p := range peers {
				c, end := context.WithTimeout(leaseCtx, 10*time.Second)
				_, err := p.rpc(c, fullRequest{Op: "renew"})
				end()
				if err != nil && leaseCtx.Err() == nil {
					r.pause.Lock()
					retry, end := context.WithTimeout(leaseCtx, 10*time.Second)
					_, err = p.rpc(retry, fullRequest{Op: "renew"})
					end()
					r.pause.Unlock()
					if err != nil && leaseCtx.Err() == nil {
						fmt.Printf("lease failed %v\n", err)
						cancel()
						return
					}
				}
			}
		}
	}()
	for {
		next := r.epoch(ctx, t, n, old)
		restart := mode == "restart" && n != 3
		if restart || n == 3 {
			stop()
			<-ended
			op := "stop"
			if restart {
				op = "restart"
				must(t, fullWrite(filepath.Join(dir, "grants.json"), grants))
				must(t, os.WriteFile(filepath.Join(dir, "prior"), []byte(v.current.root+"\n"), 0600))
			}
			must(t, bothPeers(ctx, v, func(ctx context.Context, _ int, p *fullPeer) error {
				_, err := p.rpc(ctx, fullRequest{Op: op})
				return err
			}))
			cleanup = false
		}
		must(t, ctx.Err())
		must(t, fullWrite(filepath.Join(dir, "sync", fmt.Sprintf("proceed-%d", n)), v.current.root))
		if restart || n == 3 {
			return
		}
		old = next
		n++
	}
}

// Check the uncapped worker scores. Identical blob contents alone do not
// establish a tie because Zoekt also includes document order.
func (r *fullRun) equalScores(ctx context.Context, m comparisonEpoch) error {
	q := m.Cases[len(m.Cases)-1]
	if q.Name != "equal" || len(q.HTTP.Files) != 3 {
		return errors.New("missing tie control")
	}
	var replies [2]fullMatches
	req := fullRequest{Op: "query", Commit: m.Commit, Repo: m.Repo, Expression: q.Query, Limit: 4}
	for i, p := range r.v.peers {
		out, err := p.rpc(ctx, req)
		if err != nil {
			return err
		}
		replies[i] = out.Matches
		if len(replies[i].Scores) != 2 {
			return errors.New("tie candidates missing")
		}
	}
	got, err := fullMerge(r.v.current.cp, req, replies)
	if err != nil {
		return err
	}
	for _, reply := range replies {
		for _, score := range reply.Scores {
			if score != replies[0].Scores[0] {
				return errors.New("unequal scores")
			}
		}
	}
	for i, f := range got.Files {
		if i > 0 && f.Path <= got.Files[i-1].Path || i < 3 && f.Path != q.HTTP.Files[i].Path {
			return errors.New("unstable tie order")
		}
	}
	fmt.Printf("epoch %d score %.12g for four candidates, both owners, verified first three\n", m.Epoch, replies[0].Scores[0])
	return nil
}
