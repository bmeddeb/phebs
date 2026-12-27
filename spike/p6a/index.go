package p6a

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/focusedindex"
	"github.com/bmeddeb/phebs/internal/indexer"
	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/store"
	reposync "github.com/bmeddeb/phebs/internal/sync"
)

// Worker retains each grant in its own directory. Readers never observe a
// different grant's build, and a delayed Drop cannot remove a successor.
type Worker struct {
	id, root, binary string
	origins          map[string]string
	builder          chan struct{}
	lock             *os.File
	draining         sync.WaitGroup
	profile          func(Grant, time.Duration, time.Duration) // whole-repo index and verification, set before serving

	mu       sync.Mutex
	attempts map[Grant]*indexAttempt // nil entry fences a retired attempt
	epoch    map[string]uint64
}

var _ Peer = (*Worker)(nil)

const maxWorkerGrants = 4096 // Includes replay tombstones in this bounded experiment.

var errIndexGrant = errors.New("invalid or retired index grant")

type indexAttempt struct {
	identity    [32]byte
	cancel      context.CancelFunc
	active      sync.WaitGroup
	dir         string
	reader      *search.Searcher
	mono        *monoReader
	publication Publication
}

func NewWorker(id, root, binary string, origins map[string]string) (*Worker, error) {
	if !validID(id, 64) || !filepath.IsAbs(root) || !filepath.IsAbs(binary) {
		return nil, errors.New("expected worker ID, absolute root and index binary")
	}
	if len(origins) > rpcTargetLimit {
		return nil, errors.New("too many worker origins")
	}
	for repo, origin := range origins {
		u, err := url.Parse(origin)
		if reposync.ValidateRepoName(repo) != nil || len(repo) > 256 || err != nil || u.Scheme != "file" ||
			u.Host != "" || !filepath.IsAbs(u.Path) || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, errors.New("worker requires a configured local file origin")
		}
	}
	root = filepath.Join(root, "p6a-indexes")
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(root, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	w := &Worker{
		id: id, root: root, binary: binary, lock: lock,
		origins: maps.Clone(origins), builder: make(chan struct{}, 1),
		attempts: make(map[Grant]*indexAttempt), epoch: make(map[string]uint64),
	}
	if err := w.claimRoot(); err != nil {
		_ = lock.Close()
		return nil, err
	}
	return w, nil
}

