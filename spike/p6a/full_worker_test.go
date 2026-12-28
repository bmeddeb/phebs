//go:build linux && phebs_p6_full

package p6a

import (
	"cmp"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sourcegraph/zoekt"
	"github.com/sourcegraph/zoekt/index"

	"github.com/bmeddeb/phebs/internal/gitobj"
)

// A receipt identifies both the physical shard and its logical view.
// Input and BuiltAt never change, including after a one-path delta.
type fullReceipt struct {
	ID, Bucket, Count                                  int
	Repo, Policy, Input, BuiltAt, Digest               string
	Commit, Metadata, Tombstone                        string
	Bytes, Reused, BuildNanos, VerifyNanos, ReadyNanos int64
}

type fullWorker struct {
	root   string
	write  sync.Mutex   // one builder per worker, no lock on the query path
	mu     sync.RWMutex // a query holds its read pin until the last shard answers
	active map[string][]*fullReader
}

func newFullWorker(root string) (*fullWorker, error) {
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	s, err := os.Lstat(root)
	if err != nil || !s.IsDir() || s.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("expected private full worker directory %q", root)
	}
	return &fullWorker{root: root, active: make(map[string][]*fullReader)}, nil
}

func (r fullReceipt) options(dir string) index.Options {
	opts := index.Options{
		RepositoryDescription: zoekt.Repository{
			Name:     r.Repo,
			Branches: []zoekt.RepositoryBranch{{Name: "HEAD", Version: r.BuiltAt}},
			Metadata: map[string]string{
				"phebs.policy": r.Policy, "phebs.input": r.Input,
				"phebs.id": strconv.Itoa(r.ID), "phebs.bucket": strconv.Itoa(r.Bucket), "phebs.count": strconv.Itoa(r.Count),
			},
		},
		IndexDir: dir, ShardPrefixOverride: "bucket",
		SizeMax: fullMaxFile, ShardMax: fullShardLimit, TrigramMax: 20000, Parallelism: 1,
	}
	opts.SetDefaults()
	return opts
}

func fullHex(s string) bool {
	if len(s) != 2*sha256.Size {
		return false
	}
	b, err := hex.DecodeString(s)
	return err == nil && hex.EncodeToString(b) == s
}

