package main

import (
	"context"
	"errors"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/diagnostics"
	"github.com/bmeddeb/phebs/internal/store"
	reposync "github.com/bmeddeb/phebs/internal/sync"
)

// A mirror and its membership are published in separate steps. Serialize
// that entire interval with retirement, but never hold the reload lock
// during network discovery. Only the retirement worker takes both locks,
// in the order discovery then reload, before it touches the store.
type connectionRetirement struct {
	discovery chan struct{}
	wake      chan struct{}
	// Under discovery. A failure invalidates an earlier successful listing.
	complete map[string]uint64
	// Under the reload lock. Zero means removed. A later addition replaces it.
	required map[string]uint64
}

func newConnectionRetirement(cfg *config.Config) *connectionRetirement {
	r := &connectionRetirement{
		discovery: make(chan struct{}, 1),
		wake:      make(chan struct{}, 1),
		complete:  make(map[string]uint64),
		required:  make(map[string]uint64),
	}
	// No in-memory proof survives a restart. EnqueueMissing covers every
	// configured name, even if shutdown interrupted a replacement.
	for _, c := range cfg.Connections {
		r.required[c.Name] = 1
	}
	return r
}

func (r *connectionRetirement) notify() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// accepted runs inside the successful transition. Formatting changes and
// unrelated edits cannot invalidate a discovery already in flight.
func (r *connectionRetirement) accepted(gen uint64, changes []config.ConnectionChange) {
	if r == nil || len(changes) == 0 {
		return
	}
	for _, c := range changes {
		if c.Kind == config.ChangeRemoved {
			r.required[c.Name] = 0
		} else {
			r.required[c.Name] = gen
		}
	}
	r.notify()
}

func (d *serveDeps) syncConnection(ctx context.Context, job store.Job) error {
	r := d.retirement
	select {
	case r.discovery <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-r.discovery }()
	snap, release := d.snapshots.Acquire()
	defer release()
	err := reposync.SyncJob(ctx, d.st, snap.Config, job)
	if err != nil {
		delete(r.complete, job.Target)
		// A failed old job must not put retired work back on the queue.
		current := d.snapshots.Current()
		if current != snap {
			for _, c := range current.Config.Connections {
				if c.Name == job.Target {
					return err
				}
			}
			return store.WithTerminal(errors.New("connection removed"))
		}
		return err
	}
	r.complete[job.Target] = snap.Generation
	if snap.Config.Sync.CleanupOrphans {
		r.notify()
	}
	return nil
}

func (d *serveDeps) runConnectionRetirement() {
	ctx := d.ctx
	var retry <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.retirement.wake:
		case <-retry:
		}
		retry = nil
		if err := d.retireConnections(ctx); err != nil && ctx.Err() == nil {
			diagnostics.Logf("config connection retirement incomplete, retrying in %s", syncRetryInterval)
			retry = time.After(syncRetryInterval)
		}
	}
}

func (d *serveDeps) retireConnections(ctx context.Context) error {
	r := d.retirement
	snap := d.snapshots.Current()
	// The advisory SIGHUP timeout is never permission to delete. Wait
	// outside both locks so old readers and subsequent reloads can proceed.
	if err := d.snapshots.WaitIdle(ctx, snap.Generation); err != nil {
		return err
	}
	turn, err := d.startup.Owners().Enter(ctx)
	if err != nil {
		return err
	}
	defer turn.End()
	select {
	case r.discovery <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-r.discovery }()
	reload := d.snapshots.BeginReload()
	defer reload.End()
	if reload.Current() != snap {
		r.notify()
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	keep := make([]string, 0, len(snap.Config.Connections))
	ready := true
	for _, c := range snap.Config.Connections {
		keep = append(keep, c.Name)
		if need := r.required[c.Name]; need == 0 || r.complete[c.Name] < need {
			ready = false
		}
	}
	// Old watchers and membership hooks can enqueue after a timed-out drain.
	// Recheck only names still removed, never a newly reused name.
	for name, gen := range r.required {
		if gen != 0 {
			continue
		}
		if _, err := d.st.CancelPendingJobs(ctx, store.JobSync, name); err != nil {
			return err
		}
		delete(r.complete, name)
		delete(r.required, name)
	}
	if err := d.st.PruneConnections(ctx, keep); err != nil {
		return err
	}
	if !snap.Config.Sync.CleanupOrphans || !ready {
		return nil
	}
	return reposync.CleanupOrphansWithLifecycles(ctx, d.st, snap.Config.Server.DataDir, d.callerPublications, d.serviceRuntime)
}

// No workers are running here. Each successful cancellation removes a
// pending slot, so repeating the bounded query needs no historical cursor.
func recoverConnections(ctx context.Context, st serveStore, cfg *config.Config) error {
	keep := make([]string, 0, len(cfg.Connections))
	for _, c := range cfg.Connections {
		keep = append(keep, c.Name)
	}
	for {
		names, err := st.ObsoletePendingSyncs(ctx, keep)
		if err != nil {
			return err
		}
		if len(names) == 0 {
			break
		}
		for _, name := range names {
			n, err := st.CancelPendingJobs(ctx, store.JobSync, name)
			if err != nil {
				return err
			}
			if n == 0 {
				return errors.New("obsolete sync cancellation made no progress")
			}
		}
	}
	return st.PruneConnections(ctx, keep)
}