// Take the directory lock before touching derived data that survived a
// killed worker. Only reap marked attempts owned by the same worker.
// Unknown files, symlinks and other workers' directories are left alone.
func (w *Worker) claimRoot() error {
	if err := syscall.Flock(int(w.lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	info, err := w.lock.Stat()
	if err != nil || info.Mode().Perm()&0077 != 0 {
		return errors.New("worker requires a private index root")
	}
	entries, err := w.lock.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "index-") {
			continue
		}
		dir := filepath.Join(w.root, entry.Name())
		path := filepath.Join(dir, ".p6a-owner")
		marker, err := os.Lstat(path)
		if err != nil || !marker.Mode().IsRegular() || marker.Size() != int64(len(w.id)) {
			continue
		}
		if id, err := os.ReadFile(path); err == nil && string(id) == w.id {
			if err := os.RemoveAll(dir); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *Worker) Ping(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.attempts == nil {
		return errIndexGrant
	}
	return ctx.Err()
}

func (w *Worker) permits(g Grant) bool {
	return g.Owner == w.id && validID(g.Lease, 64) && validID(g.Incarnation, 128) && g.Epoch > 0 && (w.origins[g.Repo] != "" || isMonoKey(g.Repo))
}

// The experiment has one builder per worker, including during recovery.
// Contention for this slot never blocks the reader of an earlier grant.
func (w *Worker) Build(ctx context.Context, r BuildRequest) (Publication, error) {
	g, s := r.Grant, r.Source
	if !w.permits(g) || !validBuildTarget(r) || s.Head == "" || len(s.Refs) != len(s.Commits) {
		return Publication{}, errIndexGrant
	}
	if len(s.Refs) > 0 {
		if err := config.ValidateRevisionMappings(s.Repo, s.Refs); err != nil {
			return Publication{}, err
		}
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return Publication{}, err
	}
	identity := sha256.Sum256(raw)
	select {
	case w.builder <- struct{}{}:
		defer func() { <-w.builder }()
	case <-ctx.Done():
		return Publication{}, ctx.Err()
	}

	w.mu.Lock()
	if err := ctx.Err(); err != nil {
		w.mu.Unlock()
		return Publication{}, err
	}
	if w.attempts == nil || g.Epoch < w.epoch[g.Repo] {
		w.mu.Unlock()
		return Publication{}, errIndexGrant
	}
	if a, seen := w.attempts[g]; seen {
		w.mu.Unlock()
		if a == nil || a.identity != identity || (a.mono != nil && !a.mono.current()) {
			return Publication{}, errIndexGrant
		}
		return a.receipt(), nil
	}
	// Tombstones prevent delayed RPCs resurrecting deleted grants. The
	// bounded comparison starts a fresh worker before exhausting this cap.
	if len(w.attempts) >= maxWorkerGrants {
		w.mu.Unlock()
		return Publication{}, errIndexGrant
	}
	var prior *indexAttempt
	if p := r.Previous; p != nil {
		prior = w.attempts[p.Grant]
		expected := g
		expected.Lease = p.Grant.Lease
		if expected != p.Grant || !prior.matches(*p) {
			w.mu.Unlock()
			return Publication{}, errIndexGrant
		}
		prior.active.Add(1)
		defer prior.active.Done()
	}
	// A coordinator restart cannot remember the old worker leases.
	// Reap only superseded attempts for this repository. Within one epoch
	// the old reader stays valid until its explicit retirement.
	var retired []*indexAttempt
	live := 0
	for key, previous := range w.attempts {
		if key.Repo != g.Repo || previous == nil {
			continue
		}
		if key.Epoch < g.Epoch {
			retired = append(retired, previous)
			w.attempts[key] = nil
		} else {
			live++
		}
	}
	if live >= 2 {
		w.mu.Unlock()
		return Publication{}, errIndexGrant
	}
	buildCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	a := &indexAttempt{identity: identity, cancel: cancel}
	a.active.Add(1)
	defer a.active.Done()
	w.attempts[g], w.epoch[g.Repo] = a, g.Epoch
	w.mu.Unlock()

	for _, old := range retired {
		old.active.Wait()
		err = errors.Join(err, old.cleanup())
	}
	var p Publication
	if err == nil {
		p, err = w.buildIndex(buildCtx, a, prior, r)
	}
	w.mu.Lock()
	if w.attempts[g] != a {
		w.mu.Unlock()
		// Drop or Close took responsibility for draining and cleanup.
		return Publication{}, errIndexGrant
	}
	if prior != nil && w.attempts[prior.publication.Grant] != prior {
		err = errIndexGrant
	}
	if err == nil {
		err = buildCtx.Err()
	}
	if err != nil {
		w.attempts[g] = nil
		w.draining.Add(1)
		defer w.draining.Done()
		w.mu.Unlock()
		return Publication{}, errors.Join(err, a.cleanup())
	}
	a.publication = p
	w.mu.Unlock()
	return a.receipt(), nil
}

func (a *indexAttempt) receipt() Publication {
	p := a.publication
	p.Revisions = slices.Clone(p.Revisions)
	p.Partition = p.Partition.clone()
	return p
}

func (w *Worker) buildIndex(ctx context.Context, a, prior *indexAttempt, r BuildRequest) (Publication, error) {
	s := r.Source
	dir, err := os.MkdirTemp(w.root, "index-")
	if err != nil {
		return Publication{}, err
	}
	a.dir = dir
	if err := os.WriteFile(filepath.Join(dir, ".p6a-owner"), []byte(w.id), 0600); err != nil {
		return Publication{}, err
	}
	if r.Partition != nil {
		return a.buildMono(ctx, r.Grant, *r.Partition)
	}
	if err := indexer.VerifyBinaryPin(w.binary); err != nil {
		return Publication{}, err
	}
	mirror, err := reposync.SafeRepoDir(dir, s.Repo)
	if err != nil {
		return Publication{}, err
	}
	if err := reposync.Mirror(ctx, w.origins[s.Repo], mirror); err != nil {
		return Publication{}, err
	}
	head, err := reposync.Head(ctx, mirror)
	if err != nil || head != s.Head {
		return Publication{}, errIndexGrant
	}
	for selector, ref := range s.Refs {
		commit, err := reposync.ResolveCommit(ctx, mirror, ref)
		if err != nil || commit != s.Commits[selector] {
			return Publication{}, errIndexGrant
		}
	}
	st := &indexSnapshot{repo: store.Repo{
		Name: s.Repo, IsFork: s.IsFork, IsArchived: s.IsArchived, IsPublic: s.IsPublic,
	}}
	indexDir := filepath.Join(dir, "index")
	p := Publication{Grant: r.Grant, Head: s.Head, IsFork: s.IsFork, IsArchived: s.IsArchived, IsPublic: s.IsPublic}
	var seeds map[string]os.FileInfo
	if prior != nil {
		seeds, p.CopiedBytes, err = prior.seed(ctx, indexDir)
		if err != nil {
			return Publication{}, err
		}
		st.repo.IndexedRevisions = slices.Clone(prior.publication.Revisions)
		st.repo.IndexedCommitHash = prior.publication.Head
	}
	cfg := config.Config{Revisions: config.RevisionAllowlist{s.Repo: s.Refs}}
	ix := indexer.Indexer{DataDir: dir, Bin: w.binary, Store: st, Snapshots: config.NewSnapshots(&cfg)}
	start := time.Now()
	if err := ix.Index(ctx, st.repo, false); err != nil {
		return Publication{}, err
	}
	verify := time.Now()
	revs := st.repo.IndexedRevisions
	if len(revs) != 1+len(s.Refs) || revs[0].Commit != s.Head {
		return Publication{}, errIndexGrant
	}
	for _, rev := range revs[1:] {
		if rev.Commit != s.Commits[rev.Selector] {
			return Publication{}, errIndexGrant
		}
	}
	manifest, _, err := focusedindex.ReadRepositorySearchGenerationContext(ctx, indexDir, s.Repo, revs)
	if err != nil {
		return Publication{}, err
	}
	st.searchDigest = manifest.Digest
	if err := st.ingest(ctx, dir, filepath.Join(dir, "catalog.json"), s.Catalog); err != nil {
		return Publication{}, err
	}
	a.reader, err = search.OpenWithGenerationPins(indexDir, st, &focusedindex.SearchGenerationPins{})
	if err != nil {
		return Publication{}, err
	}
	// Acquire the reader before advertising the build. This goes through
	// the same full shard validation and identity checks as a real query.
	if _, err := a.reader.Search(ctx, "file:^$", search.Options{MaxMatches: 1}); err != nil {
		return Publication{}, err
	}
	p.Revisions, p.Digest = revs, manifest.Digest
	for _, member := range manifest.PhysicalRoot.Members {
		info, err := os.Lstat(filepath.Join(indexDir, member.Name))
		if err != nil {
			return Publication{}, err
		}
		if prev := seeds[member.ContentDigest]; prev == nil || !os.SameFile(prev, info) {
			p.Bytes += member.ContentBytes
		}
	}
	if w.profile != nil {
		w.profile(r.Grant, verify.Sub(start), time.Since(verify))
	}
	return p, nil
}

func (w *Worker) Search(ctx context.Context, q Query, emit func(Batch) error) error {
	if len(q.Targets) == 0 || len(q.Targets) > rpcTargetLimit || emit == nil {
		return errIndexGrant
	}
	for _, target := range q.Targets {
		if err := ctx.Err(); err != nil {
			return err
		}
		batch, err := w.readTarget(ctx, target, q)
		if err != nil {
			return err
		}
		if err := emit(batch); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (a *indexAttempt) matches(p Publication) bool {
	if a == nil || p.Digest == "" {
		return false
	}
	v := a.publication
	return v.Grant == p.Grant && v.Head == p.Head && v.Bytes == p.Bytes && v.CopiedBytes == p.CopiedBytes &&
		p.flags(v.IsFork, v.IsArchived, v.IsPublic) &&
		v.Digest == p.Digest && slices.Equal(v.Revisions, p.Revisions) && reflect.DeepEqual(v.Partition, p.Partition)
}

func (w *Worker) readTarget(ctx context.Context, p Publication, q Query) (Batch, error) {
	w.mu.Lock()
	a := w.attempts[p.Grant]
	if !a.matches(p) || p.Grant.Epoch != w.epoch[p.Grant.Repo] {
		w.mu.Unlock()
		return Batch{}, errIndexGrant
	}
	a.active.Add(1)
	w.mu.Unlock()
	defer a.active.Done()
	if a.mono != nil {
		batch, err := a.mono.search(ctx, q, p)
		if err != nil {
			return Batch{}, err
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.attempts[p.Grant] != a || w.epoch[p.Grant.Repo] != p.Grant.Epoch {
			return Batch{}, errIndexGrant
		}
		batch.Target = a.receipt()
		return batch, ctx.Err()
	}
	var result *search.Result
	var scores []float64
	var err error
	switch q.Scope.Kind {
	case "", search.ScopeAllCode:
		result, scores, err = a.reader.SearchRanked(ctx, q.Expression, q.Options)
	case search.ScopeService:
		if len(q.Targets) != 1 || q.Scope.Repository != p.Grant.Repo {
			return Batch{}, search.ErrScopeNotFound
		}
		result, err = a.reader.SearchScoped(ctx, q.Scope, q.Expression, q.Options)
	default:
		return Batch{}, search.ErrInvalidScopeSelector
	}
	if err != nil {
		return Batch{}, err
	}
	root, err := focusedindex.ReadSearchGenerationRootContext(ctx, filepath.Join(a.dir, "index"), p.Grant.Repo)
	if err != nil || root.Current.GenerationDigest != p.Digest {
		return Batch{}, errIndexGrant
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.attempts[p.Grant] != a || w.epoch[p.Grant.Repo] != p.Grant.Epoch {
		return Batch{}, errIndexGrant
	}
	return Batch{Target: a.receipt(), Result: *result, Scores: scores}, ctx.Err()
}

func (a *indexAttempt) cleanup() error {
	if a.mono != nil {
		a.mono.shard.Close()
	}
	if a.reader != nil {
		a.reader.Close()
	}
	if a.dir == "" {
		return nil
	}
	return os.RemoveAll(a.dir)
}

func (w *Worker) Drop(ctx context.Context, g Grant) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	w.mu.Lock()
	a, known := w.attempts[g]
	if w.attempts == nil || !w.permits(g) || (!known && len(w.attempts) >= maxWorkerGrants) {
		w.mu.Unlock()
		return errIndexGrant
	}
	w.attempts[g] = nil
	w.draining.Add(1)
	defer w.draining.Done()
	w.mu.Unlock()
	if a == nil {
		return nil
	}
	a.cancel()
	a.active.Wait()
	return a.cleanup()
}

func (w *Worker) Close() error {
	w.mu.Lock()
	attempts := w.attempts
	w.attempts = nil
	w.mu.Unlock()
	if attempts == nil {
		return nil
	}
	// A delta build may pin another attempt, including one draining in
	// Drop. Signal all builders before waiting for any one of their pins.
	for _, a := range attempts {
		if a != nil {
			a.cancel()
		}
	}
	w.draining.Wait()
	var err error
	for _, a := range attempts {
		if a != nil {
			a.active.Wait()
			err = errors.Join(err, a.cleanup())
		}
	}
	return errors.Join(err, w.lock.Close())
}
