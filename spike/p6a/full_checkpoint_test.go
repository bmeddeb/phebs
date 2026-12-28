//go:build linux && phebs_p6_full

package p6a

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
)

// Trusted input manifests from the local independent V4 replay. Each root
// binds the source census, ordered cold shards and that epoch's new inputs.
// The middle delta has its own physical receipt even after A returns.
var fullSourceManifests = [...]string{
	"b206b7e15d957d0395193c1d6f8e62ba1241d909504b2ede005a891334038926",
	"04e245e30f9513da0072e6e5944b3f69c4748221a756ae28dc778c3848ed5a91",
	"75e417af96e4d2ec197403c5fbf37eead816078df8458fcdae95b8d5393956e7",
}

type fullCheckpoint struct {
	Plan            *fullPlan
	Receipts        [2][]fullReceipt
	FirstPath, Repo string
}

// The independently retained root digest is required for restore. Pages
// cover contiguous logical IDs and contain no grant or transport credentials.
const (
	fullCheckpointSchema = "phebs-p6-v4-checkpoint-v1"
	fullCheckpointRows   = 16
	fullCheckpointLimit  = 32 << 10
)

type fullCheckpointRoot struct {
	Schema, FirstPath, Repo string
	Plan                    fullPlan // Cold and Shards for epoch zero live in the pages.
	Pages                   []string
}

type fullCheckpointPage struct {
	Start    int
	Cold     []fullShard
	Receipts [2][]fullReceipt
}

func (c *fullCheckpoint) verify() error {
	if c == nil || c.Plan == nil || !c.Plan.valid() || c.Plan.Manifest != fullSourceManifests[c.Plan.Epoch] ||
		!validID(c.Repo, 256) || !validID(c.FirstPath, 4096) || filepath.Clean(c.FirstPath) != c.FirstPath || filepath.Base(c.FirstPath) != "00000.bin" {
		return errors.New("invalid V4 checkpoint source")
	}
	p := c.Plan
	expected := slices.Clone(p.Cold)
	if p.Epoch == 2 {
		expected = append(expected, fullShard{ID: fullColdPages, Bucket: 0, Count: 1, Commit: fullHistory[1].commit,
			Digest: "caa78fd541dab55488ff3ae7153142ce88f2d7c9a20aa1621a13c5c325ad7f1e"})
	}
	if p.Epoch != 0 {
		expected = append(expected, p.Shards[0])
	}
	seen := make(map[string]bool)
	views := make(map[string]bool)
	for owner, rows := range c.Receipts {
		last := -1
		for _, r := range rows {
			if r.ID <= last || r.ID >= len(expected) {
				return errors.New("duplicate, unordered or unexpected V4 receipt")
			}
			last = r.ID
			s := expected[r.ID]
			if r.ID != s.ID || r.Count != s.Count || r.Bucket != s.Bucket || owner != s.Bucket%2 ||
				r.Input != s.Digest || r.BuiltAt != s.Commit || r.Commit != p.Commit || r.Policy != p.Policy || r.Repo != c.Repo ||
				r.Bytes <= 0 || r.Bytes > 1<<30 || !fullHex(r.Digest) || !fullHex(r.Metadata) || seen[r.Digest] || views[r.Metadata] ||
				r.VerifyNanos < 0 || r.ReadyNanos < 0 || r.BuildNanos < 0 {
				return fmt.Errorf("invalid V4 receipt for shard %d", r.ID)
			}
			seen[r.Digest] = true
			views[r.Metadata] = true
			if s.Commit == p.Commit {
				if r.Reused != 0 || r.Tombstone != "" {
					return fmt.Errorf("new V4 shard %d tombstoned or reused", r.ID)
				}
			} else if r.Reused != r.Bytes || r.BuildNanos != 0 || r.Tombstone != fullChangedPath {
				return fmt.Errorf("invalid V4 shard reuse %d", r.ID)
			}
		}
	}
	if len(seen) != len(expected) {
		return errors.New("incomplete V4 shard coverage")
	}
	return nil
}

// A receipt for an older logical ID must name the exact same physical
// artifact on the same worker. Only its logical view and timings can change.
func (c *fullCheckpoint) follows(previous *fullCheckpoint) error {
	if previous == nil {
		if c.Plan.Epoch != 0 {
			return errors.New("missing previous V4 checkpoint")
		}
		return nil
	}
	if err := previous.verify(); err != nil {
		return err
	}
	if c.Plan.Epoch != previous.Plan.Epoch+1 || c.Repo != previous.Repo || c.FirstPath != previous.FirstPath {
		return errors.New("unexpected V4 checkpoint transition")
	}
	for owner, rows := range previous.Receipts {
		for i, old := range rows {
			r := c.Receipts[owner][i]
			if old.ID != r.ID || old.Digest != r.Digest || old.Bytes != r.Bytes || old.Metadata == r.Metadata {
				return fmt.Errorf("unverified V4 reuse for shard %d", old.ID)
			}
		}
	}
	return nil
}

