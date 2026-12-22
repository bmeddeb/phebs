package main

import (
	"errors"
	"sync"
	"time"

	"github.com/bmeddeb/phebs/internal/api"
)

// The signal loop is the only writer. No monitor lock spans file loading,
// waiting for readers, queue operations or a store call. Published attempts
// are immutable, so a status read never needs the reload transition lock.
type reloadMonitor struct {
	mu     sync.Mutex
	status api.ReloadStatus
}

func (d *serveDeps) reloadStatusSnapshot() api.ReloadStatus {
	m := &d.reloadMonitor
	m.mu.Lock()
	defer m.mu.Unlock()
	status := m.status
	status.Reconciliation = d.retirement.snapshot()
	status.ActiveGeneration = d.snapshots.Current().Generation
	return status
}

func (m *reloadMonitor) begin() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status.InProgress = true
}

func (m *reloadMonitor) finish(result reloadResult, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	attempt := &api.ReloadAttempt{CompletedAt: time.Now().UTC()}
	switch {
	case errors.Is(err, errServeConfigNotFileBacked):
		attempt.Outcome = "ignored"
		attempt.Reason = "not_file_backed"
	case err != nil:
		attempt.Outcome = "rejected"
		attempt.Reason = result.reason
		if attempt.Reason == "" {
			attempt.Reason = "reload_failed"
		}
	default:
		attempt.Outcome = "accepted"
		attempt.Generation = result.Generation
		attempt.Drain = result.Drain
		attempt.BackupDurabilityUncertain = result.DigestErr != nil
		m.status.PendingSyncRetries = result.syncs.remaining
		if n := len(result.Changes.Revisions); n > 0 {
			m.status.LastRevisionChange = &api.RevisionChangeStatus{Generation: result.Generation, ChangedRepositories: n, Scheduling: "manual"}
		}
	}
	m.status.LastAttempt = attempt
	m.status.InProgress = false
}

func (m *reloadMonitor) retried(remaining int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status.PendingSyncRetries = remaining
}
