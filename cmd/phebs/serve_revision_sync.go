package main

import (
	"context"
	"errors"
	"slices"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
)

// Keep only repositories whose reload intent has not reached the durable
// queue. Reload rejects every restart-bound edit, so an accepted file keeps
// the intent across failed submissions and the signal loop retries it on the
// connection timer. The queue holds repository names, never selectors: the
// indexer resolves the allowlist from the snapshot it acquires.
type revisionSyncQueue []revisionIntent

// revisionIntent is one repository whose revision mapping differs from the
// active configuration. fetch records that the candidate maps it to a ref the
// active configuration did not reference, so the mirror cannot hold that ref
// yet.
type revisionIntent struct {
	repo  string
	fetch bool
}

// revisionSchedule counts one bounded submission pass for the reload log. No
// repository is dropped silently: skipped ones are outside this reload's reach
// (no repository row, no configured claim) and belong to discovery and
// retirement, which report them themselves.
type revisionSchedule struct {
	submitted int
	fetch     int
	sync      int
	index     int
	skipped   int
	remaining int
}

// merge queues the repositories of one accepted diff. A retry re-reads the
// latest configuration, so a later reload can queue the same repository again;
// the name set keeps one intent per repository.
func (q *revisionSyncQueue) merge(changes []config.RevisionChange, active, candidate *config.Config) {
	if len(changes) == 0 {
		return
	}
	queued := make(map[string]bool, len(*q)+len(changes))
	for _, intent := range *q {
		queued[intent.repo] = true
	}
	for _, change := range changes {
		if queued[change.Repo] {
			continue
		}
		queued[change.Repo] = true
		*q = append(*q, revisionIntent{repo: change.Repo, fetch: needsRefFetch(active, candidate, change.Repo)})
	}
}

// needsRefFetch reports whether the candidate maps the repository to a ref the
// active configuration did not reference. A removal, a selector rename over
// the same ref, and a new selector over an already referenced ref need no
// transfer: the mirror already holds those refs and only the published
// allowlist changes.
func needsRefFetch(active, candidate *config.Config, repo string) bool {
	known := make(map[string]bool, len(active.Revisions[repo]))
	for _, ref := range active.Revisions[repo] {
		known[ref] = true
	}
	for _, ref := range candidate.Revisions[repo] {
		if !known[ref] {
			return true
		}
	}
	return false
}

// Spend one bounded interval handing affected repositories to the workers.
// Acceptance never depends on this pass: a failure stays queued for the next
// attempt, exactly like an unscheduled connection sync. Failed names go behind
// untried ones so one slow lookup cannot starve the rest.
func (q *revisionSyncQueue) submit(ctx context.Context, st store.Store, cfg *config.Config) revisionSchedule {
	if len(*q) == 0 {
		return revisionSchedule{}
	}
	work, cancel := context.WithTimeout(ctx, syncSubmitTimeout)
	defer cancel()
	var failed []revisionIntent
	var result revisionSchedule
	for len(*q) > 0 && work.Err() == nil {
		intent := (*q)[0]
		*q = (*q)[1:]
		kind, target, err := revisionJob(work, st, cfg, intent)
		switch {
		case errors.Is(err, errRevisionUnreachable):
			result.skipped++
		case err != nil:
			failed = append(failed, intent)
		default:
			if err := store.EnqueuePending(work, st, kind, target, false); err != nil {
				failed = append(failed, intent)
				continue
			}
			result.submitted++
			switch kind {
			case store.JobFetch:
				result.fetch++
			case store.JobSync:
				result.sync++
			default:
				result.index++
			}
		}
	}
	*q = append(*q, failed...)
	if len(*q) == 0 {
		*q = nil
	}
	result.remaining = len(*q)
	return result
}

// errRevisionUnreachable marks a repository that no retry of this pass can
// schedule: the store holds no row for it (discovery owns the first sync) or no
// configured connection claims it (retirement owns the removal).
var errRevisionUnreachable = errors.New("repository outside revision reconciliation")

// revisionJob picks the queue work for one affected repository. A ref the
// mirror cannot hold yet needs a transfer: a code-host repository fetches that
// single mirror and chains its index, while a single-repository Git connection
// runs its ordinary sync. A removal or a same-ref rename only needs an index;
// the indexer reuses a matching generation or rebuilds, and the allowlist it
// resolves from the new snapshot drops the removed selectors. Only a transfer
// needs a claiming connection: an index run reads the configured allowlist for
// a repository that discovery already created.
func revisionJob(ctx context.Context, st store.Store, cfg *config.Config, intent revisionIntent) (store.JobKind, string, error) {
	if _, err := st.GetRepo(ctx, intent.repo); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", "", errRevisionUnreachable
		}
		return "", "", err
	}
	if !intent.fetch {
		return store.JobIndex, intent.repo, nil
	}
	claims, err := st.GetRepoConnections(ctx, intent.repo)
	if err != nil {
		return "", "", err
	}
	for _, conn := range cfg.Connections {
		if !slices.Contains(claims, conn.Name) {
			continue
		}
		if conn.Type == "git" {
			return store.JobSync, conn.Name, nil
		}
		return store.JobFetch, intent.repo, nil
	}
	return "", "", errRevisionUnreachable
}

func retryRevisionSync(ctx context.Context, d *serveDeps) revisionSchedule {
	reload := d.snapshots.BeginReload()
	defer reload.End()
	return d.revisionSync.submit(ctx, d.st, reload.Current().Config)
}
