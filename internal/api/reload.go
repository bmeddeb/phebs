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
	ActiveGeneration   uint64         `json:"active_generation"`
	InProgress         bool           `json:"in_progress"`
	PendingSyncRetries int            `json:"pending_sync_retries"`
	LastAttempt        *ReloadAttempt `json:"last_attempt,omitempty"`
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
