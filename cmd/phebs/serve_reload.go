package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/diagnostics"
	"github.com/bmeddeb/phebs/internal/focusedindex"
	"github.com/bmeddeb/phebs/internal/recovery"
	"github.com/bmeddeb/phebs/internal/store"
	"gopkg.in/yaml.v3"
)

// serveReloadDrainTimeout bounds how long an accepted reload waits for readers
// of older generations before it releases the reload lock. A fetch can hold
// its snapshot while it waits for the mirror lock and an index build runs much
// longer than revision resolution, so the wait is advisory: a timeout leaves
// the new generation live and only records that older readers are still
// finishing on their own snapshots. Tests shorten it.
var serveReloadDrainTimeout = 30 * time.Second

var errServeConfigNotFileBacked = errors.New("configuration is not file-backed")

// reloadResult reports an accepted reload or a fixed rejection reason.
// Drain is "complete" when every
// older reader finished within the timeout, "incomplete" when some are still
// running, or "interrupted" when the process started shutting down.
type reloadResult struct {
	Generation uint64
	Changes    config.Changes
	Drain      string
	Wait       time.Duration
	// DigestErr reports a durability warning after a successful rename.
	DigestErr        error
	syncs            syncSchedule
	revisions        revisionSchedule
	revisionOutcomes revisionOutcomes
	reason           string // Fixed classification for the admin read. Never copy an error string.
}

// startServeReload handles SIGHUP once every consumer is wired. The loop
// stops with the process context.
func startServeReload(d *serveDeps) {
	// Register synchronously before the listener can advertise readiness.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGHUP)
	d.stopReloadSignals = func() { signal.Stop(signals) }
	d.runBackground(func() { reloadLoop(d.ctx, d, signals, reloadServeConfig) })
}

// reloadLoop applies SIGHUP one reload at a time. A signal that arrives while
// a reload is running leaves one pending attempt in the channel, so the final
// file state is always applied.
func reloadLoop(ctx context.Context, d *serveDeps, signals <-chan os.Signal, reload func(context.Context, *serveDeps) (reloadResult, error)) {
	var retry <-chan time.Time
	report := func(syncs syncSchedule, revisions revisionSchedule) {
		retry = nil
		if (syncs.remaining > 0 || revisions.remaining > 0) && ctx.Err() == nil {
			retry = time.After(syncRetryInterval)
		}
		if syncs.submitted+syncs.canceled+syncs.remaining > 0 {
			diagnostics.Logf("config connection sync submitted=%d pending_retry=%d canceled=%d", syncs.submitted, syncs.remaining, syncs.canceled)
		}
		if revisions.submitted+revisions.skipped+revisions.remaining > 0 {
			diagnostics.Logf("config revision reconciliation submitted=%d fetch=%d index=%d skipped=%d pending_retry=%d",
				revisions.submitted, revisions.fetch, revisions.index, revisions.skipped, revisions.remaining)
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case req := <-d.connections.requests:
			result, err := d.applyConnectionEdit(ctx, req)
			if err == nil && result.Generation != 0 {
				d.reloadMonitor.saved(result)
				report(result.syncs, result.revisions)
			}
			req.respond(result, err, d.connectionSync)
			continue
		case edit := <-d.managed.requests:
			// Serialize browser saves with signals and timer retries. Only a
			// published edit runs a submission pass or changes the retry timer.
			result, err := d.applyRevisionEdit(ctx, edit)
			if err == nil && result.Generation != 0 {
				d.reloadMonitor.saved(result)
				report(result.syncs, result.revisions)
			}
			edit.respond(result, err)
			continue
		case <-retry:
			retried := retryConnectionSync(ctx, d)
			retriedRevisions, outcomes := retryRevisionSync(ctx, d)
			d.reloadMonitor.retried(retried.remaining, outcomes, retriedRevisions.remaining)
			report(retried, retriedRevisions)
			continue
		case <-signals:
			if ctx.Err() != nil {
				return
			}
		}
		d.reloadMonitor.begin()
		result, err := reload(ctx, d)
		d.reloadMonitor.finish(result, err)
		switch {
		case errors.Is(err, errServeConfigNotFileBacked):
			diagnostics.Logf("config reload ignored: %v", err)
		case err != nil:
			diagnostics.Logf("config reload rejected: %v", err)
		default:
			diagnostics.Logf("config reload accepted gen=%d %s drain=%s wait=%s", result.Generation, result.Changes, result.Drain, result.Wait.Round(time.Millisecond))
			report(result.syncs, result.revisions)
			if result.DigestErr != nil {
				log.Printf("WARNING: config reload gen=%d is live but backup descriptor durability is uncertain", result.Generation)
			}
		}
	}
}

// Local SurrealDB publishes a descriptor. PostgreSQL updates the session
// holding the installation lock instead.
type serverDigestPublisher interface {
	UpdateServerConfigDigest(context.Context, string) error
}

