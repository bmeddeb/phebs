package p6a

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sourcegraph/zoekt"
	"github.com/sourcegraph/zoekt/index"
	"golang.org/x/sys/unix"

	"github.com/bmeddeb/phebs/internal/gitobj"
	"github.com/bmeddeb/phebs/internal/store"
)

// Each bounded input fits one shard, including when no paths are searchable.
// The builder and reader both bind the same immutable file and metadata.
const monoMaxShardBytes = 64 << 20

type monoReceipt struct {
	Index, Count                        int
	Repo, SourceDigest, Digest          string
	Name, ContentDigest, MetadataDigest string
	SymbolCounts                        []int
	BuildNanos, VerifyNanos, ReadyNanos int64
}

func (r *monoReceipt) clone() *monoReceipt {
	if r == nil {
		return nil
	}
	c := *r
	c.SymbolCounts = slices.Clone(r.SymbolCounts)
	return &c
}

func validBuildTarget(r BuildRequest) bool {
	in := r.Partition
	if in == nil {
		return !isMonoKey(r.Grant.Repo) && r.Grant.Repo == r.Source.Repo
	}
	return r.Previous == nil && r.Grant.Repo == monoKey(r.Source.Repo, in.Index) &&
		reflect.DeepEqual(in.Source, r.Source) && validateMonoInput(*in) == nil
}

// Like the Git child, collapse modes sharing a path and blob into one
// document. A path ignored on one branch can still be indexed on another.
func monoDocuments(in monoInput) []index.Document {
	type key struct{ path, oid string }
	byKey := make(map[key]*index.Document)
	for _, e := range in.Entries {
		if len(e.Branches) == 0 {
			continue
		}
		k := key{e.Path, e.ObjectID}
		doc := byKey[k]
		if doc == nil {
			doc = &index.Document{Name: e.Path, Content: e.Content}
			if e.TooLarge {
				doc.SkipReason = index.SkipReasonTooLarge
			}
			byKey[k] = doc
		}
		doc.Branches = append(doc.Branches, e.Branches...)
	}
	docs := make([]index.Document, 0, len(byKey))
	for _, k := range slices.SortedFunc(maps.Keys(byKey), func(a, b key) int {
		return cmp.Or(cmp.Compare(a.path, b.path), cmp.Compare(a.oid, b.oid))
	}) {
		doc := byKey[k]
		slices.Sort(doc.Branches)
		doc.Branches = slices.Compact(doc.Branches)
		docs = append(docs, *doc)
	}
	return docs
}

func monoOptions(in monoInput) index.Options {
	repo := zoekt.Repository{
		Name: in.Source.Repo,
		Metadata: map[string]string{
			"phebs.partition_policy": monoPartitionPolicy,
			"phebs.source":           in.SourceDigest,
			"phebs.bucket":           in.Digest,
		},
	}
	for _, rev := range in.Revisions {
		repo.Branches = append(repo.Branches, zoekt.RepositoryBranch{Name: rev.Branch, Version: rev.Commit})
	}
	opts := index.Options{
		RepositoryDescription: repo, IndexDir: "index", ShardPrefixOverride: "bucket",
		SizeMax: monoFileLimit, ShardMax: 100 << 20, TrigramMax: 20000, Parallelism: 1,
	}
	opts.SetDefaults()
	return opts
}

func monoShardName() string {
	return fmt.Sprintf("bucket_v%d.00000.zoekt", index.IndexFormatVersion)
}

// Only this package's test executable registers a child. A worker never
// accepts a binary or an output pathname in a build request.
var monoChildPath string

type monoBuildOutput struct {
	ContentDigest, MetadataDigest string
	Bytes                         int64
}

func runMonoChild(ctx context.Context, dir string, in monoInput) (monoBuildOutput, error) {
	var out monoBuildOutput
	request, err := rpcEncode(in, rpcRequestLimit)
	if err != nil || monoChildPath == "" {
		return out, errIndexGrant
	}
	result, err := os.CreateTemp(dir, "result-")
	if err != nil {
		return out, err
	}
	defer func() { _ = result.Close() }()
	if err = os.Remove(result.Name()); err != nil {
		return out, err
	}
	cmd := exec.CommandContext(ctx, monoChildPath, "-test.run=^TestMonoShardChild$", "-test.timeout=90s")
	cmd.Dir = dir
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdin = bytes.NewReader(request.Value)
	cmd.ExtraFiles = []*os.File{result}
	cmd.Env = []string{
		"PHEBS_P6B_BUILD=1", "PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + dir,
		"GORACE=" + os.Getenv("GORACE") + " atexit_sleep_ms=0",
	}
	if data, err := cmd.Output(); err != nil {
		return out, fmt.Errorf("build partition: %w: %.512s", err, data)
	}
	if err = json.NewDecoder(io.NewSectionReader(result, 0, 4096)).Decode(&out); err != nil {
		return out, err
	}
	return out, nil
}

func monoHash(label string, v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(append([]byte(label+"\x00"), raw...)))
}

func monoMemberDigest(p Publication) string {
	p.Digest = ""
	return monoHash("phebs-partition-member-v1", p)
}

func monoValidChecksum(s string) bool {
	raw, ok := strings.CutPrefix(s, "sha256:")
	return ok && len(raw) == 2*sha256.Size && gitobj.IsObjectID(raw)
}

