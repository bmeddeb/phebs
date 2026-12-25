package sync

// Watch mode (T2.5): live search over local working repos. HEAD plus the
// configured revision allowlist is the exact change signal — commits, branch
// switches, and allowlisted branch/tag moves trigger; working-tree edits don't.
// A selector added or removed between ticks is a configuration edit, which
// reload reconciliation already schedules, so it alone does not request a sync.
//
// ponytail: exec-git polling every Interval instead of fsnotify — one ~5ms
// `rev-parse HEAD` per repo per tick, no dependency, no recursive-watch or
// kqueue trouble. Swap in fsnotify if watched-repo counts ever make polling
// measurable.

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/dispatchadmission"
	"github.com/bmeddeb/phebs/internal/store"
)

type Watcher struct {
	Store store.Store
	// Source supplies the watched connections and revision allowlist for
	// each tick. Publication wakes the loop even without a running ticker.
	Source   config.Source
	Interval time.Duration // default 3s
	Owners   *dispatchadmission.Owners
	// DataDir, when set, lets the first tick compare each source with its
	// bare mirror. A mirror that already carries the source's HEAD branch,
	// HEAD commit and allowlisted refs only records the baseline: boot-time
	// EnqueueMissing already owns that sync, and a second intent would wait
	// on the repository lock behind the startup index (PHEBS-63). Without a
	// DataDir, or on any mismatch or read error, the first tick still
	// enqueues so a move between the startup fetch and the baseline is never
	// lost.
	DataDir string
}

// Watched filters cfg down to the connections a Watcher should poll.
func Watched(cfg *config.Config) []config.Connection {
	var out []config.Connection
	for _, c := range cfg.Connections {
		if c.Watch {
			out = append(out, c)
		}
	}
	return out
}

// Run polls until ctx is cancelled. The first tick records baselines and
// enqueues only when the mirror does not already match the source —
// boot-time EnqueueMissing already syncs everything once. A moved HEAD
// enqueues the connection's sync job; dedupe and the sync→index chain do
// the rest. Debounce is inherent: at most one in-flight sync per connection,
// and the next tick re-checks after it lands.
func (w *Watcher) Run(ctx context.Context) {
	interval := w.Interval
	if interval == 0 {
		interval = 3 * time.Second
	}

	// Keep one loop per server. With no watches it holds neither a timer
	// nor a snapshot reader. Re-read the latest generation after a wake
	// so publications during a poll cannot be missed.
	var ticker *time.Ticker
	var ticks <-chan time.Time
	var changed <-chan struct{}
	var last map[watchKey]string
	refresh := func() {
		snap, release := w.Source.Acquire()
		defer release()
		changed = snap.Superseded()
		watched := Watched(snap.Config)
		last = retainBaselines(last, watched)
		switch {
		case len(watched) == 0 && ticker != nil:
			ticker.Stop()
			ticker, ticks = nil, nil
		case len(watched) > 0 && ticker == nil:
			ticker = time.NewTicker(interval)
			ticks = ticker.C
		}
	}
	refresh()
	defer func() {
		if ticker != nil {
			ticker.Stop()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-changed:
			refresh()
		case <-ticks:
			turn, err := w.Owners.Enter(ctx)
			if err != nil {
				return
			}
			w.tick(ctx, turn, last)
		}
	}
}

// A different checkout can have the same name and HEAD as the old one.
type watchKey struct{ name, url string }

func retainBaselines(last map[watchKey]string, watched []config.Connection) map[watchKey]string {
	next := make(map[watchKey]string, len(watched))
	for _, c := range watched {
		key := watchKey{c.Name, c.URL}
		if fingerprint, ok := last[key]; ok {
			next[key] = fingerprint
		}
	}
	return next
}

