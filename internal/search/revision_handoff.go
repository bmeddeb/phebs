package search

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/bmeddeb/phebs/internal/focusedindex"
	"github.com/bmeddeb/phebs/internal/store"
)

// Ordinary HEAD queries may finish on the last verified commit while the
// next generation loads. Explicit selectors and service queries never use
// this reader. The pin outlives publication and every query that borrowed it.
type revisionHandoff struct {
	searcher *Searcher
	reader   *ExactGenerationReader
	pin      *focusedindex.SearchGenerationLease
	next     []store.IndexedRevision
	refs     atomic.Int64
	failed   atomic.Bool
	aborted  atomic.Bool
	done     chan struct{}
}

type revisionHandoffs struct {
	mu      sync.Mutex
	present atomic.Bool
	epoch   atomic.Uint64
	active  map[string]*revisionHandoff
	warming sync.WaitGroup
}

// Reuse an already verified static reader when the immutable directory
// names the exact same inodes. The open path verifies the copied fingerprint
// against that directory before exposing it. The original lease owns the
// mappings, while this view checks the immutable paths on each shard read.
// A startup watcher has no transferable descriptors and must be opened cold.
func (c *wholeCache) borrowRevisionReader(name string, controls focusedindex.SearchGenerationControls) (*wholeCacheEntry, *wholeLease) {
	repo, err := c.repo(name)
	if err != nil {
		return nil, nil
	}
	repo.mu.Lock()
	defer repo.mu.Unlock()
	e := repo.entry
	if e == nil || e.retired || repo.pruned || e.searchDigest != controls.Search.Digest || !slices.Equal(e.revisions, controls.Receipt.Revisions) {
		return nil, nil
	}
	original, ok := e.searcher.(*staticFocusedSearcher)
	if !ok {
		return nil, nil
	}
	view := &staticFocusedSearcher{kind: original.kind, name: original.name, shards: slices.Clone(original.shards)}
	for i := range view.shards {
		view.shards[i].path = filepath.Join(controls.Directory, view.shards[i].name)
	}
	e.refs++
	return &wholeCacheEntry{directory: controls.Directory, revisions: e.revisions, searchDigest: e.searchDigest, fingerprint: slices.Clone(e.fingerprint), searcher: view},
		&wholeLease{cache: c, repo: repo, entry: e, repository: name, searcher: e.searcher}
}