func validateMonoReceipt(p Publication, in monoInput) error {
	r := p.Partition
	if r == nil || r.Index != in.Index || r.Count != in.Count || r.SourceDigest != in.SourceDigest ||
		r.Digest != in.Digest || r.Repo != in.Source.Repo || r.Name != monoShardName() ||
		p.Grant.Repo != monoKey(in.Source.Repo, in.Index) || !matchesBuild(in.Source, p.Grant, p) ||
		!slices.Equal(in.Revisions, p.Revisions) || p.Bytes <= 0 || p.Bytes > monoMaxShardBytes || p.CopiedBytes != 0 ||
		!monoValidChecksum(r.ContentDigest) || !monoValidChecksum(r.MetadataDigest) ||
		r.BuildNanos < 0 || r.VerifyNanos < 0 || r.ReadyNanos < 0 || p.Digest != monoMemberDigest(p) {
		return errIndexGrant
	}
	docs := monoDocuments(in)
	if len(r.SymbolCounts) != len(docs) {
		return errIndexGrant
	}
	for i, n := range r.SymbolCounts {
		if n < 0 || n > len(docs[i].Content) {
			return errIndexGrant
		}
	}
	return nil
}

type monoReader struct {
	path     string
	identity unix.Stat_t
	shard    zoekt.Searcher
	st       *indexSnapshot
}

// The mapping is immutable. Check device, inode and change times on both
// sides of every search. The full checksum stays on the build path.
func (m *monoReader) current() bool {
	var s unix.Stat_t
	old := m.identity
	if unix.Lstat(m.path, &s) != nil || s.Dev != old.Dev || s.Ino != old.Ino || s.Size != old.Size ||
		s.Ctim != old.Ctim || s.Mtim != old.Mtim || s.Mode != old.Mode || s.Nlink != 1 {
		return false
	}
	_, err := os.Lstat(m.path + ".meta")
	return errors.Is(err, os.ErrNotExist)
}

func (m *monoReader) search(ctx context.Context, q Query, p Publication) (Batch, error) {
	if !m.current() {
		return Batch{}, errIndexGrant
	}
	b, err := searchMonoShard(ctx, m.shard, m.st, q, p)
	if err != nil {
		return Batch{}, err
	}
	if !m.current() {
		return Batch{}, errIndexGrant
	}
	return b, ctx.Err()
}

func (m *monoReader) verify(in monoInput, out monoBuildOutput) (index.IndexFile, error) {
	f, err := os.OpenFile(m.path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if err = unix.Fstat(int(f.Fd()), &m.identity); err != nil || m.identity.Mode&unix.S_IFMT != unix.S_IFREG ||
		out.Bytes <= 0 || out.Bytes > monoMaxShardBytes || m.identity.Size != out.Bytes || !m.current() {
		_ = f.Close()
		return nil, errIndexGrant
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, out.Bytes))
	if err != nil || n != out.Bytes || fmt.Sprintf("sha256:%x", h.Sum(nil)) != out.ContentDigest || !m.current() {
		_ = f.Close()
		return nil, errIndexGrant
	}
	// NewIndexFile consumes the verified descriptor, including on failure.
	file, err := index.NewIndexFile(f)
	if err != nil {
		return nil, err
	}
	repositories, meta, err := index.ReadMetadata(file)
	opts := monoOptions(in)
	want := opts.RepositoryDescription
	if err != nil || len(repositories) != 1 || repositories[0] == nil || meta == nil ||
		repositories[0].Name != want.Name || repositories[0].Tombstone || len(repositories[0].FileTombstones) != 0 ||
		!maps.Equal(repositories[0].Metadata, want.Metadata) || !slices.Equal(repositories[0].Branches, want.Branches) ||
		repositories[0].IndexOptions != opts.GetHash() || !m.current() ||
		monoHash("phebs-partition-metadata-v1", []any{repositories, meta}) != out.MetadataDigest {
		file.Close()
		return nil, errIndexGrant
	}
	return file, nil
}

func (a *indexAttempt) buildMono(ctx context.Context, g Grant, in monoInput) (Publication, error) {
	start := time.Now()
	out, err := runMonoChild(ctx, a.dir, in)
	if err != nil {
		return Publication{}, err
	}
	r := &monoReceipt{Repo: in.Source.Repo, Index: in.Index, Count: in.Count, SourceDigest: in.SourceDigest, Digest: in.Digest,
		Name: monoShardName(), ContentDigest: out.ContentDigest, MetadataDigest: out.MetadataDigest, BuildNanos: time.Since(start).Nanoseconds()}
	start = time.Now()
	m := &monoReader{path: filepath.Join(a.dir, "index", r.Name)}
	file, err := m.verify(in, out)
	if err != nil {
		return Publication{}, err
	}
	r.VerifyNanos = time.Since(start).Nanoseconds()
	start = time.Now()
	m.shard, err = index.NewSearcher(file)
	if err != nil {
		file.Close()
		return Publication{}, err
	}
	a.mono = m
	r.SymbolCounts, err = monoSymbolCounts(ctx, m.shard, in)
	if err != nil {
		return Publication{}, err
	}
	if !m.current() {
		return Publication{}, errIndexGrant
	}
	r.ReadyNanos = time.Since(start).Nanoseconds()
	s := in.Source
	p := Publication{Grant: g, Head: s.Head, Revisions: slices.Clone(in.Revisions), IsFork: s.IsFork, IsArchived: s.IsArchived,
		IsPublic: s.IsPublic, Bytes: out.Bytes, Partition: r}
	p.Digest = monoMemberDigest(p)
	m.st = &indexSnapshot{repo: store.Repo{Name: s.Repo, IndexedCommitHash: s.Head, IndexedRevisions: p.Revisions,
		IsFork: s.IsFork, IsPublic: s.IsPublic, IsArchived: s.IsArchived}, searchDigest: p.Digest}
	return p, validateMonoReceipt(p, in)
}