// Hash through the descriptor which will be passed to Zoekt. Limit each
// read so a cancelled generation doesn't have to finish a whole shard.
func fullChecksum(ctx context.Context, f *os.File, n int64) (string, error) {
	if n <= 0 || n > 1<<30 {
		return "", fmt.Errorf("invalid physical shard length %d", n)
	}
	h := sha256.New()
	buf := make([]byte, 256<<10)
	for n > 0 {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		k, err := io.ReadFull(f, buf[:min(n, int64(len(buf)))])
		if err != nil {
			return "", err
		}
		h.Write(buf[:k])
		n -= int64(k)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (w *fullWorker) build(ctx context.Context, in fullShard, file, repo, commit string) (fullReceipt, error) {
	w.write.Lock()
	defer w.write.Unlock()
	if w.active == nil || repo == "" || !gitobj.IsObjectID(commit) || commit != in.Commit || in.Policy != fullSourcePolicy || !fullHex(in.Digest) {
		return fullReceipt{}, errIndexGrant
	}
	r := fullReceipt{ID: in.ID, Bucket: in.Bucket, Count: in.Count, Repo: repo, Policy: in.Policy, Input: in.Digest, BuiltAt: commit, Commit: commit}
	f, err := os.Open(file)
	if err != nil {
		return fullReceipt{}, err
	}
	defer f.Close()
	stage, err := os.MkdirTemp(w.root, "build-")
	if err != nil {
		return fullReceipt{}, err
	}
	defer os.RemoveAll(stage)
	start := time.Now()
	b, err := index.NewBuilder(r.options(stage))
	if err != nil {
		return fullReceipt{}, err
	}
	if err := readFullShard(ctx, f, in, b.Add); err != nil {
		return fullReceipt{}, err
	}
	if err := b.Finish(); err != nil {
		return fullReceipt{}, err
	}
	r.BuildNanos = time.Since(start).Nanoseconds()
	verify := time.Now()
	entries, err := os.ReadDir(stage)
	if err != nil || len(entries) != 1 || entries[0].Name() != monoShardName() || !entries[0].Type().IsRegular() {
		return fullReceipt{}, fmt.Errorf("input %d did not build exactly one direct shard", in.ID)
	}
	info, err := entries[0].Info()
	if err != nil {
		return fullReceipt{}, err
	}
	r.Bytes = info.Size()
	name := filepath.Join(stage, monoShardName())
	data, err := os.Open(name)
	if err != nil {
		return fullReceipt{}, err
	}
	defer data.Close()
	r.Digest, err = fullChecksum(ctx, data, r.Bytes)
	if err != nil {
		return fullReceipt{}, err
	}
	// Link rather than replace. Removing the staging name restores nlink=1
	// before prepare can inspect the new file.
	if err := os.Link(name, filepath.Join(w.root, r.Digest+".zoekt")); err != nil {
		return fullReceipt{}, err
	}
	r.VerifyNanos = time.Since(verify).Nanoseconds()
	return r, nil
}

// The three commits in this experiment edit the same path. As in the
// direct delta builder, tombstone the path on every older shard, then add
// exactly one new shard containing the replacement on the affected owner.
func (w *fullWorker) prepare(ctx context.Context, repo, commit, previous, changed string, fresh []fullReceipt) ([]fullReceipt, error) {
	w.write.Lock()
	defer w.write.Unlock()
	if previous == "" {
		if changed != "" || commit != fullHistory[0].commit {
			return nil, errIndexGrant
		}
	} else if changed != fullChangedPath || len(fresh) > 1 ||
		!(previous == fullHistory[0].commit && commit == fullHistory[1].commit ||
			previous == fullHistory[1].commit && commit == fullHistory[2].commit) {
		return nil, errIndexGrant
	}
	all := slices.Clone(fresh)
	for _, r := range all {
		if r.BuiltAt != commit || r.Tombstone != "" || r.Reused != 0 || r.Metadata != "" || (previous != "" && (r.Count != 1 || r.Bucket != 0)) {
			return nil, errIndexGrant
		}
	}
	if previous != "" {
		// The verified source always puts the changed path in cold page 0.
		if len(w.active[previous]) == 0 || (w.active[previous][0].receipt.ID == 0) != (len(fresh) == 1) {
			return nil, errIndexGrant
		}
		for _, reader := range w.active[previous] {
			if !reader.current() {
				return nil, errIndexGrant
			}
			r := reader.receipt
			r.Commit, r.Tombstone, r.Metadata = commit, changed, ""
			r.Reused, r.BuildNanos, r.VerifyNanos, r.ReadyNanos = r.Bytes, 0, 0, 0
			all = append(all, r)
		}
	}
	return w.install(ctx, repo, commit, all, false)
}

func (w *fullWorker) restore(ctx context.Context, repo, commit string, all []fullReceipt) error {
	w.write.Lock()
	defer w.write.Unlock()
	_, err := w.install(ctx, repo, commit, slices.Clone(all), true)
	return err
}

func closeFullReaders(readers []*fullReader) {
	for _, r := range readers {
		r.shard.Close()
	}
}

// Build up the entire new snapshot away from the read lock. Failed
// admissions release only their own mappings and leave old readers live.
func (w *fullWorker) install(ctx context.Context, repo, commit string, all []fullReceipt, restore bool) ([]fullReceipt, error) {
	if w.active == nil || w.active[commit] != nil || repo == "" || !gitobj.IsObjectID(commit) || len(all) == 0 || len(all) > fullMaxShards {
		return nil, errIndexGrant
	}
	slices.SortFunc(all, func(a, b fullReceipt) int { return cmp.Compare(a.ID, b.ID) })
	var next []*fullReader
	defer func() { closeFullReaders(next) }()
	for i, r := range all {
		if r.ID < 0 || r.ID >= fullMaxShards || i > 0 && r.ID == all[i-1].ID || r.Bucket < 0 || r.Bucket >= 4 || r.Count <= 0 || r.Count > fullMaxDocs ||
			r.Repo != repo || r.Policy != fullSourcePolicy || r.Commit != commit || !gitobj.IsObjectID(r.BuiltAt) ||
			!fullHex(r.Input) || !fullHex(r.Digest) || restore && !fullHex(r.Metadata) ||
			r.Tombstone == "" && (r.BuiltAt != commit || r.Reused != 0) ||
			r.Tombstone != "" && (r.BuiltAt == commit || r.Tombstone != fullChangedPath || r.Reused != r.Bytes) {
			return nil, fmt.Errorf("invalid receipt for shard %d: %w", r.ID, errIndexGrant)
		}
		reader, err := w.openReader(ctx, r, restore)
		if err != nil {
			return nil, fmt.Errorf("admitting shard %d: %w", r.ID, err)
		}
		if restore {
			// A rejoin acknowledges the original checkpoint, including
			// its build timings, after re-verifying all its bytes.
			reader.receipt = r
		}
		next = append(next, reader)
		all[i] = reader.receipt
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, r := range next {
		if !r.current() {
			return nil, errIndexGrant
		}
	}
	w.active[commit] = next
	next = nil
	return all, nil
}

func (w *fullWorker) retire(commit string) error {
	w.write.Lock()
	defer w.write.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	closeFullReaders(w.active[commit])
	delete(w.active, commit)
	return nil
}

func (w *fullWorker) close() error {
	w.write.Lock()
	defer w.write.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, rs := range w.active {
		closeFullReaders(rs)
	}
	w.active = nil
	return nil
}

// Exercise the reader handoff without requiring the full repository. Use
// the real page codec, shard builder, metadata overlays and mapped reader.
func TestFullWorkerSnapshots(t *testing.T) {
	ctx := t.Context()
	root := filepath.Join(t.TempDir(), "shards")
	const repo = "fixture"
	w, err := newFullWorker(root)
	must(t, err)
	defer func() { must(t, w.close()) }()
	var previous, changed string
	var all []fullReceipt
	for epoch, rev := range fullHistory {
		p := &fullPlan{Policy: fullSourcePolicy, Commit: rev.commit, Epoch: epoch, Cold: make([]fullShard, fullColdPages)}
		var page fullPage
		page.start(p)
		add := func(path, term string) {
			body := []byte("package fixture\n// " + term + " SharedNeedle\n")
			body = append(body, strings.Repeat(" ", 4608-len(body))...)
			oid := fmt.Sprintf("%x", sha1.Sum(append([]byte("blob 4608\x00"), body...)))
			must(t, page.add(path, oid, fullObject{content: body, indexed: len(body)}))
		}
		if epoch == 0 {
			for i := range 501 {
				add(fmt.Sprintf("others/%03d.txt", i), "Unchanged")
			}
		}
		term := "OldNeedle"
		if epoch == 1 {
			term = "NewNeedle"
		}
		add(fullChangedPath, term)
		must(t, page.flush(t.TempDir(), p))
		s := p.Shards[0]
		r, err := w.build(ctx, s, s.Path, repo, rev.commit)
		must(t, err)
		if epoch > 0 {
			if _, err := w.prepare(ctx, repo, rev.commit, previous, changed, nil); err == nil {
				t.Fatal("accepted a missing delta")
			}
		}
		all, err = w.prepare(ctx, repo, rev.commit, previous, changed, []fullReceipt{r})
		must(t, err)
		m, err := w.query(ctx, rev.commit, term, []string{fullChangedPath}, 2)
		must(t, err)
		if len(all) != epoch+1 || len(m.IDs) != len(all) || m.ReceiptDigest != fullReceiptDigest(all) || len(m.Files) != 1 || m.Files[0].Ref != rev.commit || m.Files[0].Path != fullChangedPath {
			t.Fatalf("unexpected epoch %d matches: %+v", epoch, m)
		}
		m, err = w.query(ctx, rev.commit, "SharedNeedle", nil, 3)
		must(t, err)
		if len(m.Files) != 3 || len(m.Scores) != 3 || len(m.IDs) != len(all) {
			t.Fatal("incomplete capped fan-in")
		}
		if previous != "" {
			if all[0].Reused != all[0].Bytes || all[0].Tombstone != changed || all[0].BuildNanos != 0 {
				t.Fatal("cold shard not reused")
			}
			m, err = w.query(ctx, previous, "SharedNeedle", []string{fullChangedPath}, 2)
			must(t, err)
			if len(m.Files) != 1 || m.Files[0].Ref != previous {
				t.Fatal("lost previous generation during handoff")
			}
			must(t, w.retire(previous))
			if _, err = w.query(ctx, previous, "SharedNeedle", nil, 2); err == nil {
				t.Fatal("retired generation still served")
			}
		}
		previous, changed = rev.commit, fullChangedPath
	}
	must(t, w.close())
	w, err = newFullWorker(root)
	must(t, err)
	bad := slices.Clone(all)
	bad[0].Metadata = bad[1].Metadata
	if err := w.restore(ctx, repo, previous, bad); err == nil {
		t.Fatal("restored with a substituted metadata digest")
	}
	must(t, w.restore(ctx, repo, previous, all))
	m, err := w.query(ctx, previous, "NewNeedle", nil, 2)
	must(t, err)
	if len(m.Files) != 0 || len(m.IDs) != 3 || m.ReceiptDigest != fullReceiptDigest(all) {
		t.Fatal("stale delta or changed checkpoint receipts after restore")
	}
	must(t, os.Remove(filepath.Join(root, all[0].Metadata+".view.meta")))
	if m, err = w.query(ctx, previous, "SharedNeedle", nil, 2); err == nil || len(m.Files) != 0 || len(m.IDs) != 0 {
		t.Fatal("published a partial result after sidecar loss")
	}
}
