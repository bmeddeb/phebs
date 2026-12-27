package p6a

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
)

// Catalog is held only by the coordinator. The comparison deliberately
// never labels a standalone index as available using a remote publication.
type Catalog interface {
	store.Store
	store.PermissionStore
}

type Coordinator struct {
	mono     *monoCoordinator
	members  sync.RWMutex
	st       Catalog
	registry *Registry
	peers    map[string]Peer
	pins     map[string]string

	// Reconcile serializes desired snapshots, never searches. One build lane
	// per owner limits the number of Git and index children. Store and peer
	// calls never run under the assignment lock.
	tick                sync.Mutex
	publication         chan struct{}
	applied             map[string]Source
	garbage             map[Grant]bool
	interactive, agents chan struct{}
	quota               sync.Mutex
	active              map[client]int
	observe             func(Grant, time.Duration, Publication)
}

const leaseTime = 30 * time.Second

func NewCoordinator(dir string, st Catalog, peers map[string]Peer, pins map[string]string) (*Coordinator, error) {
	if st == nil || len(peers) == 0 || len(peers) > 8 {
		return nil, errors.New("invalid coordinator configuration")
	}
	for id, peer := range peers {
		if id == "" || len(id) > 64 || peer == nil {
			return nil, errors.New("invalid member")
		}
	}
	for _, id := range pins {
		if peers[id] == nil {
			return nil, errors.New("unknown pinned owner")
		}
	}
	r, err := OpenRegistry(dir, leaseTime)
	if err != nil {
		return nil, err
	}
	return &Coordinator{
		st: st, registry: r, publication: make(chan struct{}, 1), peers: maps.Clone(peers), pins: maps.Clone(pins),
		applied: make(map[string]Source), garbage: make(map[Grant]bool),
		interactive: make(chan struct{}, 4), agents: make(chan struct{}, 2), active: make(map[client]int),
	}, nil
}

// Replace installs a newly authenticated endpoint for an existing member.
// Retire its assignments even if the outage fell between two probes.
func (c *Coordinator) Replace(ctx context.Context, id string, peer Peer) error {
	c.tick.Lock()
	defer c.tick.Unlock()
	if c.peers[id] == nil || peer == nil {
		return errors.New("unknown worker")
	}
	if err := peer.Ping(ctx); err != nil {
		return err
	}
	c.members.Lock()
	defer c.members.Unlock()
	for name := range c.applied {
		if p, ok := c.registry.Current(name); ok && p.Grant.Owner == id {
			c.registry.Retire(name)
			delete(c.applied, name)
		}
	}
	c.peers[id] = peer
	return nil
}

func (c *Coordinator) peer(id string) Peer {
	c.members.RLock()
	defer c.members.RUnlock()
	return c.peers[id]
}

func (c *Coordinator) Close() error {
	c.tick.Lock()
	defer c.tick.Unlock()
	return c.registry.Close()
}

// Reconcile accepts the complete desired snapshot. Membership probes run
// again after an interrupted build so a recoverable repository moves in the
// same tick. A disconnected pinned repository remains explicitly unavailable.
func (c *Coordinator) Reconcile(ctx context.Context, sources []Source) error {
	c.tick.Lock()
	defer c.tick.Unlock()
	if len(sources) > 64 {
		return errors.New("too many repositories")
	}
	live := c.live(ctx)
	err := c.syncOwners(ctx, sources, live)
	if err != nil && ctx.Err() == nil {
		if next := c.live(ctx); !slices.Equal(live, next) {
			return c.syncOwners(ctx, sources, next)
		}
	}
	return err
}

func (c *Coordinator) live(ctx context.Context) []string {
	ready := make(chan string, len(c.peers))
	for id, peer := range c.peers {
		go func() {
			probe, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			if peer.Ping(probe) != nil {
				ready <- ""
				return
			}
			ready <- id
		}()
	}
	var live []string
	for range c.peers {
		if id := <-ready; id != "" {
			live = append(live, id)
		}
	}
	slices.Sort(live)
	return live
}

