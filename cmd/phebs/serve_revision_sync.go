package main

import (
	"context"
	"errors"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
	phebssync "github.com/bmeddeb/phebs/internal/sync"
)

// Keep only repositories whose reload intent has not reached the durable
// queue. Reload rejects every restart-bound edit, so an accepted file keeps
// the intent across failed submissions and the signal loop retries it on the
// connection timer. The queue holds repository names, never selectors: the
// indexer resolves the allowlist from the snapshot it acquires.
type revisionSyncQueue []revisionIntent

// revisionIntent is one repository whose revision mapping differs from the
// active configuration. fetch records that an edit maps it to a ref the active
// configuration did not reference, so the mirror cannot hold that ref yet.
// generation is the accepted reload that last queued the repository, so one
// pass can report the outcome per edit instead of only in aggregate.
type revisionIntent struct {
	repo       string
	fetch      bool
	generation uint64
}

// revisionSchedule counts one bounded submission pass for the reload log. No
// repository is dropped silently: skipped ones are outside this reload's reach
// (no repository row, no configured claim that still points at it) and belong
// to discovery and retirement, which report them themselves.
type revisionSchedule struct {
	submitted int
	fetch     int
	index     int
	skipped   int
	remaining int
}

// revisionOutcome is what one submission pass did with the repositories of
// one accepted edit. Pending counts the edit's intents still in the queue
// after the pass; a retry of an unrelated edit's intents never touches it.
type revisionOutcome struct {
	submitted int
	skipped   int
	pending   int
}

// revisionOutcomes reports the pass per edit generation. A generation is
// present only when this pass processed one of its intents or left one
// queued, so an unrelated pass cannot rewrite the last edit's outcome.
type revisionOutcomes map[uint64]revisionOutcome

// merge queues the repositories of one accepted diff. A retry re-reads the
// latest configuration, so a later reload can queue the same repository again;
// the name set keeps one intent per repository. A later edit that needs a
// transfer upgrades a pending no-transfer intent, and an outstanding transfer
// survives a later rename, so neither edit can drop the fetch the other needs.
func (q *revisionSyncQueue) merge(changes []config.RevisionChange, active, candidate *config.Config, generation uint64) {
	if len(changes) == 0 {
		return
	}
	queued := make(map[string]int, len(*q)+len(changes))
	for i, intent := range *q {
		queued[intent.repo] = i
	}
	for _, change := range changes {
		fetch := needsRefFetch(active, candidate, change.Repo)
		if i, ok := queued[change.Repo]; ok {
			(*q)[i].fetch = (*q)[i].fetch || fetch
			(*q)[i].generation = generation
			continue
		}
		queued[change.Repo] = len(*q)
		*q = append(*q, revisionIntent{repo: change.Repo, fetch: fetch, generation: generation})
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
func (q *revisionSyncQueue) submit(ctx context.Context, st store.Store, cfg *config.Config) (revisionSchedule, revisionOutcomes) {
	if len(*q) == 0 {
		return revisionSchedule{}, nil
	}
	work, cancel := context.WithTimeout(ctx, syncSubmitTimeout)
	defer cancel()
	var failed []revisionIntent
	var result revisionSchedule
	outcomes := revisionOutcomes{}
	resolve := func(generation uint64, skipped, submitted int) {
		outcome := outcomes[generation]
		outcome.skipped += skipped
		outcome.submitted += submitted
		outcomes[generation] = outcome
	}
	for len(*q) > 0 && work.Err() == nil {
		intent := (*q)[0]
		*q = (*q)[1:]
		kind, target, err := revisionJob(work, st, cfg, intent)
		switch {
		case errors.Is(err, errRevisionUnreachable):
			result.skipped++
			resolve(intent.generation, 1, 0)
		case err != nil:
			failed = append(failed, intent)
		default:
			if err := store.EnqueuePending(work, st, kind, target, false); err != nil {
				failed = append(failed, intent)
				continue
			}
			result.submitted++
			resolve(intent.generation, 0, 1)
			switch kind {
			case store.JobFetch:
				result.fetch++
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
	for _, intent := range *q {
		outcome := outcomes[intent.generation]
		outcome.pending++
		outcomes[intent.generation] = outcome
	}
	if len(outcomes) == 0 {
		outcomes = nil
	}
	return result, outcomes
}

// errRevisionUnreachable marks a repository that no retry of this pass can
// schedule: the store holds no row for it (discovery owns the first sync) or no
// configured connection still claims it as its own target (retirement owns the
// removal).
var errRevisionUnreachable = errors.New("repository outside revision reconciliation")

// revisionJob picks the queue work for one affected repository. A ref the
// mirror cannot hold yet needs a transfer: fetch that single mirror and let it
// chain the index, whether a code host or a single-repository Git connection
// supplies it. The fetch job is addressed by repository and re-resolves its
// claiming connection when a worker claims it, so a connection repointed after
// submission cannot route the transfer to another checkout. A removal or a
// same-ref rename only needs an index; the indexer reuses a matching
// generation or rebuilds, and the allowlist it resolves from the new snapshot
// drops the removed selectors. Only a transfer needs a configured claim: an
// index run reads the configured allowlist for a repository that discovery
// already created.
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
	if !phebssync.ConnectionClaimsRepo(cfg.Connections, claims, intent.repo) {
		return "", "", errRevisionUnreachable
	}
	return store.JobFetch, intent.repo, nil
}

func retryRevisionSync(ctx context.Context, d *serveDeps) (revisionSchedule, revisionOutcomes) {
	reload := d.snapshots.BeginReload()
	defer reload.End()
	return d.revisionSync.submit(ctx, d.st, reload.Current().Config)
}
