package p6a

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sourcegraph/zoekt/ignore"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/gitobj"
	"github.com/bmeddeb/phebs/internal/repositoryindex"
	"github.com/bmeddeb/phebs/internal/store"
	reposync "github.com/bmeddeb/phebs/internal/sync"
)

// The comparison admits one bounded inventory. Smaller buckets do not
// multiply the global owner limit or extend the request envelope.
const (
	monoPartitionPolicy  = "phebs-path-sha256-be64-mod-v1"
	monoMaxEntries       = 4096
	monoMaxBucketEntries = 500
	monoMaxBucketBytes   = 512 << 10
	monoFileLimit        = 2 << 20 // same as the direct child's -file_limit
)

var errMonoSource = errors.New("invalid or unavailable partition source")

type monoPlan struct {
	Source                  Source
	Revisions               []store.IndexedRevision
	Digest                  string
	Manifest                repositoryindex.SourceManifest
	Buckets                 []monoInput
	Inventory, TransferPrep time.Duration
}

type monoInput struct {
	Index, Count                        int
	Source                              Source
	Revisions                           []store.IndexedRevision
	SourceDigest, Digest, ContentDigest string
	Entries                             []monoEntry
}

// Preserve excluded placements in the census. Branches contains only the
// placements that the direct builder would index. An oversized document
// retains its name and branches but carries no blob bytes.
type monoEntry struct {
	repositoryindex.SourceRecord
	Branches []string
	Content  []byte
	TooLarge bool
}

// Path bytes alone determine placement. Neither revision, membership, mode,
// object ID nor the current worker set can split a path between buckets.
func monoBucket(path string, count int) int {
	sum := sha256.Sum256([]byte(monoPartitionPolicy + "\x00" + path))
	return int(binary.BigEndian.Uint64(sum[:8]) % uint64(count))
}

func monoRevisions(src Source) ([]store.IndexedRevision, error) {
	if reposync.ValidateRepoName(src.Repo) != nil || !gitobj.IsObjectID(src.Head) ||
		len(src.Commits) != len(src.Refs) || len(src.Catalog) != 0 {
		return nil, errMonoSource
	}
	if len(src.Refs) > 0 {
		if err := config.ValidateRevisionMappings(src.Repo, src.Refs); err != nil {
			return nil, err
		}
	}
	revs := []store.IndexedRevision{{Selector: "HEAD", Branch: "HEAD", Commit: src.Head}}
	for _, selector := range slices.Sorted(maps.Keys(src.Refs)) {
		branch, commit := src.Refs[selector], src.Commits[selector]
		if !gitobj.IsObjectID(commit) {
			return nil, errMonoSource
		}
		// Match the direct indexer's peeled branch name for annotated tags.
		if strings.HasPrefix(branch, "refs/tags/") {
			branch += "^{commit}"
		}
		revs = append(revs, store.IndexedRevision{Selector: selector, Branch: branch, Commit: commit})
	}
	return revs, nil
}

