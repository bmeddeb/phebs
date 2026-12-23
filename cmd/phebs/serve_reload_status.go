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
		m.status.PendingRevisionRetries = result.revisions.remaining
		if n := len(result.Changes.Revisions); n > 0 {
			m.status.LastRevisionChange = &api.RevisionChangeStatus{
				Generation:          result.Generation,
				ChangedRepositories: n,
				Scheduling:          revisionScheduling(result.revisions),
			}
		}
	}
	m.status.LastAttempt = attempt
	m.status.InProgress = false
}

// revisionScheduling reports what the accepted reload did with the changed
// allowlists: every affected repository reached the queue, some are still
// waiting for the next attempt, or none is in this server's reach yet because
// no discovery has created its repository row.
func revisionScheduling(schedule revisionSchedule) string {
	switch {
	case schedule.remaining > 0:
		return "deferred"
	case schedule.submitted > 0:
		return "scheduled"
	default:
		return "unreachable"
	}
}

// retried records the outcome of one retry pass, so a deferred edit becomes
// scheduled as soon as its repositories reach the queue.
func (m *reloadMonitor) retried(syncs int, revisions revisionSchedule) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status.PendingSyncRetries = syncs
	m.status.PendingRevisionRetries = revisions.remaining
	if change := m.status.LastRevisionChange; change != nil {
		change.Scheduling = revisionScheduling(revisions)
	}
}
