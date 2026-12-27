package main

import (
	"context"
	"slices"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
	reposync "github.com/bmeddeb/phebs/internal/sync"
)

// The operator policy is restart-bound. Installations without browser-owned
// connections keep the ordinary worker and its snapshot source.
func (d *serveDeps) fetchHandler() func(context.Context, store.Job) error {
	if !d.cfg.ManagesConnections() {
		return reposync.FetchHandler(d.snapshots, d.st)
	}
	return func(ctx context.Context, job store.Job) error {
		f := &managedFetch{Store: d.st, snapshots: d.snapshots, retirement: d.retirement}
		return reposync.FetchHandler(f, f)(ctx, job)
	}
}

// One fetch job owns this adapter. A persisted claim names a connection,
// not its source alias. A different source on the same host may have an
// entirely different scope and credential. Generic Git already requires
// both the exact configured clone target and its canonical repository name.
type managedFetch struct {
	store.Store
	snapshots  *config.Snapshots
	retirement *connectionRetirement
	snap       *config.Snapshot
}

func (f *managedFetch) Acquire() (*config.Snapshot, func()) {
	snap, release := f.snapshots.Acquire()
	f.snap = snap
	return snap, release
}

func (f *managedFetch) GetRepoConnections(ctx context.Context, repo string) ([]string, error) {
	// Take the discovery proof before reading claims. Otherwise an old
	// membership read could be authorized by a listing finishing mid-read.
	cfg := f.snap.Config
	entries := cfg.ManagedConnections.Entries()
	eligible := make(map[string]bool, len(entries))
	r := f.retirement
	r.mu.Lock()
	for _, c := range cfg.Connections[len(cfg.Connections)-len(entries):] {
		if c.Type != "git" {
			need := r.required[c.Name]
			eligible[c.Name] = r.progress.Generation == f.snap.Generation && need != 0 && r.complete[c.Name] >= need
		}
	}
	r.mu.Unlock()

	claims, err := f.Store.GetRepoConnections(ctx, repo)
	if err != nil || len(eligible) == 0 {
		return claims, err
	}
	// A fetch can outlive the advisory reader drain and see a later
	// generation's claims. Keep inline and exact Git claimants available.
	current := f.snapshots.IsCurrent(f.snap)
	return slices.DeleteFunc(slices.Clone(claims), func(name string) bool {
		ready, managed := eligible[name]
		return managed && (!ready || !current)
	}), nil
}
