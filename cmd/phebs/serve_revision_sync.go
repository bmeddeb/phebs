package main

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
	phebssync "github.com/bmeddeb/phebs/internal/sync"
)

// Keep only repositories whose reload intent has not reached the durable
// queue. Reload rejects every restart-bound edit, so an accepted file keeps
// the intent across failed submissions and the signal loop retries it on the
// connection timer. The indexer resolves selectors from its own snapshot.
type revisionSyncQueue []revisionIntent

// revisionIntent retains only refs selected continuously since the first
// unsubmitted edit. A removed ref can move unnoticed before it is restored.
type revisionIntent struct {
	repo         string
	retainedRefs []string
	generation   uint64
}

// revisionSchedule counts one bounded submission pass for the reload log. No
// repository is dropped silently: skipped ones are outside this reload's reach
// (no live repository row or no compatible claim for a fetch) and belong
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

// merge keeps one pending intent per repository across accepted reloads.
func (q *revisionSyncQueue) merge(changes []config.RevisionChange, active *config.Config, generation uint64) {
	if len(changes) == 0 {
		return
	}
	queued := make(map[string]int, len(*q)+len(changes))
	for i, intent := range *q {
		queued[intent.repo] = i
	}
	for _, change := range changes {
		refs := slices.Collect(maps.Values(active.Revisions[change.Repo]))
		if i, ok := queued[change.Repo]; ok {
			intent := &(*q)[i]
			intent.retainedRefs = slices.DeleteFunc(intent.retainedRefs, func(ref string) bool {
				return !slices.Contains(refs, ref)
			})
			intent.generation = generation
			continue
		}
		queued[change.Repo] = len(*q)
		*q = append(*q, revisionIntent{
			repo:         change.Repo,
			retainedRefs: refs,
			generation:   generation,
		})
	}
}

// Compare the latest desired refs with the baseline on every attempt. A
// pending addition still needs a transfer after a rename, but canceling the
// addition must let the remaining edits reindex from an offline mirror.
func (intent revisionIntent) needsRefFetch(cfg *config.Config) bool {
	for _, ref := range cfg.Revisions[intent.repo] {
		if !slices.Contains(intent.retainedRefs, ref) {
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
		(*q)[0] = revisionIntent{}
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

// errRevisionUnreachable leaves discovery and retirement to reconcile missing
// or retiring rows and transfers without an eligible claimant.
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
	repo, err := st.GetRepo(ctx, intent.repo)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", "", errRevisionUnreachable
		}
		return "", "", err
	}
	// Both workers skip retiring rows and reject a mismatched repository.
	if repo.Deleting || repo.Name != intent.repo {
		return "", "", errRevisionUnreachable
	}
	if !intent.needsRefFetch(cfg) {
		return store.JobIndex, intent.repo, nil
	}
	claims, err := st.GetRepoConnections(ctx, intent.repo)
	if err != nil {
		return "", "", err
	}
	if !phebssync.ConnectionClaimsRepo(cfg.Connections, claims, repo) {
		return "", "", errRevisionUnreachable
	}
	return store.JobFetch, intent.repo, nil
}

func retryRevisionSync(ctx context.Context, d *serveDeps) (revisionSchedule, revisionOutcomes) {
	reload := d.snapshots.BeginReload()
	defer reload.End()
	return d.revisionSync.submit(ctx, d.st, reload.Current().Config)
}
