//go:build linux && phebs_p6_full

package p6a

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/sourcegraph/zoekt"
	"github.com/sourcegraph/zoekt/index"
	"github.com/sourcegraph/zoekt/query"
	"golang.org/x/sys/unix"

	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/servicequery"
	"github.com/bmeddeb/phebs/internal/store"
)

type fullMatches struct {
	Files         []search.FileResult
	Scores        []float64
	IDs           []int
	ReceiptDigest string
}

type fullReader struct {
	monoReader
	receipt fullReceipt
	sidecar *monoReader
}

func (r *fullReader) current() bool {
	return r.monoReader.current() && (r.sidecar == nil || r.sidecar.current())
}

// Zoekt reads a .meta overlay relative to the mapped file's Name. Point
// each generation at its own immutable sidecar without relinking, copying,
// or rewriting the old generation's physical file.
type fullShardView struct {
	index.IndexFile
	name string
}

func (v fullShardView) Name() string { return v.name }

func (r *fullReader) bindView(root string, file index.IndexFile, repo *zoekt.Repository, restore bool) (index.IndexFile, error) {
	rc := &r.receipt
	if rc.Tombstone != "" {
		repo.Branches[0].Version = rc.Commit
		repo.FileTombstones = map[string]struct{}{rc.Tombstone: {}}
	}
	want, err := json.Marshal(repo)
	if err != nil {
		return nil, err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(want))
	if restore && rc.Metadata != digest {
		return nil, errIndexGrant
	}
	rc.Metadata = digest
	if rc.Tombstone == "" {
		return file, nil
	}
	view := fullShardView{IndexFile: file, name: filepath.Join(root, digest+".view")}
	m := &monoReader{path: view.name + ".meta"}
	if !restore {
		f, err := os.OpenFile(m.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			_, err = f.Write(want)
			if err = errors.Join(err, f.Close()); err != nil {
				return nil, err
			}
		} else if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	if err := unix.Lstat(m.path, &m.identity); err != nil || m.identity.Mode&unix.S_IFMT != unix.S_IFREG ||
		m.identity.Size != int64(len(want)) || !m.current() {
		return nil, errIndexGrant
	}
	actual, err := os.ReadFile(m.path)
	if err != nil || !bytes.Equal(actual, want) || !m.current() {
		return nil, errIndexGrant
	}
	r.sidecar = m
	return view, nil
}

func (w *fullWorker) openReader(ctx context.Context, rc fullReceipt, restore bool) (*fullReader, error) {
	verify := time.Now()
	r := &fullReader{receipt: rc}
	r.path = filepath.Join(w.root, rc.Digest+".zoekt")
	f, err := os.OpenFile(r.path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if err := unix.Fstat(int(f.Fd()), &r.identity); err != nil || r.identity.Mode&unix.S_IFMT != unix.S_IFREG ||
		r.identity.Size != rc.Bytes || !r.current() {
		_ = f.Close()
		return nil, errIndexGrant
	}
	got, err := fullChecksum(ctx, f, rc.Bytes)
	if err != nil || got != rc.Digest || !r.current() {
		_ = f.Close()
		return nil, errors.Join(errIndexGrant, err)
	}
	file, err := index.NewIndexFile(f)
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			file.Close()
		}
	}()
	repos, md, err := index.ReadMetadata(file)
	opts := rc.options(w.root)
	want := opts.RepositoryDescription
	if err != nil || md == nil || md.IndexFormatVersion != index.IndexFormatVersion || md.IndexFeatureVersion != index.FeatureVersion ||
		len(repos) != 1 || repos[0] == nil || repos[0].Name != want.Name || repos[0].Tombstone ||
		len(repos[0].FileTombstones) != 0 || !maps.Equal(repos[0].Metadata, want.Metadata) ||
		!slices.Equal(repos[0].Branches, want.Branches) || repos[0].IndexOptions != opts.GetHash() || !r.current() {
		return nil, fmt.Errorf("embedded metadata: %w", errors.Join(errIndexGrant, err))
	}
	view, err := r.bindView(w.root, file, repos[0], restore)
	if err != nil {
		return nil, fmt.Errorf("view metadata: %w", err)
	}
	r.receipt.VerifyNanos += time.Since(verify).Nanoseconds()
	ready := time.Now()
	r.shard, err = index.NewSearcher(view)
	if err != nil {
		return nil, err
	}
	list, err := r.shard.List(ctx, &query.Const{Value: true}, nil)
	if err != nil || list == nil || list.Crashes != 0 || len(list.Repos) != 1 || list.Stats.Documents != rc.Count || !r.current() {
		return nil, fmt.Errorf("mapped document count: %w", errors.Join(errIndexGrant, err))
	}
	meta, err := json.Marshal(list.Repos[0].Repository)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(meta)) != r.receipt.Metadata {
		return nil, fmt.Errorf("mapped view: %w", errIndexGrant)
	}
	r.receipt.ReadyNanos = time.Since(ready).Nanoseconds()
	keep = true
	return r, nil
}

