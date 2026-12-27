package main

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/bmeddeb/phebs/internal/api"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/diagnostics"
	"github.com/bmeddeb/phebs/internal/store"
	reposync "github.com/bmeddeb/phebs/internal/sync"
)

// A mirror and its membership are published in separate steps. Serialize
// that entire interval with retirement, but never hold the reload lock
// during network discovery. Retirement and managed edits take these locks
// in the order discovery then reload to protect membership decisions.
type connectionRetirement struct {
	mu        sync.Mutex
	progress  api.ReconciliationStatus
	failed    map[string]uint64
	discovery chan struct{}
	wake      chan struct{}
	// Under discovery. A failure invalidates an earlier successful listing.
	complete map[string]uint64
	// Under the reload lock. Zero means removed. A later addition replaces it.
	required map[string]uint64
	// Only the retirement worker owns retry state. Fresh sync signals
	// may wake it early but cannot bypass a failed repository's deadline.
	failures  map[string]orphanRetry
	nextRetry time.Time
}

func newConnectionRetirement(cfg *config.Config) *connectionRetirement {
	r := &connectionRetirement{
		discovery: make(chan struct{}, 1),
		wake:      make(chan struct{}, 1),
		complete:  make(map[string]uint64),
		failed:    make(map[string]uint64),
		required:  make(map[string]uint64),
		failures:  make(map[string]orphanRetry),
	}
	r.progress.Generation = 1
	r.progress.Retirement = "idle"
	r.progress.Cleanup = "disabled"
	if cfg.Sync.CleanupOrphans {
		r.progress.Cleanup = "idle"
	}
	// No in-memory proof survives a restart. EnqueueMissing covers every
	// configured name, even if shutdown interrupted a replacement.
	for _, c := range cfg.Connections {
		r.required[c.Name] = 1
	}
	return r
}

func (r *connectionRetirement) notify() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notifyLocked()
}

func (r *connectionRetirement) notifyLocked() {
	r.progress.Retirement = "pending"
	r.progress.RetryAt = nil
	if r.progress.Cleanup != "disabled" {
		r.progress.Cleanup = "pending"
		r.progress.CleanupRemaining = 0
	}
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// accepted runs inside the successful transition. Formatting changes and
// unrelated edits cannot invalidate a discovery already in flight.
func (r *connectionRetirement) accepted(gen uint64, changes []config.ConnectionChange) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.progress.Generation = gen
	if len(changes) == 0 {
		return
	}
	for _, c := range changes {
		if c.Kind == config.ChangeRemoved {
			r.required[c.Name] = 0
		} else {
			r.required[c.Name] = gen
		}
	}
	r.notifyLocked()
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
	r.mu.Lock()
	r.progress.DiscoveryRunning = true
	r.mu.Unlock()
	err := reposync.SyncJob(ctx, d.st, snap.Config, job)
	r.listed(job.Target, snap.Generation, err)
	if err != nil {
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
	if snap.Config.Sync.CleanupOrphans {
		r.notify()
	}
	return nil
}

type orphanRetry struct {
	delay time.Duration
	after time.Time
}

func retirementBackoff(previous time.Duration) time.Duration {
	return min(5*time.Minute, max(syncRetryInterval, previous*2))
}

func (d *serveDeps) runConnectionRetirement() {
	ctx := d.ctx
	var retry <-chan time.Time
	var delay time.Duration
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.retirement.wake:
		case <-retry:
		}
		retry = nil
		if err := d.retireConnections(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			delay = retirementBackoff(delay)
			d.retirement.retryPass(delay)
			diagnostics.Logf("config connection retirement incomplete, retrying in %s", delay)
			retry = time.After(delay)
			continue
		}
		delay = 0
		if next := d.retirement.nextRetry; !next.IsZero() {
			retry = time.After(time.Until(next))
		}
	}
}

func (d *serveDeps) retireConnections(ctx context.Context) error {
	r := d.retirement
	r.mu.Lock()
	r.nextRetry = time.Time{}
	r.progress.Retirement = "running"
	r.progress.RetryAt = nil
	r.mu.Unlock()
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
	ready, err := d.pruneConnections(ctx, snap)
	if err != nil || !ready {
		return err
	}
	// No reload or index lock spans the census or the whole loop. Hold
	// discovery until the pass ends, including while a rollback publishes.
	plan, err := reposync.PlanOrphanCleanup(ctx, d.st, snap.Config.Server.DataDir)
	if err != nil {
		return err
	}
	next := make(map[string]orphanRetry)
	r.cleanupProgress(len(plan))
	for i, orphan := range plan {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := orphan.Name()
		retry := r.failures[name]
		if !time.Now().Before(retry.after) {
			var deleted bool
			current, err := d.snapshots.WithCurrent(snap, func() error {
				var removeErr error
				deleted, removeErr = orphan.Remove(ctx, d.callerPublications, d.serviceRuntime)
				return removeErr
			})
			if !current {
				// Even a formatting-only reload invalidates this pass.
				r.notify()
				return nil
			}
			if err == nil {
				delete(r.failures, name)
				r.cleanupProgress(len(plan) - i - 1)
				if deleted {
					diagnostics.Logf("config connection retirement deleted repo=%q", name)
				}
				continue
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			retry.delay = retirementBackoff(retry.delay)
			retry.after = time.Now().Add(retry.delay)
			// Keep this deadline even if a reload cuts the pass short.
			r.failures[name] = retry
			diagnostics.Logf("config connection retirement incomplete: %v retry_in=%s", err, retry.delay)
		}
		next[name] = retry
		r.cleanupProgress(len(plan) - i - 1)
		if r.nextRetry.IsZero() || retry.after.Before(r.nextRetry) {
			r.nextRetry = retry.after
		}
	}
	r.failures = next
	r.cleanupFinished()
	return nil
}

// pruneConnections holds the transition only for the handoff from the
// drained generation. Deletion takes a separate guard per repository.
func (d *serveDeps) pruneConnections(ctx context.Context, snap *config.Snapshot) (bool, error) {
	r := d.retirement
	reload := d.snapshots.BeginReload()
	defer reload.End()
	if reload.Current() != snap {
		r.notify()
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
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
			return false, err
		}
		r.mu.Lock()
		delete(r.complete, name)
		delete(r.failed, name)
		delete(r.required, name)
		r.mu.Unlock()
	}
	if err := d.st.PruneConnections(ctx, keep); err != nil {
		return false, err
	}
	r.mu.Lock()
	r.progress.Retirement = "idle"
	if snap.Config.Sync.CleanupOrphans && ready {
		r.progress.Cleanup = "running"
	}
	r.mu.Unlock()
	return snap.Config.Sync.CleanupOrphans && ready, nil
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
