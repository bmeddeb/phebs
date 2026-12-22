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
	canceled  int
	remaining int
}

const (
	syncSubmitTimeout = 3 * time.Second
	syncRetryInterval = 5 * time.Second
)

// Queue names only. The latest accepted configuration determines whether
// each retry submits work or cancels it, including after a name is reused.
func (q *connectionSyncQueue) merge(changes []config.ConnectionChange) {
	if len(changes) == 0 {
		return
	}
	queued := make(map[string]bool, len(*q)+len(changes))
	for _, name := range *q {
		queued[name] = true
	}
	for _, change := range changes {
		if !queued[change.Name] {
			queued[change.Name] = true
			*q = append(*q, change.Name)
		}
	}
}

// Spend one bounded interval submitting ordinary freshness events. Pending
// jobs coalesce atomically, while a running sync gets one pending successor.
// Put failed names behind untried names so a slow connection cannot starve
// the rest. Never surface raw queue errors in the reload log.
func (q *connectionSyncQueue) submit(ctx context.Context, st store.Store, cfg *config.Config) syncSchedule {
	if len(*q) == 0 {
		return syncSchedule{}
	}
	work, cancel := context.WithTimeout(ctx, syncSubmitTimeout)
	defer cancel()
	var failed []string
	active := make(map[string]bool, len(cfg.Connections))
	for _, conn := range cfg.Connections {
		active[conn.Name] = true
	}
	var result syncSchedule
	for len(*q) > 0 && work.Err() == nil {
		name := (*q)[0]
		*q = (*q)[1:]
		if !active[name] {
			n, err := st.CancelPendingJobs(work, store.JobSync, name)
			if err != nil {
				failed = append(failed, name)
			} else {
				result.canceled += n
			}
		} else if err := store.EnqueuePending(work, st, store.JobSync, name, false); err != nil {
			failed = append(failed, name)
		} else {
			result.submitted++
		}
	}
	*q = append(*q, failed...)
	if len(*q) == 0 {
		*q = nil
	}
	result.remaining = len(*q)
	return result
}

func retryConnectionSync(ctx context.Context, d *serveDeps) syncSchedule {
	reload := d.snapshots.BeginReload()
	defer reload.End()
	return d.connectionSync.submit(ctx, d.st, reload.Current().Config)
}