// A raw Zoekt reader materializes candidates for one physical 100 MiB
// input. Keep only the best K before converting them to application
// results. Every (repo, path) is unique in this single-HEAD fixture, so
// score then path fully determines the direct boundFileBefore order.
type fullTop struct {
	zoekt.Searcher
	repo, commit string
	limit        int
}

func (s fullTop) Search(ctx context.Context, q query.Q, opts *zoekt.SearchOptions) (*zoekt.SearchResult, error) {
	res, err := s.Searcher.Search(ctx, q, opts)
	if err != nil {
		return nil, err
	}
	if res == nil || res.Crashes != 0 || res.FilesSkipped != 0 || res.ShardsSkipped != 0 {
		return nil, unavailable
	}
	for _, f := range res.Files {
		if f.Repository != s.repo || f.Version != s.commit || f.FileName == "" || math.IsNaN(f.Score) || math.IsInf(f.Score, 0) {
			return nil, unavailable
		}
	}
	slices.SortFunc(res.Files, func(a, b zoekt.FileMatch) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(a.FileName, b.FileName))
	})
	if len(res.Files) > s.limit {
		res.Files = slices.Clone(res.Files[:s.limit])
	}
	return res, ctx.Err()
}

func fullSearchSnapshot(repo, commit string) *indexSnapshot {
	return &indexSnapshot{repo: store.Repo{Name: repo, IndexedCommitHash: commit,
		IndexedRevisions: []store.IndexedRevision{{Selector: "HEAD", Branch: "HEAD", Commit: commit}}}}
}

func fullReceiptDigest(all []fullReceipt) string {
	return monoHash("phebs-full-shard-receipts-v1", all)
}

func (w *fullWorker) query(ctx context.Context, commit, expr string, paths []string, limit int) (fullMatches, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	readers := w.active[commit]
	if len(readers) == 0 || limit < 1 || limit > 500 {
		return fullMatches{}, unavailable
	}
	var filter query.Q
	if len(paths) > 0 {
		var err error
		filter, err = servicequery.PartitionPaths(paths)
		if err != nil || filter == nil {
			return fullMatches{}, search.ErrScopeNotFound
		}
	}
	repo := readers[0].receipt.Repo
	st := fullSearchSnapshot(repo, commit)
	target := Publication{Grant: Grant{Repo: repo}}
	acc := accumulator{limit: limit}
	ack := make([]fullReceipt, 0, len(readers))
	var out fullMatches
	for _, r := range readers {
		if !r.current() {
			return fullMatches{}, errIndexGrant
		}
		top := fullTop{Searcher: r.shard, repo: repo, commit: commit, limit: limit}
		res, scores, err := search.PartitionCandidates(ctx, st, top, expr, search.Options{MaxMatches: limit}, filter)
		if err != nil {
			return fullMatches{}, fmt.Errorf("query shard %d: %w", r.receipt.ID, err)
		}
		if err := acc.accept(Batch{Target: target, Result: *res, Scores: scores}, commit, Query{}); err != nil {
			return fullMatches{}, err
		}
		out.IDs = append(out.IDs, r.receipt.ID)
		ack = append(ack, r.receipt)
	}
	for _, r := range readers {
		if !r.current() {
			return fullMatches{}, errIndexGrant
		}
	}
	for _, f := range acc.files {
		out.Files = append(out.Files, f.file)
		out.Scores = append(out.Scores, f.score)
	}
	if err := ctx.Err(); err != nil {
		return fullMatches{}, err
	}
	out.ReceiptDigest = fullReceiptDigest(ack)
	return out, nil
}