// The exclusive source lease spans refresh, immutable census and every
// object read. A new source owner must recover the very same requested
// commits. No worker needs a clone or a database credential.
func planMono(ctx context.Context, root, origin string, src Source, count int) (monoPlan, error) {
	start := time.Now()
	if count < 2 || count > 16 || root == "" || origin == "" {
		return monoPlan{}, errMonoSource
	}
	src.Refs, src.Commits, src.Catalog = maps.Clone(src.Refs), maps.Clone(src.Commits), nil
	revs, err := monoRevisions(src)
	if err != nil {
		return monoPlan{}, err
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return monoPlan{}, err
	}
	if fi, err := os.Lstat(root); err != nil || !fi.IsDir() {
		return monoPlan{}, errMonoSource
	}
	release, err := store.ClaimDataDirectory(root)
	if err != nil {
		return monoPlan{}, err
	}
	defer release()
	mirror, err := reposync.SafeRepoDir(root, src.Repo)
	if err != nil {
		return monoPlan{}, err
	}
	if err := reposync.Mirror(ctx, origin, mirror); err != nil {
		return monoPlan{}, err
	}
	if err := gitobj.RejectAlternates(mirror); err != nil {
		return monoPlan{}, err
	}
	for i, rev := range revs {
		ref := "HEAD"
		if i != 0 {
			ref = src.Refs[rev.Selector]
		}
		if commit, err := reposync.ResolveCommit(ctx, mirror, ref); err != nil || commit != rev.Commit {
			return monoPlan{}, fmt.Errorf("%w for %s", errMonoSource, rev.Selector)
		}
	}
	dir, err := os.MkdirTemp(root, "inventory-")
	if err != nil {
		return monoPlan{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	stage := filepath.Join(dir, "census")
	manifest, err := repositoryindex.BuildSourceGeneration(ctx, mirror, stage, src.Repo, revs)
	if err != nil {
		return monoPlan{}, err
	}
	if manifest.OwnerCount > monoMaxEntries {
		return monoPlan{}, errMonoSource
	}
	p := monoPlan{Source: src, Revisions: revs, Digest: manifest.Digest, Manifest: manifest, Buckets: make([]monoInput, count)}
	for i := range p.Buckets {
		p.Buckets[i] = monoInput{Index: i, Count: count, Source: src, Revisions: revs, SourceDigest: p.Digest}
	}
	seen, err := repositoryindex.WalkPublishedSource(ctx, stage, src.Repo, func(r repositoryindex.SourceRecord) error {
		b := &p.Buckets[monoBucket(r.Path, count)]
		if len(b.Entries) >= monoMaxBucketEntries {
			return errMonoSource
		}
		b.Entries = append(b.Entries, monoEntry{SourceRecord: r, TooLarge: r.DeclaredBytes > monoFileLimit})
		return nil
	})
	if err != nil {
		return monoPlan{}, err
	}
	if seen.Digest != p.Digest {
		return monoPlan{}, errMonoSource
	}
	p.Inventory = time.Since(start)
	if err := p.populate(ctx, mirror); err != nil {
		return monoPlan{}, err
	}
	if err := validateMonoPlan(p); err != nil {
		return monoPlan{}, err
	}
	p.TransferPrep = time.Since(start) - p.Inventory
	return p, ctx.Err()
}

func (p monoPlan) ignores() ([]*ignore.Matcher, error) {
	match := make([]*ignore.Matcher, len(p.Revisions))
	for _, e := range p.Buckets[monoBucket(ignore.IgnoreFile, len(p.Buckets))].Entries {
		if e.Path != ignore.IgnoreFile || e.Kind == "gitlink" {
			continue
		}
		m, err := ignore.ParseIgnoreFile(bytes.NewReader(e.Content))
		if err != nil {
			return nil, err
		}
		for _, j := range e.Revisions {
			match[j] = m
		}
	}
	return match, nil
}

func (p monoPlan) branches(e monoEntry, match []*ignore.Matcher) []string {
	var branches []string
	if e.Kind != "gitlink" {
		for _, j := range e.Revisions {
			if match[j] == nil || !match[j].Match(e.Path) {
				branches = append(branches, p.Revisions[j].Branch)
			}
		}
	}
	return branches
}

func (p monoPlan) populate(ctx context.Context, mirror string) (retErr error) {
	reader, err := gitobj.NewBatchBlobReader(ctx, mirror)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, reader.Close()) }()
	left := make([]int64, len(p.Buckets))
	for i := range left {
		left[i] = monoMaxBucketBytes
	}
	read := func(i int, e *monoEntry) error {
		if e.DeclaredBytes > left[i] {
			return fmt.Errorf("%w: bucket %d exceeds transfer budget", errMonoSource, i)
		}
		left[i] -= e.DeclaredBytes
		buf, err := reader.ReadBlob(ctx, e.ObjectID, e.DeclaredBytes)
		if err != nil {
			return err
		}
		e.Content = buf
		return nil
	}
	// The ignore file itself can be ignored. Read it before applying the
	// per-revision matcher, even when it lives on a different worker.
	j := monoBucket(ignore.IgnoreFile, len(p.Buckets))
	for k := range p.Buckets[j].Entries {
		e := &p.Buckets[j].Entries[k]
		if e.Path == ignore.IgnoreFile && e.Kind != "gitlink" {
			if err := read(j, e); err != nil {
				return err
			}
		}
	}
	match, err := p.ignores()
	if err != nil {
		return err
	}
	for i := range p.Buckets {
		b := &p.Buckets[i]
		for k := range b.Entries {
			e := &b.Entries[k]
			e.Branches = p.branches(*e, match)
			if e.Path != ignore.IgnoreFile && len(e.Branches) > 0 && !e.TooLarge {
				if err := read(i, e); err != nil {
					return err
				}
			}
		}
		b.ContentDigest = b.contents()
		b.Digest = b.digest()
	}
	return ctx.Err()
}
