package api

import (
	"context"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

const ReloadStatusPath = "/api/reload-status"

// ReloadStatus is process-local. LastAttempt is absent until the first
// completed SIGHUP. A new generation can become active during reader drain.
type ReloadStatus struct {
	Reconciliation     *ReconciliationStatus `json:"reconciliation,omitempty"`
	LastRevisionChange *RevisionChangeStatus `json:"last_revision_change,omitempty"`
	ActiveGeneration   uint64                `json:"active_generation"`
	InProgress         bool                  `json:"in_progress"`
	PendingSyncRetries int                   `json:"pending_sync_retries"`
	// PendingRevisionRetries counts repositories whose revision edit has not
	// reached the durable queue yet, across every pending edit.
	PendingRevisionRetries int            `json:"pending_revision_retries"`
	LastAttempt            *ReloadAttempt `json:"last_attempt,omitempty"`
}

// ReconciliationStatus describes the worker handoff for one generation.
// Pending includes failed discoveries. CleanupRemaining counts entries in the
// current pass, including the one being checked. Retries can outlive a pass.
type ReconciliationStatus struct {
	Generation       uint64     `json:"generation"`
	PendingDiscovery int        `json:"pending_discovery"`
	FailedDiscovery  int        `json:"failed_discovery"`
	DiscoveryRunning bool       `json:"discovery_running"`
	Retirement       string     `json:"retirement" enum:"idle,pending,running,retrying"`
	Cleanup          string     `json:"cleanup" enum:"disabled,idle,waiting_discovery,pending,running,retrying"`
	CleanupRemaining int        `json:"cleanup_remaining"`
	CleanupRetries   int        `json:"cleanup_retries"`
	RetryAt          *time.Time `json:"retry_at,omitempty"`
}

// RevisionChangeStatus retains the latest mapping edit even after an// RevisionChangeStatus retains the outcome of the latest accepted mapping
// edit even after an unrelated reload. Scheduling reports what happened to
// that edit's repositories: every one reached the queue (scheduled), at least
// one is still waiting for a retry (deferred), some reached the queue while
// others are outside this server's reach (partial), or none of them is
// reachable until discovery creates their rows (unreachable).// retry, or none of them is reachable until discovery creates their rows.
type RevisionChangeStatus struct {
	Generation          uint64 `json:"generation"`
	ChangedRepositories int    `json:"changed_repositories"`
	Scheduling          string `json:"scheduling" enum:"scheduled,deferred,partial,unreachable"`
}

// ReloadAttempt deliberately has no free-form diagnostic, configuration,
// repository name, path or backup digest.
type ReloadAttempt struct {
	CompletedAt               time.Time `json:"completed_at"`
	Outcome                   string    `json:"outcome" enum:"accepted,rejected,ignored"`
	Reason                    string    `json:"reason,omitempty"`
	Generation                uint64    `json:"generation,omitempty"`
	Drain                     string    `json:"drain,omitempty"`
	BackupDurabilityUncertain bool      `json:"backup_durability_uncertain,omitempty"`
}

func registerReloadStatus(api huma.API, opts Options) {
	type output struct {
		CacheControl string `header:"Cache-Control"`
		Body         ReloadStatus
	}
	huma.Get(api, ReloadStatusPath, func(ctx context.Context, _ *struct{}) (*output, error) {
		if opts.IsAdmin == nil || !opts.IsAdmin(ctx) {
			return nil, huma.Error403Forbidden("administrator access required")
		}
		if opts.ReloadStatusSource == nil {
			return nil, huma.Error503ServiceUnavailable("reload status unavailable")
		}
		return &output{CacheControl: "no-store", Body: opts.ReloadStatusSource()}, nil
	})
}
