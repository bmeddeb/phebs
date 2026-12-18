package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/diagnostics"
	"github.com/bmeddeb/phebs/internal/recovery"
)

// serveReloadDrainTimeout bounds how long an accepted reload waits for readers
// of older generations before it releases the reload lock. A fetch can hold
// its snapshot while it waits for the mirror lock and an index build runs much
// longer than revision resolution, so the wait is advisory: a timeout leaves
// the new generation live and only records that older readers are still
// finishing on their own snapshots. Tests shorten it.
var serveReloadDrainTimeout = 30 * time.Second

var errServeConfigNotFileBacked = errors.New("configuration is not file-backed")

// reloadResult reports an accepted reload. Drain is "complete" when every
// older reader finished within the timeout, "incomplete" when some are still
// running, or "interrupted" when the process started shutting down.
type reloadResult struct {
	Generation uint64
	Changes    config.Changes
	Drain      string
	Wait       time.Duration
	// DigestErr is set when the configuration went live but the backup
	// digest could not be republished; backups fail closed until a later
	// reload succeeds.
	DigestErr error
}

// startServeReload handles SIGHUP once every consumer is wired. The loop
// stops with the process context.
func startServeReload(d *serveDeps) {
	d.runBackground(func() { reloadLoop(d.ctx, d, reloadServeConfig) })
}

// reloadLoop applies SIGHUP one reload at a time. A signal that arrives while
// a reload is running leaves one pending attempt in the channel, so the final
// file state is always applied.
func reloadLoop(ctx context.Context, d *serveDeps, reload func(context.Context, *serveDeps) (reloadResult, error)) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGHUP)
	defer signal.Stop(signals)
	for {
		select {
		case <-ctx.Done():
			return
		case <-signals:
		}
		result, err := reload(ctx, d)
		switch {
		case errors.Is(err, errServeConfigNotFileBacked):
			diagnostics.Logf("config reload ignored: %v", err)
		case err != nil:
			diagnostics.Logf("config reload rejected: %v", err)
		default:
			diagnostics.Logf("config reload accepted gen=%d %s drain=%s wait=%s", result.Generation, result.Changes, result.Drain, result.Wait.Round(time.Millisecond))
			if result.DigestErr != nil {
				log.Printf("WARNING: config reload gen=%d is live but the backup digest was not republished: %v", result.Generation, result.DigestErr)
			}
		}
	}
}

// reloadServeConfig loads the candidate from the original -config path and
// activates it when it is valid and reloadable. A rejected candidate returns
// an error and leaves the running configuration and the backup digest
// untouched. An accepted one is published even when older readers outlast the
// drain timeout; only a shutdown interrupts the wait.
func reloadServeConfig(ctx context.Context, d *serveDeps) (reloadResult, error) {
	var result reloadResult
	if d.semanticLaunch != nil || d.flags.configPath == "" {
		return result, errServeConfigNotFileBacked
	}
	candidate, raw, err := newServeConfigSource(d.flags).load()
	if err != nil {
		return result, fmt.Errorf("load: %w", err)
	}
	changes := config.Diff(d.snapshots.Current().Config, candidate)
	if len(changes.Restart) > 0 {
		return result, fmt.Errorf("restart-bound sections changed: %s", strings.Join(changes.Restart, ", "))
	}
	reload := d.snapshots.BeginReload()
	published, err := reload.Publish(candidate)
	if err != nil {
		reload.End()
		return result, fmt.Errorf("publish: %w", err)
	}
	// The identity follows the live configuration first, so a backup made
	// with the reloaded file passes even when the drain below times out.
	if err := d.st.UpdateLocalConfigDigest(recovery.ConfigDigest(raw)); err != nil {
		result.DigestErr = err
	}
	waitCtx, cancel := context.WithTimeout(ctx, serveReloadDrainTimeout)
	defer cancel()
	started := time.Now()
	err = reload.WaitIdle(waitCtx)
	reload.End()
	result.Wait = time.Since(started)
	switch {
	case err == nil:
		result.Drain = "complete"
	case errors.Is(err, context.DeadlineExceeded):
		result.Drain = "incomplete"
	case ctx.Err() != nil:
		result.Drain = "interrupted"
	default:
		return result, fmt.Errorf("wait: %w", err)
	}
	result.Generation = published.Generation
	result.Changes = changes
	return result, nil
}
