package main

import (
	"errors"
	"sync"
	"time"

	"github.com/bmeddeb/phebs/internal/api"
)

// The reload loop is the only writer. No monitor lock spans file loading,
// waiting for readers, queue operations or a store call. Published attempts
// and revision reports are immutable: an update builds a new record and
// replaces the pointer under the lock, so a status response that already left
// the lock never changes and never races with a marshal.
type reloadMonitor struct {
	mu     sync.Mutex
	status api.ReloadStatus
	// edit tracks the last accepted revision edit separately from the
	// global backlog. A pass that belongs to another edit must not rewrite
	// its outcome.
	edit revisionEdit
}

// revisionEdit accumulates what happened to the repositories of the last
// accepted revision edit: reached the queue, skipped as out of reach, or still
// waiting. Every changed repository is in exactly one of the three.
type revisionEdit struct {
	generation uint64
	changed    int
	submitted  int
	skipped    int
	pending    int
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
		m.published(result)
	}
	m.status.LastAttempt = attempt
	m.status.InProgress = false
}

// A browser save updates queue progress without replacing the last SIGHUP.
func (m *reloadMonitor) saved(result reloadResult) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.published(result)
}

func (m *reloadMonitor) published(result reloadResult) {
	m.status.PendingSyncRetries = result.syncs.remaining
	if n := len(result.Changes.Revisions); n > 0 {
		m.edit = revisionEdit{generation: result.Generation, changed: n}
		m.publishRevisionStatus()
	}
	m.applyRevisionOutcomes(result.revisionOutcomes, result.revisions.remaining)
}

// applyRevisionOutcomes folds one submission pass into the last edit's
// outcome. PendingRevisionRetries stays global: it counts every repository
// still waiting, including edits older than the reported one. A pass that
// processed nothing from the reported edit leaves its outcome alone.
func (m *reloadMonitor) applyRevisionOutcomes(outcomes revisionOutcomes, remaining int) {
	m.status.PendingRevisionRetries = remaining
	if m.edit.changed == 0 {
		return
	}
	outcome, touched := outcomes[m.edit.generation]
	if !touched {
		return
	}
	m.edit.submitted += outcome.submitted
	m.edit.skipped += outcome.skipped
	m.edit.pending = outcome.pending
	m.publishRevisionStatus()
}

// publishRevisionStatus replaces the published record: a switch under the
// lock, never an edit of a record an earlier response may still hold.
func (m *reloadMonitor) publishRevisionStatus() {
	edit := m.edit
	m.status.LastRevisionChange = &api.RevisionChangeStatus{
		Generation:          edit.generation,
		ChangedRepositories: edit.changed,
		Scheduling:          revisionScheduling(edit),
	}
}

// revisionScheduling reports what happened to the repositories of the last
// revision edit: every one reached the queue, at least one is still waiting
// for a retry, some reached the queue while others are outside this server's
// reach, or none of them is reachable yet.
func revisionScheduling(edit revisionEdit) string {
	switch {
	case edit.pending > 0:
		return "deferred"
	case edit.skipped == 0 && edit.submitted >= edit.changed:
		return "scheduled"
	case edit.submitted == 0:
		return "unreachable"
	default:
		return "partial"
	}
}

// retried records the outcome of one timer pass, so a deferred edit becomes
// scheduled as soon as its repositories reach the queue. A connection-only
// retry, or one that only processed another edit's intents, does not touch the
// last edit's outcome.
func (m *reloadMonitor) retried(syncs int, outcomes revisionOutcomes, remaining int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status.PendingSyncRetries = syncs
	m.applyRevisionOutcomes(outcomes, remaining)
}