type localDigestPublisher interface {
	UpdateLocalConfigDigest(string) error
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
	local, hasLocal := d.st.(localDigestPublisher)
	server, hasServer := d.st.(serverDigestPublisher)
	if !hasLocal && !hasServer {
		result.reason = "restart_required"
		return result, errors.New("configuration changes on this backend require a restart")
	}
	reload := d.snapshots.BeginReload()
	defer reload.End()
	active := reload.Current().Config
	candidate, raw, err := newServeConfigSource(d.flags).load()
	if err != nil {
		// Decoder errors can quote values from the file. The signal loop logs this error.
		result.reason = "invalid_config"
		return result, errors.New("load: could not read or validate configuration")
	}
	// The explicit empty-list guard applies to operator connections only.
	inline := func(c *config.Config) int {
		n := len(c.Connections)
		if p := c.ManagedConnections; p != nil {
			n -= len(p.Entries()) + len(p.Bindings)
		}
		return n
	}
	if err := validateReloadDocument(raw, inline(active) > 0 && inline(candidate) == 0); err != nil {
		result.reason = "invalid_config"
		return result, err
	}
	d.managed.overlay(candidate)
	if candidate.ManagesConnections() {
		candidate, err = candidate.WithManagedConnections(active.ManagedConnections.Entries())
		if err != nil {
			result.reason = "invalid_config"
			return result, errors.New("load: invalid managed connection ownership")
		}
	}
	changes := config.Diff(active, candidate)
	if len(changes.Restart) > 0 {
		result.reason = "restart_required"
		return result, fmt.Errorf("restart-bound sections changed: %s", strings.Join(changes.Restart, ", "))
	}
	// Share the mutation side with index work. An exclusive backup either
	// finishes first or revalidates the new identity. Release before drain.
	release, err := focusedindex.AcquireMutationLock(ctx, filepath.Join(active.Server.DataDir, "index"))
	if err != nil {
		result.reason = "backup_lock"
		return result, errors.New("cannot acquire backup exclusion")
	}
	published, err := reload.PublishPrepared(candidate, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		digest := recovery.ConfigDigest(raw)
		if hasServer {
			if err := server.UpdateServerConfigDigest(ctx, digest); err != nil {
				return errors.New("cannot publish backup identity")
			}
			return nil
		}
		err := local.UpdateLocalConfigDigest(digest)
		if errors.Is(err, store.ErrRuntimeDurability) {
			result.DigestErr = err
			return nil
		}
		if err != nil {
			return errors.New("cannot publish backup descriptor")
		}
		return nil
	})
	release()
	if err != nil {
		result.reason = "publication_failed"
		return result, fmt.Errorf("publish: %w", err)
	}
	return reconcilePublished(ctx, d, reload, active, published, changes, result), nil
}

// Both publication paths release backup exclusion before draining readers,
// then hand off work while still owning the configuration transition.
func reconcilePublished(ctx context.Context, d *serveDeps, reload *config.Reload, active *config.Config, published *config.Snapshot, changes config.Changes, result reloadResult) reloadResult {
	waitCtx, cancel := context.WithTimeout(ctx, serveReloadDrainTimeout)
	defer cancel()
	started := time.Now()
	err := reload.WaitIdle(waitCtx)
	result.Wait = time.Since(started)
	switch {
	case err == nil:
		result.Drain = "complete"
	case errors.Is(err, context.DeadlineExceeded):
		result.Drain = "incomplete"
	case ctx.Err() != nil:
		result.Drain = "interrupted"
	default:
		result.Drain = "incomplete"
	}
	// Keep the transition until the queue handoff completes, even if
	// older readers outlasted the advisory drain. Backup exclusion is
	// already released and no network discovery runs on the signal loop.
	d.retirement.accepted(published.Generation, changes.Connections)
	d.connectionSync.merge(changes.Connections)
	result.syncs = d.connectionSync.submit(ctx, d.st, published.Config)
	// Hand the changed revision allowlists to the workers while the
	// transition is still held, so a comment-only reload cannot leave the
	// edit unscheduled. Nothing above waits for Git or an index build.
	d.revisionSync.merge(changes.Revisions, active, published.Generation)
	result.revisions, result.revisionOutcomes = d.revisionSync.submit(ctx, d.st, published.Config)
	result.Generation = published.Generation
	result.Changes = changes
	return result
}

// A typed decode alone accepts null as a zero Config and stops at the
// first YAML document. Check the very bytes that will identify the backup.
func validateReloadDocument(raw []byte, clearing bool) error {
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	var doc, extra yaml.Node
	if decoder.Decode(&doc) != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode ||
		doc.Content[0].ShortTag() != "!!map" || !errors.Is(decoder.Decode(&extra), io.EOF) {
		return errors.New("load: expected one complete YAML mapping")
	}
	entries := doc.Content[0].Content
	for i := 0; i+1 < len(entries); i += 2 {
		if entries[i].Value != "connections" {
			continue
		}
		value := entries[i+1]
		if value.ShortTag() == "!!null" || (clearing && (value.Kind != yaml.SequenceNode || len(value.Content) != 0)) {
			return errors.New("load: use connections: [] to remove all connections")
		}
		return nil
	}
	if clearing {
		return errors.New("load: use connections: [] to remove all connections")
	}
	return nil
}
