package main

import (
	"context"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
)

// Keep only names whose reload intent has not reached the durable queue.
// The snapshot transition serializes edits and retries. Startup already
// schedules all configured connections, so no second durable queue is needed.
type connectionSyncQueue []string

type syncSchedule struct {
	submitted int
	remaining int
}

const (
	syncSubmitTimeout = 3 * time.Second
	syncRetryInterval = 5 * time.Second
)

// A removed name must not be retried. A modified name keeps its place
// because the sync worker resolves the connection when it takes the job.
func (q *connectionSyncQueue) merge(changes []config.ConnectionChange) {
	if len(changes) == 0 {
		return
	}
	wanted := make(map[string]bool, len(*q)+len(changes))
	for _, name := range *q {
		wanted[name] = true
	}
	for _, change := range changes {
		if change.Kind == config.ChangeRemoved {
			delete(wanted, change.Name)
		} else if !wanted[change.Name] {
			wanted[change.Name] = true
			*q = append(*q, change.Name)
		}
	}
	active := (*q)[:0]
	for _, name := range *q {
		if wanted[name] {
			active = append(active, name)
		}
	}
	clear((*q)[len(active):])
	*q = active
}

// Spend one bounded interval submitting ordinary freshness events. Pending
// jobs coalesce atomically, while a running sync gets one pending successor.
// Put failed names behind untried names so a slow connection cannot starve
// the rest. Never surface raw queue errors in the reload log.
func (q *connectionSyncQueue) submit(ctx context.Context, st store.Store) syncSchedule {
	if len(*q) == 0 {
		return syncSchedule{}
	}
	work, cancel := context.WithTimeout(ctx, syncSubmitTimeout)
	defer cancel()
	var failed []string
	var submitted int
	for len(*q) > 0 && work.Err() == nil {
		name := (*q)[0]
		*q = (*q)[1:]
		if err := store.EnqueuePending(work, st, store.JobSync, name, false); err != nil {
			failed = append(failed, name)
		} else {
			submitted++
		}
	}
	*q = append(*q, failed...)
	if len(*q) == 0 {
		*q = nil
	}
	return syncSchedule{submitted: submitted, remaining: len(*q)}
}

func retryConnectionSync(ctx context.Context, d *serveDeps) syncSchedule {
	reload := d.snapshots.BeginReload()
	defer reload.End()
	return d.connectionSync.submit(ctx, d.st)
}