func saveCheckpoint(dir string, c, previous *fullCheckpoint) (string, error) {
	if c == nil || c.Plan == nil {
		return "", errors.New("missing V4 plan")
	}
	if previous == nil && len(c.Plan.Shards) > 0 && c.Plan.Shards[0].Path != "" {
		c.FirstPath = c.Plan.Shards[0].Path
	} else if previous != nil && c.FirstPath == "" {
		c.FirstPath = previous.FirstPath
	}
	if err := c.verify(); err != nil {
		return "", err
	}
	if err := c.follows(previous); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	root := fullCheckpointRoot{Schema: fullCheckpointSchema, FirstPath: c.FirstPath, Repo: c.Repo, Plan: *c.Plan}
	root.Plan.Cold = nil
	if root.Plan.Epoch == 0 {
		root.Plan.Shards = nil
	}
	for start := 0; start < fullColdPages+c.Plan.Epoch; start += fullCheckpointRows {
		end := start + fullCheckpointRows
		page := fullCheckpointPage{Start: start, Cold: c.Plan.Cold[min(start, fullColdPages):min(end, fullColdPages)]}
		for owner, rows := range c.Receipts {
			for _, r := range rows {
				if r.ID >= start && r.ID < end {
					page.Receipts[owner] = append(page.Receipts[owner], r)
				}
			}
		}
		digest, err := writeCheckpointObject(dir, page)
		if err != nil {
			return "", err
		}
		root.Pages = append(root.Pages, digest)
	}
	digest, err := writeCheckpointObject(dir, root)
	if err != nil {
		return "", err
	}
	f, err := os.Open(dir)
	if err != nil {
		return "", err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return "", err
	}
	return digest, nil
}

func loadCheckpoint(dir, root string) (*fullCheckpoint, error) {
	var h fullCheckpointRoot
	if err := readCheckpointObject(dir, root, &h); err != nil {
		return nil, err
	}
	n := fullColdPages + h.Plan.Epoch
	if h.Schema != fullCheckpointSchema || h.Plan.Epoch < 0 || h.Plan.Epoch >= len(fullHistory) ||
		h.Plan.Cold != nil || (h.Plan.Epoch == 0 && h.Plan.Shards != nil) ||
		len(h.Pages) != (n+fullCheckpointRows-1)/fullCheckpointRows {
		return nil, errors.New("invalid V4 checkpoint root")
	}
	c := &fullCheckpoint{Plan: &h.Plan, Repo: h.Repo, FirstPath: h.FirstPath}
	for i, digest := range h.Pages {
		var page fullCheckpointPage
		if err := readCheckpointObject(dir, digest, &page); err != nil {
			return nil, err
		}
		start := i * fullCheckpointRows
		end := min(n, start+fullCheckpointRows)
		if page.Start != start || len(page.Cold) != max(0, min(end, fullColdPages)-start) ||
			len(page.Receipts[0])+len(page.Receipts[1]) != end-start {
			return nil, errors.New("invalid V4 checkpoint page bounds")
		}
		c.Plan.Cold = append(c.Plan.Cold, page.Cold...)
		for owner, rows := range page.Receipts {
			for _, r := range rows {
				if r.ID < start || r.ID >= end {
					return nil, errors.New("misplaced V4 checkpoint receipt")
				}
			}
			c.Receipts[owner] = append(c.Receipts[owner], rows...)
		}
	}
	if h.Plan.Epoch == 0 {
		c.Plan.Shards = slices.Clone(c.Plan.Cold)
	}
	if err := c.verify(); err != nil {
		return nil, err
	}
	return c, nil
}

func writeCheckpointObject(dir string, v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil || len(b) > fullCheckpointLimit {
		return "", errors.New("invalid V4 checkpoint object")
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(b))
	return digest, fullWrite(filepath.Join(dir, digest+".json"), json.RawMessage(b))
}

