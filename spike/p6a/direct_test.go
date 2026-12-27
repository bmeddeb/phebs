package p6a

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/focusedindex"
	"github.com/bmeddeb/phebs/internal/indexer"
	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/store"
	reposync "github.com/bmeddeb/phebs/internal/sync"
)

// directServer exercises the standalone mirror, delta builder and verified
// reader handoff on its own store. Only the test harness supplies jobs.
type directServer struct {
	*search.Searcher
	root, binary string
	st           Catalog
	origins      map[string]string
	lane         sync.Mutex
	applied      map[string]Source
	members      map[string]map[string]os.FileInfo
	profile      func(name string, elapsed, verify time.Duration, source string, physical int64)
	observe      func(name string, wait time.Duration, bytes int64)
}

func newDirect(t testing.TB, root, binary string, origins map[string]string, st Catalog, identities []string) *directServer {
	t.Helper()
	dir := filepath.Join(root, "index")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	reader, err := search.OpenWithGenerationPins(dir, st, &focusedindex.SearchGenerationPins{})
	if err != nil {
		t.Fatal(err)
	}
	if identities != nil {
		ids := slices.Clone(identities)
		reader.Visible = func(ctx context.Context) func(store.Repo) bool {
			names, err := st.ListPermittedRepos(ctx, ids)
			return func(r store.Repo) bool { return err == nil && slices.Contains(names, r.Name) }
		}
	}
	return &directServer{
		Searcher: reader, root: root, binary: binary, st: st, origins: maps.Clone(origins),
		applied: make(map[string]Source), members: make(map[string]map[string]os.FileInfo),
	}
}

func (d *directServer) Build(ctx context.Context, sources []Source) error {
	start := time.Now()
	d.lane.Lock()
	defer d.lane.Unlock()
	for _, src := range sources {
		if err := ctx.Err(); err != nil {
			return err
		}
		prev, built := d.applied[src.Repo]
		if built && prev.Head == src.Head && maps.Equal(prev.Refs, src.Refs) && maps.Equal(prev.Commits, src.Commits) {
			continue
		}
		wait := time.Since(start)
		n, err := d.index(ctx, src)
		if err != nil {
			return fmt.Errorf("standalone build %q: %w", src.Repo, err)
		}
		src.Refs, src.Commits, src.Catalog = maps.Clone(src.Refs), maps.Clone(src.Commits), nil
		d.applied[src.Repo] = src
		if d.observe != nil {
			d.observe(src.Repo, wait, n)
		}
	}
	return nil
}

func (d *directServer) index(ctx context.Context, src Source) (int64, error) {
	mirror, err := reposync.SafeRepoDir(d.root, src.Repo)
	if err != nil {
		return 0, err
	}
	if err := reposync.Mirror(ctx, d.origins[src.Repo], mirror); err != nil {
		return 0, err
	}
	if head, err := reposync.Head(ctx, mirror); err != nil || head != src.Head {
		return 0, fmt.Errorf("unexpected mirror HEAD %q, want %q", head, src.Head)
	}
	for selector, ref := range src.Refs {
		if commit, err := reposync.ResolveCommit(ctx, mirror, ref); err != nil || commit != src.Commits[selector] {
			return 0, fmt.Errorf("unexpected mirror commit %q for %s", commit, ref)
		}
	}
	cfg := config.Config{Revisions: config.RevisionAllowlist{src.Repo: src.Refs}}
	ix := indexer.Indexer{DataDir: d.root, Bin: d.binary, Store: d.st, Snapshots: config.NewSnapshots(&cfg), BeginRevisionChange: d.BeginRevisionChange}
	buildStart := time.Now()
	if err := ix.Index(ctx, store.Repo{Name: src.Repo}, false); err != nil {
		return 0, err
	}
	elapsed := time.Since(buildStart)
	row, err := d.st.GetRepo(ctx, src.Repo)
	if err != nil {
		return 0, err
	}
	dir := filepath.Join(d.root, "index")
	verifyStart := time.Now()
	manifest, _, err := focusedindex.ReadRepositorySearchGenerationContext(ctx, dir, src.Repo, row.IndexedRevisions)
	if err != nil {
		return 0, err
	}
	if !matchesBuild(src, Grant{}, Publication{IsFork: row.IsFork, IsArchived: row.IsArchived, IsPublic: row.IsPublic, Head: row.IndexedCommitHash, Revisions: row.IndexedRevisions, Digest: manifest.Digest}) {
		return 0, fmt.Errorf("publication differs from requested snapshot")
	}
	// Count newly materialized Zoekt shard content, excluding the previous
	// generation's hard-linked delta seeds. Metadata and Git are separate.
	var rebuilt int64
	members := make(map[string]os.FileInfo)
	for _, member := range manifest.PhysicalRoot.Members {
		info, err := os.Lstat(filepath.Join(dir, member.Name))
		if err != nil {
			return 0, err
		}
		if prev := d.members[src.Repo][member.ContentDigest]; prev == nil || !os.SameFile(prev, info) {
			rebuilt += member.ContentBytes
		}
		members[member.ContentDigest] = info
	}
	d.members[src.Repo] = members
	if d.profile != nil {
		verify := time.Since(verifyStart)
		var physical int64
		for _, member := range manifest.PhysicalRoot.Members {
			physical += member.ContentBytes
		}
		d.profile(src.Repo, elapsed, verify, manifest.SourceGenerationDigest, physical)
	}
	return rebuilt, nil
}
