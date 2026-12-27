package p6a

import (
	"context"

	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/store"
)

// One source mirror, one partitioned repository and optional whole-repo
// companions. Only the coordinator owns store credentials and publication.
type monoCoordinator struct {
	c                             *Coordinator
	name, origin, sourceDir, path string
	count                         int
	shardBudget                   int64
	mu                            sync.RWMutex
	current                       *monoGeneration
	desired                       Source
	desiredCatalog                string
	metrics                       monoMetrics // read after the serialized update
}

type monoMetrics struct {
	inventory, prep, check, transfer, wall time.Duration
	wait                                   []time.Duration
	perOwner                               map[string]int64
	entries                                []int
	inputs                                 []string
}

func openMono(root string, st Catalog, peers map[string]Peer, name, origin string, count int) (*monoCoordinator, error) {
	if count < 2 || count > 16 || count <= len(peers) || isMonoKey(name) {
		return nil, ErrFenced
	}
	c, err := NewCoordinator(root, st, peers, nil)
	if err != nil {
		return nil, err
	}
	m := &monoCoordinator{c: c, name: name, origin: origin, count: count, sourceDir: filepath.Join(root, "source"), path: filepath.Join(root, "partitions.json"), shardBudget: 256 << 20}
	c.mono = m
	return m, nil
}

func (m *monoCoordinator) View(user string, agent bool) search.ScopedSearcher {
	return m.c.View(user, agent)
}

func (m *monoCoordinator) close() error {
	m.c.tick.Lock()
	defer m.c.tick.Unlock()
	m.mu.Lock()
	old := m.current
	m.current = nil
	m.mu.Unlock()
	if old != nil {
		old.pins.Wait()
	}
	return m.c.registry.Close()
}

// Whole-repository work still runs through the existing P6A path.
func (m *monoCoordinator) addWhole(ctx context.Context, src Source) error {
	if src.Repo == m.name || isMonoKey(src.Repo) {
		return ErrFenced
	}
	c := m.c
	c.tick.Lock()
	defer c.tick.Unlock()
	row, err := c.st.GetRepo(ctx, src.Repo)
	if err != nil {
		return err
	}
	owner, retired, err := c.registry.Place(src.Repo, row.TypedIncarnation, "", c.live(ctx))
	if err != nil || owner == "" {
		return ErrFenced
	}
	for _, g := range retired {
		c.garbage[g] = true
	}
	g, err := c.registry.Claim(src.Repo)
	if err != nil {
		return err
	}
	old, err := c.build(ctx, src, g, 0)
	if old != nil {
		c.garbage[*old] = true
	}
	if err == nil {
		c.applied[src.Repo] = src
	}
	c.collect(ctx, c.live(ctx))
	return err
}

// A replacement connection invalidates even assignments whose owner name
// did not change. Peers can re-enrol only via a new authenticated session.
func (m *monoCoordinator) replace(ctx context.Context, id string, p Peer) error {
	c := m.c
	c.tick.Lock()
	defer c.tick.Unlock()
	if c.peer(id) == nil || p == nil || p.Ping(ctx) != nil {
		return ErrFenced
	}
	c.members.Lock()
	defer c.members.Unlock()
	for i := range m.count {
		key := monoKey(m.name, i)
		if prev, ok := c.registry.Current(key); ok && prev.Grant.Owner == id {
			c.registry.Retire(key)
		}
	}
	for name := range c.applied {
		if prev, ok := c.registry.Current(name); ok && prev.Grant.Owner == id {
			c.registry.Retire(name)
			delete(c.applied, name)
		}
	}
	c.peers[id] = p
	return nil
}

func (m *monoCoordinator) row(ctx context.Context, src Source) (*store.Repo, error) {
	row, err := m.c.st.GetRepo(ctx, m.name)
	if err != nil || row.Deleting || row.IndexedAnalysisUnit != nil || src.Repo != m.name || row.IsFork != src.IsFork || row.IsPublic != src.IsPublic || row.IsArchived != src.IsArchived {
		return nil, ErrFenced
	}
	return row, nil
}

// Rebuilds are deliberately conservative. Even unchanged content can have
// new branch metadata or different rank history. Every bucket gets a fresh
// grant, and the previous grant is readable until its last pin drains.
func (m *monoCoordinator) update(ctx context.Context, src Source, restore string) error {
	c := m.c
	c.tick.Lock()
	defer c.tick.Unlock()
	ctx, cancel := context.WithTimeout(ctx, rpcBuildTimeout)
	defer cancel()
	row, err := m.row(ctx, src)
	if err != nil {
		return err
	}
	src.Refs, src.Commits, src.Catalog = maps.Clone(src.Refs), maps.Clone(src.Commits), slices.Clone(src.Catalog)
	catalogDigest := monoCatalogDigest(src.Catalog)
	m.mu.Lock()
	prev := m.current
	m.desired = src
	m.desiredCatalog = catalogDigest
	m.mu.Unlock()
	start := time.Now()
	plan, err := planMono(ctx, m.sourceDir, m.origin, src, m.count)
	if err != nil {
		return fmt.Errorf("plan partition source: %w", err)
	}
	var prior *monoRanks
	if restore != "" {
		if prev != nil {
			return ErrFenced
		}
		prior, err = readMonoCheckpoint(m.path, restore, plan, src.Catalog)
		if err != nil {
			return fmt.Errorf("revalidate checkpoint: %w", err)
		}
	} else if prev != nil && prev.root.Buckets[0].Grant.Incarnation == row.TypedIncarnation {
		prior = prev.root.Ranks
	}
	m.metrics = monoMetrics{inventory: plan.Inventory, prep: plan.TransferPrep, perOwner: map[string]int64{}, wait: make([]time.Duration, m.count)}
	defer func() { m.metrics.wall = time.Since(start) }()
	for _, b := range plan.Buckets {
		m.metrics.entries = append(m.metrics.entries, len(b.Entries))
		m.metrics.inputs = append(m.metrics.inputs, b.ContentDigest)
	}
	live := c.live(ctx)
	if len(live) == 0 {
		return ErrFenced
	}
	c.collect(ctx, live)
	return m.attempt(ctx, row.TypedIncarnation, plan, src.Catalog, prior, live)
}