// BeginRevisionChange is paired with exactly one completion by the indexer,
// including on failed or superseded builds. Per-mirror serialization protects
// the setup. A subsequent edit waits for the preceding fill outside the
// publication lock. Requests never wait for that fill to search HEAD.
func (s *Searcher) BeginRevisionChange(ctx context.Context, repo store.Repo, next []store.IndexedRevision) (func(bool), error) {
	if s.generationPins == nil {
		return nil, errors.New("revision handoff requires generation pins")
	}
	if err := focusedindex.ValidateRevisions(next); err != nil {
		return nil, err
	}
	h := &s.handoffs
	h.mu.Lock()
	previous := h.active[repo.Name]
	h.mu.Unlock()
	if previous != nil {
		select {
		case <-previous.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	root, err := focusedindex.ReadSearchGenerationRootContext(ctx, s.indexDir, repo.Name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil // Legacy flat publication.
	}
	if err != nil {
		return nil, err
	}
	old := root.Current
	if _, ok := indexedRevision(repo, "HEAD"); !ok || !wholeRepoIdentityMatches(repo, old.Revisions) ||
		len(next) > 8 || slices.Equal(old.Revisions, next) {
		return nil, errors.New("invalid revision handoff identity")
	}
	pin, err := s.generationPins.Acquire(repo.Name, old.GenerationDigest)
	if err != nil {
		return nil, err
	}
	reader, err := openExactGenerationReader(ctx, s.indexDir, repo.Name, old.GenerationDigest, s.whole)
	if err != nil {
		pin.Release()
		return nil, err
	}
	// Prove that the live publication is the one we pinned. Only the
	// immutable directory has the extra generation receipt.
	flat := reader.entry.fingerprint[:len(reader.entry.fingerprint)-1]
	current, err := focusedFingerprintKnownNames(ctx, s.indexDir, flat)
	if err != nil || !equalFocusedFingerprint(flat, current) || !slices.Equal(reader.entry.revisions, old.Revisions) {
		reader.Close()
		pin.Release()
		return nil, errors.New("revision handoff receipt mismatch")
	}
	change := &revisionHandoff{searcher: s, reader: reader, pin: pin, next: slices.Clone(next), done: make(chan struct{})}
	change.refs.Store(1)
	h.mu.Lock()
	if h.active == nil {
		h.active = make(map[string]*revisionHandoff)
	}
	h.active[repo.Name] = change
	h.epoch.Add(1)
	h.present.Store(true)
	h.mu.Unlock()
	return func(committed bool) {
		if !committed {
			change.aborted.Store(true)
			change.finish(repo.Name)
			return
		}
		// Fill the ordinary cache outside publication. It coalesces with explicit
		// rev: queries and keeps its own two-slot admission and shutdown deadline.
		h.warming.Go(func() {
			ctx, cancel := context.WithTimeout(s.whole.closeCtx, WholeGenerationWarmingTimeout)
			defer cancel()
			// A later return to the startup commit may reuse the very same
			// inodes before the directory watcher has caught up. Only serve
			// static readers from the first successful change onwards.
			s.whole.invalidateShared(repo.Name, old.Revisions)
			lease, err := s.whole.acquireIfStale(ctx, s.z, repo.Name, change.next)
			lease.release()
			change.failed.Store(err != nil)
			change.finish(repo.Name)
		})
	}, nil
}

func (h *revisionHandoff) finish(repository string) {
	changes := &h.searcher.handoffs
	changes.mu.Lock()
	delete(changes.active, repository)
	changes.present.Store(len(changes.active) > 0)
	changes.epoch.Add(1)
	close(h.done)
	changes.mu.Unlock()
	h.release()
}

func (h *revisionHandoff) release() {
	if h.refs.Add(-1) == 0 {
		h.reader.Close()
		h.pin.Release()
	}
}

// An epoch change alone might belong to an unrelated repository. Match
// this binding against the handoff or, if it finished, the published pair.
func (s *Searcher) crossedHandoff(ctx context.Context, name string, revisions []store.IndexedRevision) bool {
	s.handoffs.mu.Lock()
	h := s.handoffs.active[name]
	matches := h != nil && slices.Equal(h.reader.entry.revisions, revisions)
	s.handoffs.mu.Unlock()
	if h != nil {
		return matches && !h.failed.Load() && !h.aborted.Load()
	}
	root, err := readHandoffRoot(ctx, s.indexDir, name, focusedindex.ReadSearchGenerationRootContext)
	return err == nil && root.Prior != nil && slices.Equal(root.Prior.Revisions, revisions) &&
		!slices.Equal(root.Current.Revisions, revisions)
}

// Publication renames the mutable root once while the handoff is active.
// If the rename overtakes a read, discard it and validate the replacement
// from scratch. Never retry an in-place mutation or an immutable member.
func readHandoffRoot(ctx context.Context, dir, name string,
	read func(context.Context, string, string) (focusedindex.SearchGenerationRoot, error),
) (focusedindex.SearchGenerationRoot, error) {
	root, err := read(ctx, dir, name)
	if errors.Is(err, focusedindex.ErrControlFileReplaced) && ctx.Err() == nil {
		return read(ctx, dir, name)
	}
	return root, err
}

func (s *Searcher) acquireHandoff(ctx context.Context, repo store.Repo) (*wholeLease, error) {
	s.handoffs.mu.Lock()
	h := s.handoffs.active[repo.Name]
	if h != nil {
		h.refs.Add(1)
	}
	s.handoffs.mu.Unlock()
	if h == nil {
		return nil, nil
	}
	if !h.current(ctx, repo, true, false) {
		h.release()
		return nil, fmt.Errorf("%w: revision handoff for %q", ErrWholeGenerationChanged, repo.Name)
	}
	entry := h.reader.entry
	return &wholeLease{handoff: h, entry: entry, repository: repo.Name, searcher: entry.searcher}, nil
}

// Only the exact previous generation may bridge the local marker. The row
// can lag the new root until the indexer's store commit, never past marker
// removal. An unrelated publication, deletion or change of posture refuses.
func (h *revisionHandoff) current(ctx context.Context, repo store.Repo, full, reauthorize bool) bool {
	s := h.searcher
	prior := h.reader.entry
	old := wholeRepoIdentityMatches(repo, prior.revisions)
	if h.failed.Load() || (!old && !wholeRepoIdentityMatches(repo, h.next)) {
		return false
	}
	if _, ok := indexedRevision(repo, "HEAD"); !ok {
		return false
	}
	root, err := readHandoffRoot(ctx, s.indexDir, repo.Name, focusedindex.ReadSearchGenerationRootContext)
	if err != nil {
		return false
	}
	publishing := focusedindex.IsPublishing(s.indexDir, repo.Name)
	if publishing && !focusedindex.PublicationMarkerOwnedByCurrentProcess(s.indexDir, repo.Name) {
		// The marker can disappear between lstat and the ownership read.
		if focusedindex.IsPublishing(s.indexDir, repo.Name) {
			return false
		}
		publishing = false
	}
	if h.aborted.Load() && (publishing || !old || root.Current.GenerationDigest != prior.searchDigest) {
		return false
	}
	if root.Current.GenerationDigest == prior.searchDigest {
		if !old || !slices.Equal(root.Current.Revisions, prior.revisions) {
			return false
		}
	} else if root.Prior == nil || root.Prior.GenerationDigest != prior.searchDigest ||
		!slices.Equal(root.Prior.Revisions, prior.revisions) || !slices.Equal(root.Current.Revisions, h.next) {
		return false
	} else if old && !publishing {
		// The repository scan may have preceded the commit. Confirm the new
		// durable row before accepting a query across marker removal.
		fresh, err := s.st.GetRepo(ctx, repo.Name)
		if err != nil || fresh == nil || fresh.Name != repo.Name || !wholeRepoIdentityMatches(*fresh, h.next) ||
			fresh.IndexedCommitHash != h.next[0].Commit {
			return false
		}
		repo = *fresh
		reauthorize = true
	}
	if reauthorize && s.Visible != nil {
		if allow := s.Visible(ctx); allow != nil && !allow(repo) {
			return false
		}
	}
	if full {
		return exactGenerationReaderFence(ctx, prior) == nil
	}
	got, err := focusedFingerprintKnownNames(ctx, prior.directory, prior.fingerprint[:1])
	return err == nil && equalFocusedFingerprint(prior.fingerprint[:1], got)
}