func (c *Coordinator) syncOwners(ctx context.Context, sources []Source, live []string) error {
	rows, err := c.st.ListRepos(ctx)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	inventory := map[string]store.Repo{}
	for _, r := range rows {
		if !r.Deleting {
			inventory[r.Name] = r
		}
	}
	desired := map[string]Source{}
	for _, src := range sources {
		if inventory[src.Repo].TypedIncarnation == "" || desired[src.Repo].Repo != "" {
			return fmt.Errorf("unknown or duplicate source %q", src.Repo)
		}
		row := inventory[src.Repo]
		src.IsFork, src.IsPublic, src.IsArchived = row.IsFork, row.IsPublic, row.IsArchived
		desired[src.Repo] = src
	}
	if len(desired) != len(inventory) {
		return errors.New("incomplete source snapshot")
	}
	for name := range c.applied {
		if _, ok := desired[name]; !ok {
			for _, g := range c.registry.Retire(name) {
				c.garbage[g] = true
			}
			delete(c.applied, name)
		}
	}
	lanes := map[string][]Source{}
	var first error
	for _, input := range sources {
		src := desired[input.Repo]
		name := src.Repo
		owner, retired, err := c.registry.Place(name, inventory[name].TypedIncarnation, c.pins[name], live)
		if err != nil {
			return err
		}
		if _, known := c.applied[name]; !known {
			c.applied[name] = Source{}
		}
		for _, g := range retired {
			c.garbage[g] = true
		}
		if owner == "" {
			first = errors.New("no eligible worker")
			continue
		}
		if _, ok := c.registry.Current(name); ok && reflect.DeepEqual(c.applied[name], src) {
			continue
		}
		lanes[owner] = append(lanes[owner], src)
	}
	c.collect(ctx, live)
	// Even if every worker is unreachable, keep the backlog of exact drops
	// bounded. Never broaden a drop to a repository name on rejoin.
	if len(c.garbage) > 512 {
		return errors.New("retirement backlog full")
	}
	type outcome struct {
		src     Source
		retired *Grant
		err     error
	}
	done := make(chan outcome, len(sources))
	start := time.Now()
	n := 0
	for _, queue := range lanes {
		n += len(queue)
		go func() {
			for _, src := range queue {
				g, err := c.registry.Claim(src.Repo)
				var retired *Grant
				if err == nil {
					retired, err = c.build(ctx, src, g, time.Since(start))
				}
				done <- outcome{src, retired, err}
			}
		}()
	}
	for range n {
		out := <-done
		if out.retired != nil {
			c.garbage[*out.retired] = true
		}
		if out.err != nil {
			if first == nil {
				first = out.err
			}
			continue
		}
		src := out.src
		src.Refs, src.Commits, src.Catalog = maps.Clone(src.Refs), maps.Clone(src.Commits), slices.Clone(src.Catalog)
		c.applied[src.Repo] = src
	}
	c.collect(ctx, live)
	return first
}

func (c *Coordinator) collect(ctx context.Context, live []string) {
	for g := range c.garbage {
		if slices.Contains(live, g.Owner) && c.peers[g.Owner].Drop(ctx, g) == nil {
			delete(c.garbage, g)
		}
	}
}

// Only a ranked query already overtaken by an update can reserve this
// turn until its original deadline. Lost owners and ACL changes still
// invalidate the read. No transfer or build runs inside a writer turn.
func (c *Coordinator) publish(ctx context.Context, p Publication) (*Grant, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case c.publication <- struct{}{}:
		defer func() { <-c.publication }()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.registry.Publish(p)
}

func (c *Coordinator) build(ctx context.Context, src Source, g Grant, wait time.Duration) (*Grant, error) {
	work, cancel := context.WithTimeout(ctx, rpcBuildTimeout)
	defer cancel()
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
				if c.registry.Renew(g) != nil {
					cancel()
					return
				}
			}
		}
	}()
	request := BuildRequest{Grant: g, Source: src}
	if prev, ok := c.registry.Current(g.Repo); ok {
		request.Previous = &prev
	}
	p, err := c.peers[g.Owner].Build(work, request)
	if err == nil {
		err = work.Err()
	}
	cancel()
	<-joined
	if err == nil && (p.Partition != nil || !matchesBuild(src, g, p)) {
		err = errors.New("invalid publication")
	}
	if err == nil {
		err = c.peers[g.Owner].Ping(ctx)
	}
	if err == nil {
		var r *store.Repo
		r, err = c.st.GetRepo(ctx, g.Repo)
		if err == nil && (r.Deleting || r.TypedIncarnation != g.Incarnation || !p.flags(r.IsFork, r.IsArchived, r.IsPublic)) {
			err = ErrFenced
		}
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		var retired *Grant
		retired, err = c.publish(ctx, p)
		if err == nil {
			if c.observe != nil {
				c.observe(g, wait, p)
			}
			return retired, nil
		}
	}
	_ = c.registry.Abort(g)
	return &g, err
}

func matchesBuild(src Source, g Grant, p Publication) bool {
	if !p.flags(src.IsFork, src.IsArchived, src.IsPublic) || p.Grant != g || p.Head == "" || p.Head != src.Head || p.Digest == "" || p.Bytes < 0 || p.CopiedBytes < 0 || len(p.Revisions) != len(src.Commits)+1 || len(p.Revisions) > 8 {
		return false
	}
	want := maps.Clone(src.Commits)
	if want == nil {
		want = map[string]string{}
	}
	want["HEAD"] = src.Head
	for i, r := range p.Revisions {
		branch := src.Refs[r.Selector]
		if i == 0 {
			if r.Selector != "HEAD" {
				return false
			}
			branch = "HEAD"
		} else if strings.HasPrefix(branch, "refs/tags/") {
			branch += "^{commit}"
		}
		if r.Commit == "" || want[r.Selector] != r.Commit || branch == "" || r.Branch != branch {
			return false
		}
		delete(want, r.Selector)
	}
	return len(want) == 0
}