func (m *monoCoordinator) attempt(ctx context.Context, inc string, plan monoPlan, catalog []byte, prior *monoRanks, live []string) error {
	c := m.c
	claims := make([]Grant, 0, m.count)
	committed := false
	defer func() {
		// Failed or expired attempts must not leak into the next build. A dead
		// worker reaps its private root on restart before accepting new work.
		if !committed {
			for _, g := range claims {
				_ = c.registry.Abort(g)
				c.garbage[g] = true
			}
		}
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), rpcControlTimeout)
		defer cancel()
		c.collect(clean, live)
	}()
	for i := range m.count {
		key := monoKey(m.name, i)
		owner, old, err := c.registry.Place(key, inc, "", live)
		if err != nil || owner == "" {
			return ErrFenced
		}
		for _, g := range old {
			c.garbage[g] = true
		}
		grant, err := c.registry.Claim(key)
		if err != nil {
			return err
		}
		claims = append(claims, grant)
	}
	work, cancel := context.WithCancel(ctx)
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		ticker := time.NewTicker(leaseTime / 3)
		defer ticker.Stop()
		for {
			select {
			case <-work.Done():
				return
			case <-ticker.C:
				for _, g := range claims {
					if c.registry.Renew(g) != nil {
						cancel()
						return
					}
				}
			}
		}
	}()
	defer func() { cancel(); <-joined }()
	pubs, err := m.build(work, plan, claims)
	if err != nil {
		return err
	}
	check := time.Now()
	ranks, err := planMonoRanks(plan, prior, pubs)
	if err != nil {
		return fmt.Errorf("rank partition inputs: %w", err)
	}
	root := monoManifest{Schema: monoSchema, Policy: monoPartitionPolicy, Repository: m.name, Revisions: plan.Revisions,
		SourceDigest: plan.Digest, CatalogDigest: monoCatalogDigest(catalog), Buckets: pubs, Ranks: ranks}
	root.Digest = root.checksum()
	if err := root.verify(plan, catalog); err != nil {
		return err
	}
	g := &monoGeneration{root: root}
	if err := m.prepareServices(work, g, plan, catalog); err != nil {
		return fmt.Errorf("prepare partition catalog: %w", err)
	}
	stage, err := stageMono(root, m.path)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(stage) }()
	// Probe the exact mapped readers, even those that finished much earlier.
	if err := m.ready(work, root); err != nil {
		return fmt.Errorf("probe partition readers: %w", err)
	}
	row, err := m.row(work, plan.Source)
	if err != nil || row.TypedIncarnation != inc {
		return ErrFenced
	}
	old, err := m.install(work, g, stage)
	if err != nil {
		return err
	}
	committed = true
	m.metrics.check = time.Since(check)
	cancel()
	if old != nil {
		old.pins.Wait()
		for _, p := range old.root.Buckets {
			c.garbage[p.Grant] = true
		}
	}
	return nil
}

func (m *monoCoordinator) build(ctx context.Context, p monoPlan, grants []Grant) ([]Publication, error) {
	groups := map[string][]int{}
	for i, g := range grants {
		groups[g.Owner] = append(groups[g.Owner], i)
	}
	out := make([]Publication, len(grants))
	times := make([]time.Duration, len(grants))
	start := time.Now()
	jobs, work := errgroup.WithContext(ctx)
	for owner, ids := range groups {
		jobs.Go(func() error {
			var total int64
			for _, i := range ids {
				tick := time.Now()
				m.metrics.wait[i] = tick.Sub(start)
				req := BuildRequest{Grant: grants[i], Source: p.Source, Partition: &p.Buckets[i]}
				reply, err := m.c.peer(owner).Build(work, req)
				if err != nil {
					return fmt.Errorf("build bucket %d on %s: %w", i, owner, err)
				}
				if reply.Grant != grants[i] || validateMonoReceipt(reply, p.Buckets[i]) != nil {
					return ErrFenced
				}
				total += reply.Bytes
				if total > m.shardBudget {
					return errors.New("per-owner partition storage budget exceeded")
				}
				out[i] = reply
				times[i] = time.Since(tick)
			}
			return nil
		})
	}
	if err := jobs.Wait(); err != nil {
		return nil, err
	}
	for i, v := range out {
		m.metrics.perOwner[v.Grant.Owner] += v.Bytes
		r := v.Partition
		m.metrics.transfer += max(0, times[i]-time.Duration(r.BuildNanos)-time.Duration(r.VerifyNanos)-time.Duration(r.ReadyNanos))
	}
	return out, nil
}

func (m *monoCoordinator) ready(ctx context.Context, root monoManifest) error {
	targets := routing{}
	for _, p := range root.Buckets {
		targets[p.Grant.Repo] = route{p, p.Head}
	}
	q := Query{Scope: search.ScopeSelector{Kind: search.ScopeAllCode}, Expression: "file:^$", Options: search.Options{MaxMatches: 1}}
	v := &view{Coordinator: m.c}
	return v.collectBatches(ctx, q, targets, func(b Batch, _ route) error {
		if len(b.Result.Files) != 0 || len(b.Scores) != 0 {
			return ErrFenced
		}
		return nil
	})
}