// tick polls every watched connection of the current configuration
// generation. The owner turn and the snapshot reader are released by
// deferred calls, so an early return can leak neither.
func (w *Watcher) tick(ctx context.Context, turn dispatchadmission.OwnerTurn, last map[watchKey]string) {
	defer turn.End()
	snap, release := w.Source.Acquire()
	defer release()
	revisions := snap.Config.Revisions
	for _, conn := range Watched(snap.Config) {
		source, err := resolveGenericGitSource(conn.URL)
		if err != nil {
			continue
		}
		if source.localPath == "" {
			continue
		}
		fingerprint, err := watchFingerprint(ctx, source.localPath, revisions[source.repoName])
		if err != nil {
			continue // repo busy or gone; next tick retries
		}
		key := watchKey{conn.Name, conn.URL}
		prev, seen := last[key]
		if !seen && w.mirrorMatches(ctx, source, fingerprint, revisions) {
			last[key] = fingerprint
			continue
		}
		if !seen || watchFingerprintsDiffer(prev, fingerprint) {
			if err := store.EnqueuePending(ctx, w.Store, store.JobSync, conn.Name, false); err != nil {
				continue // do not advance the baseline until the intent is durable
			}
			if seen {
				log.Printf("watch: %s indexed revision moved, sync requested", conn.Name)
			}
		}
		last[key] = fingerprint
	}
}

// mirrorMatches reports whether the bare mirror already holds the source's
// symbolic HEAD, HEAD commit and allowlisted refs. Reads are lock-free:
// fetch updates refs atomically, so a concurrent sync yields either the old
// or the new value and a mismatch simply keeps the enqueue.
func (w *Watcher) mirrorMatches(ctx context.Context, source genericGitSource, fingerprint string, revisions config.RevisionAllowlist) bool {
	if w.DataDir == "" {
		return false
	}
	mirror, err := SafeRepoDir(w.DataDir, source.repoName)
	if err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(mirror, "HEAD")); err != nil {
		return false
	}
	mirrorPrint, err := watchFingerprint(ctx, mirror, revisions[source.repoName])
	if err != nil || mirrorPrint != fingerprint {
		return false
	}
	sourceRef, err := runGit(ctx, source.localPath, "symbolic-ref", "-q", "HEAD")
	if err != nil || sourceRef == "" {
		return false // detached source: let the sync decide
	}
	mirrorRef, err := runGit(ctx, mirror, "symbolic-ref", "-q", "HEAD")
	return err == nil && mirrorRef == sourceRef
}

func watchFingerprint(ctx context.Context, dir string, configured map[string]string) (string, error) {
	head, err := runGit(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	refs := make([]string, 0, len(configured))
	for _, ref := range configured {
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	if len(refs) == 0 {
		return "HEAD=" + head, nil
	}
	args := []string{"for-each-ref", "--format=%(refname)=%(objectname)"}
	args = append(args, refs...)
	out, err := runGit(ctx, dir, args...)
	if err != nil {
		return "", err
	}
	values := make(map[string]string, len(refs))
	for _, line := range strings.Split(out, "\n") {
		ref, hash, ok := strings.Cut(line, "=")
		if ok {
			values[ref] = hash
		}
	}
	parts := []string{"HEAD=" + head}
	for _, ref := range refs {
		parts = append(parts, ref+"="+values[ref]) // empty records an absent ref
	}
	return strings.Join(parts, "\n"), nil
}

// watchFingerprintsDiffer reports whether the source moved between two ticks:
// its HEAD commit changed, or a ref present in both ticks moved. A ref only
// present in one tick came from a configuration edit (a removal or an added
// selector), which reload reconciliation schedules, so queuing a connection
// sync for it would run Git a second time for nothing.
func watchFingerprintsDiffer(previous, current string) bool {
	old := parseWatchFingerprint(previous)
	next := parseWatchFingerprint(current)
	if old["HEAD"] != next["HEAD"] {
		return true
	}
	for ref, hash := range old {
		if ref == "HEAD" {
			continue
		}
		if newHash, ok := next[ref]; ok && newHash != hash {
			return true
		}
	}
	return false
}

func parseWatchFingerprint(fingerprint string) map[string]string {
	values := make(map[string]string)
	for _, line := range strings.Split(fingerprint, "\n") {
		// Object names are hex, so the last separator is always the key's
		// end even when a ref name itself contains one.
		if at := strings.LastIndexByte(line, '='); at > 0 {
			values[line[:at]] = line[at+1:]
		}
	}
	return values
}