func readCheckpointObject(dir, digest string, v any) error {
	if !fullHex(digest) {
		return errors.New("invalid V4 checkpoint digest")
	}
	f, err := os.OpenFile(filepath.Join(dir, digest+".json"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > fullCheckpointLimit {
		return errors.New("invalid V4 checkpoint file")
	}
	b, err := io.ReadAll(io.LimitReader(f, fullCheckpointLimit+1))
	if err != nil || len(b) > fullCheckpointLimit || fmt.Sprintf("%x", sha256.Sum256(b)) != digest ||
		json.Unmarshal(b, v) != nil {
		return errors.New("corrupt V4 checkpoint")
	}
	canonical, err := json.Marshal(v)
	if err != nil || !bytes.Equal(b, canonical) {
		return errors.New("noncanonical V4 checkpoint")
	}
	return nil
}

func TestFullCheckpointObjects(t *testing.T) {
	dir := t.TempDir()
	page := fullCheckpointPage{Start: fullCheckpointRows}
	digest, err := writeCheckpointObject(dir, page)
	if err != nil {
		t.Fatal(err)
	}
	var got fullCheckpointPage
	if err := readCheckpointObject(dir, digest, &got); err != nil || got.Start != page.Start {
		t.Fatalf("checkpoint page: %v", err)
	}
	if _, err := loadCheckpoint(dir, digest); err == nil {
		t.Fatal("accepted a page as root")
	}
	if _, err := loadCheckpoint(dir, "../other"); err == nil {
		t.Fatal("accepted untrusted digest")
	}
	path := filepath.Join(dir, digest+".json")
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := readCheckpointObject(dir, digest, &got); err == nil {
		t.Fatal("accepted corrupt page")
	}
}

func TestFullCheckpointHistory(t *testing.T) {
	bare := os.Getenv("PHEBS_P6_SOURCE_BARE")
	if bare == "" {
		t.Skip("set PHEBS_P6_SOURCE_BARE to a completed T42.1 V4 repository")
	}
	var prev *fullCheckpoint
	var plan *fullPlan
	for epoch, rev := range fullHistory {
		dir := t.TempDir()
		p, err := fullInventory(t.Context(), bare, dir, rev.commit, plan)
		if err != nil {
			t.Fatal(err)
		}
		c := &fullCheckpoint{Plan: p, Repo: "fixture"}
		if prev != nil {
			for owner, rows := range prev.Receipts {
				for _, r := range rows {
					r.Commit, r.Tombstone, r.Reused = p.Commit, fullChangedPath, r.Bytes
					r.Metadata = fmt.Sprintf("%x", sha256.Sum256([]byte(r.Digest+p.Commit)))
					c.Receipts[owner] = append(c.Receipts[owner], r)
				}
			}
		}
		for _, s := range p.Shards {
			r := fullReceipt{ID: s.ID, Bucket: s.Bucket, Repo: c.Repo, Count: s.Count, Input: s.Digest, Policy: p.Policy, BuiltAt: p.Commit, Commit: p.Commit,
				Bytes: 1, Digest: fmt.Sprintf("%064x", s.ID+1), Metadata: fmt.Sprintf("%064x", s.ID+2)}
			c.Receipts[s.Bucket%2] = append(c.Receipts[s.Bucket%2], r)
		}
		root, err := saveCheckpoint(dir, c, prev)
		if err != nil {
			t.Fatal(err)
		}
		if prev != nil {
			row := &c.Receipts[0][0]
			digest := row.Digest
			row.Digest = fmt.Sprintf("%064x", fullMaxShards+1)
			if _, err := saveCheckpoint(dir, c, prev); err == nil {
				t.Fatal("accepted a different physical artifact on reuse")
			}
			row.Digest = digest
		}
		prev, err = loadCheckpoint(dir, root)
		if err != nil {
			t.Fatal(err)
		}
		plan = prev.Plan
		if plan.Manifest != p.Manifest || prev.FirstPath != c.FirstPath || !slices.Equal(prev.Receipts[0], c.Receipts[0]) || !slices.Equal(prev.Receipts[1], c.Receipts[1]) {
			t.Fatalf("lost epoch %d checkpoint data", epoch)
		}
		bad := *c
		bad.Receipts[1] = bad.Receipts[1][1:]
		if bad.verify() == nil {
			t.Fatal("accepted missing receipt")
		}
		bad = *c
		bad.Receipts[0], bad.Receipts[1] = c.Receipts[1], c.Receipts[0]
		if bad.verify() == nil {
			t.Fatal("accepted wrong owners")
		}
		c.Receipts[0][0].Tombstone = "other.txt"
		if c.verify() == nil {
			t.Fatal("accepted wrong tombstone")
		}
		var header fullCheckpointRoot
		if err := readCheckpointObject(dir, root, &header); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(dir, header.Pages[1]+".json")); err != nil {
			t.Fatal(err)
		}
		if _, err := loadCheckpoint(dir, root); err == nil {
			t.Fatal("accepted missing page")
		}
	}
}
