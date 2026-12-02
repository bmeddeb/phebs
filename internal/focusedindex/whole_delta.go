package focusedindex

import (
	"context"
	"crypto/sha1" // zoekt's own shard-name truncation hash, not a security boundary
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/sourcegraph/zoekt/index"

	"github.com/bmeddeb/phebs/internal/repositoryindex"
	"github.com/bmeddeb/phebs/internal/store"
)

// PHEBS-63 delta-build policy. A delta is attempted only below every bound;
// otherwise the indexer compacts with an ordinary full build.
const (
	// DeltaMaxExistingShards is passed to zoekt as -delta_threshold and is
	// checked before seeding. It leaves 64 shards of headroom under
	// MaxSearchGenerationShards for the delta's own shards; a delta that still
	// crosses MaxSearchGenerationShards is discarded and rebuilt in full.
	DeltaMaxExistingShards = 192
	// DeltaMaxBuilds bounds consecutive deltas layered on one full build, so
	// sidecar tombstone sets and per-delta shards cannot grow without limit.
	DeltaMaxBuilds = 64
	// DeltaMaxTombstonePercent forces compaction once tombstoned paths reach
	// this share of the files offered to the builder: dead documents still
	// occupy shard bytes and are still scanned before being filtered.
	DeltaMaxTombstonePercent = 10
)

// WholeDeltaSeed is the indexer's plan for one zoekt delta build on top of
// the current immutable whole-search generation. Seeding creates only
// symbolic links in the private build stage, so zoekt can find the current
// shards and sidecars without touching their inodes; zoekt replaces sidecar
// links by rename and never opens a seeded path for writing. After a
// successful delta the links become hard links to the same inodes, which are
// then the only bytes the new generation shares with the current one.
type WholeDeltaSeed struct {
	repository       string
	generationDigest string
	directory        string
	revisions        []store.IndexedRevision
	deltaBuilds      int
	source           repositoryindex.SourceManifest
	entries          []deltaSeedEntry
	byZoektName      map[string]int
	byName           map[string]int
	seeded           bool
	applied          bool
	verify           chan error
	cancelVerify     context.CancelFunc
	verifyResult     error
	verified         bool
	identities       []os.FileInfo
}

type deltaSeedEntry struct {
	zoektName  string
	target     string
	metaTarget string
	member     WholeShardMember
	// identity is the current-generation file as it was when its bytes were
	// hashed against member.ContentDigest; verifiedCtime is that stat's
	// ctime. Trust later requires the same inode, size and mtime and a ctime
	// reached from verifiedCtime only through attested link-count operations.
	identity      os.FileInfo
	verifiedCtime ChangeTime
}

// ErrInheritedCorrupt reports a current-generation shard or sidecar whose
// bytes no longer match its manifest. The delta is abandoned for a full
// build; the corrupt generation is never inherited.
var ErrInheritedCorrupt = errors.New("current search generation member does not match its manifest")

// PlanWholeDelta reads only the current generation's bounded controls and
// returns a seed, or nil with the reason a full build is required.
func PlanWholeDelta(
	ctx context.Context,
	indexDir, repository string,
	revisions []store.IndexedRevision,
) (*WholeDeltaSeed, string, error) {
	if os.Getenv("WORKSPACES_API_URL") != "" {
		// zoekt then names shards by tenant ID; seeded names would not match.
		return nil, "zoekt tenant shard naming is active", nil
	}
	root, err := ReadSearchGenerationRoot(indexDir, repository)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "no current search generation", nil
	}
	if err != nil {
		return nil, "", err
	}
	controls, err := ReadSearchGenerationControls(
		ctx, indexDir, repository, root.Current.GenerationDigest,
	)
	if err != nil {
		return nil, "", err
	}
	current := controls.Receipt.Revisions
	if len(current) != len(revisions) {
		return nil, "revision set shape changed", nil
	}
	changed := false
	for ordinal := range revisions {
		if current[ordinal].Selector != revisions[ordinal].Selector ||
			current[ordinal].Branch != revisions[ordinal].Branch {
			return nil, "revision selectors or branches changed", nil
		}
		changed = changed || current[ordinal].Commit != revisions[ordinal].Commit
	}
	if !changed {
		return nil, "revisions unchanged", nil
	}
	whole, err := ReadWholeManifest(controls.Directory, repository, current)
	if err != nil {
		return nil, "", err
	}
	if len(whole.Members) > DeltaMaxExistingShards {
		return nil, fmt.Sprintf("current generation has %d shards, above %d", len(whole.Members), DeltaMaxExistingShards), nil
	}
	if whole.DeltaBuilds >= DeltaMaxBuilds {
		return nil, fmt.Sprintf("%d consecutive delta builds reach %d", whole.DeltaBuilds, DeltaMaxBuilds), nil
	}
	offered, err := filesOffered(controls.Source)
	if err != nil {
		return nil, "", err
	}
	repositories, _, err := index.ReadMetadataPath(
		filepath.Join(controls.Directory, whole.Members[0].Name),
	)
	if err != nil {
		return nil, "", err
	}
	if len(repositories) != 1 {
		return nil, "", errors.New("current whole-repository shard metadata is not single-repository")
	}
	tombstones := len(repositories[0].FileTombstones)
	if int64(tombstones)*100 >= int64(offered)*DeltaMaxTombstonePercent && tombstones > 0 {
		return nil, fmt.Sprintf("%d tombstoned paths reach %d%% of %d offered files", tombstones, DeltaMaxTombstonePercent, offered), nil
	}
	seed := &WholeDeltaSeed{
		repository: repository, generationDigest: root.Current.GenerationDigest,
		directory: controls.Directory, revisions: current,
		deltaBuilds: whole.DeltaBuilds, source: controls.Source,
		byZoektName: make(map[string]int, len(whole.Members)),
		byName:      make(map[string]int, len(whole.Members)),
	}
	for ordinal, member := range whole.Members {
		if member.Name != WholeShardName(repository, index.IndexFormatVersion, ordinal) {
			return nil, "current shards use another zoekt format version", nil
		}
		entry := deltaSeedEntry{
			zoektName: zoektShardName(repository, index.IndexFormatVersion, ordinal),
			target:    filepath.Join(controls.Directory, member.Name),
			member:    member,
		}
		if member.MetaDigest != "" {
			entry.metaTarget = filepath.Join(controls.Directory, member.MetaName())
		}
		seed.byZoektName[entry.zoektName] = len(seed.entries)
		seed.byName[member.Name] = len(seed.entries)
		seed.entries = append(seed.entries, entry)
	}
	return seed, "", nil
}

// zoektShardName mirrors zoekt index.shardName for a repository named by
// zoekt.name without tenant ID naming.
func zoektShardName(repository string, version, ordinal int) string {
	prefix := url.QueryEscape(repository)
	if len(prefix) > 200 {
		sum := sha1.Sum([]byte(prefix))
		prefix = prefix[:200] + fmt.Sprintf("%x", sum)[:8]
	}
	return fmt.Sprintf("%s_v%d.%05d.zoekt", prefix, version, ordinal)
}

// GenerationDigest names the current generation the seed builds on.
func (seed *WholeDeltaSeed) GenerationDigest() string { return seed.generationDigest }

// PriorSource returns the current generation's directory and source manifest
// for the incremental census.
func (seed *WholeDeltaSeed) PriorSource() (string, repositoryindex.SourceManifest, []store.IndexedRevision) {
	return seed.directory, seed.source, seed.revisions
}

// Applied reports whether the child produced a delta (rather than its own
// internal full-build fallback) and the seeds were converted to hard links.
func (seed *WholeDeltaSeed) Applied() bool { return seed != nil && seed.applied }

// InheritedShards counts the shards the new generation shares with the
// current generation.
func (seed *WholeDeltaSeed) InheritedShards() int {
	if !seed.Applied() {
		return 0
	}
	return len(seed.entries)
}

// Seed creates the zoekt-named symbolic links in an empty private stage and
// starts hashing every current shard and sidecar against its manifest digest.
// Hashing runs while the child builds; Finalize waits for it, so nothing is
// inherited without having been read once in this build.
func (seed *WholeDeltaSeed) Seed(ctx context.Context, stageDir string) error {
	if seed.seeded {
		return errors.New("delta seed already used")
	}
	seed.seeded = true
	for index := range seed.entries {
		entry := &seed.entries[index]
		info, err := os.Lstat(entry.target)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() != entry.member.ContentBytes {
			return fmt.Errorf("%w: shard %q identity", ErrInheritedCorrupt, entry.member.Name)
		}
		if err := os.Symlink(entry.target, filepath.Join(stageDir, entry.zoektName)); err != nil {
			return err
		}
		if entry.metaTarget != "" {
			metaInfo, err := os.Lstat(entry.metaTarget)
			if err != nil || !metaInfo.Mode().IsRegular() || metaInfo.Size() != entry.member.MetaBytes {
				return errors.Join(err, fmt.Errorf("%w: sidecar %q identity", ErrInheritedCorrupt, entry.member.MetaName()))
			}
			if err := os.Symlink(entry.metaTarget, filepath.Join(stageDir, entry.zoektName+wholeMetaSuffix)); err != nil {
				return err
			}
		}
	}
	verifyCtx, cancel := context.WithCancel(ctx)
	seed.cancelVerify = cancel
	seed.verify = make(chan error, 1)
	type target struct {
		shard, meta, digest, metaDigest string
		size, metaSize                  int64
	}
	targets := make([]target, len(seed.entries))
	for index, entry := range seed.entries {
		targets[index] = target{
			shard: entry.target, meta: entry.metaTarget,
			digest: entry.member.ContentDigest, metaDigest: entry.member.MetaDigest,
			size: entry.member.ContentBytes, metaSize: entry.member.MetaBytes,
		}
	}
	seed.identities = make([]os.FileInfo, len(targets))
	identities := seed.identities
	go func() {
		seed.verify <- func() error {
			for index, value := range targets {
				identity, err := verifyRegularDigest(verifyCtx, value.shard, value.digest, value.size)
				if err != nil {
					return err
				}
				identities[index] = identity
				if value.meta != "" {
					if _, err := verifyRegularDigest(verifyCtx, value.meta, value.metaDigest, value.metaSize); err != nil {
						return err
					}
				}
			}
			return nil
		}()
	}()
	return nil
}

// verifyRegularDigest hashes path and returns the stat taken before hashing
// when the bytes, and the complete identity including ctime, are unchanged
// across the hash.
func verifyRegularDigest(ctx context.Context, path, digest string, size int64) (os.FileInfo, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	got, bytes, err := DigestRegularFileContext(ctx, path)
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %s: %v", ErrInheritedCorrupt, filepath.Base(path), err)
	}
	after, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	// The ctime may move during the hash only through this process's own
	// attested link-count changes on the same inode (for example the
	// lifecycle sweep unlinking a retired generation that shares it); any
	// other ctime change is treated as possible corruption.
	if got != digest || bytes != size || !os.SameFile(before, after) ||
		before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) ||
		fileChangeTime(before) != fileChangeTime(after) &&
			!latestAttested(after, fileChangeTime(before)) {
		return nil, fmt.Errorf("%w: %s", ErrInheritedCorrupt, filepath.Base(path))
	}
	return before, nil
}

// waitVerified joins the background hash once.
func (seed *WholeDeltaSeed) waitVerified() error {
	if seed.verify == nil {
		return errors.New("delta seed was not seeded")
	}
	if !seed.verified {
		seed.verifyResult = <-seed.verify
		seed.verified = true
		seed.cancelVerify()
		if seed.verifyResult == nil {
			// The hash goroutine has exited; its results are now owned here.
			for index := range seed.entries {
				seed.entries[index].identity = seed.identities[index]
				seed.entries[index].verifiedCtime = fileChangeTime(seed.identities[index])
			}
		}
	}
	return seed.verifyResult
}

// Close stops and joins background verification. It is safe on nil and
// after Finalize.
func (seed *WholeDeltaSeed) Close() {
	if seed == nil || seed.verify == nil || seed.verified {
		return
	}
	seed.cancelVerify()
	_ = seed.waitVerified()
}

// Finalize classifies the stage after the child exits successfully. A delta
// leaves every seeded shard link in place and replaces every seeded sidecar
// with a regular file; zoekt's internal full-build fallback removes every
// seeded link. Anything else is refused so the caller rebuilds in full.
func (seed *WholeDeltaSeed) Finalize(stageDir string) error {
	// Join the background hash first: it owns entries[].identity until then.
	if err := seed.waitVerified(); err != nil {
		return err
	}
	links, sidecars, regular := 0, 0, 0
	for _, entry := range seed.entries {
		path := filepath.Join(stageDir, entry.zoektName)
		info, err := os.Lstat(path)
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			return err
		case info.Mode()&os.ModeSymlink != 0:
			target, readErr := os.Readlink(path)
			if readErr != nil || target != entry.target {
				return fmt.Errorf("delta stage link %q changed", entry.zoektName)
			}
			links++
		case info.Mode().IsRegular():
			regular++
		default:
			return fmt.Errorf("delta stage entry %q is special", entry.zoektName)
		}
		metaInfo, err := os.Lstat(path + wholeMetaSuffix)
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			return err
		case metaInfo.Mode().IsRegular():
			sidecars++
		default:
			return fmt.Errorf("delta stage sidecar %q was not replaced", entry.zoektName)
		}
	}
	entries, err := os.ReadDir(stageDir)
	if err != nil {
		return err
	}
	foreignLinks := 0
	shards := 0
	for _, dirEntry := range entries {
		if strings.HasSuffix(dirEntry.Name(), ".zoekt") {
			shards++
		}
		if dirEntry.Type()&os.ModeSymlink != 0 {
			foreignLinks++
		}
	}
	foreignLinks -= links
	switch {
	case links == len(seed.entries) && sidecars == len(seed.entries) && foreignLinks == 0:
		if shards > MaxSearchGenerationShards {
			return fmt.Errorf("delta stage has %d shards, above %d", shards, MaxSearchGenerationShards)
		}
		for index := range seed.entries {
			entry := seed.entries[index]
			path := filepath.Join(stageDir, entry.zoektName)
			if err := os.Remove(path); err != nil {
				return err
			}
			if err := attestedLink(entry.target, path); err != nil {
				return fmt.Errorf("hard-link inherited shard %q: %w", entry.member.Name, err)
			}
			if !sameInheritedIdentity(path, entry) {
				return fmt.Errorf("inherited shard %q changed during the delta build", entry.member.Name)
			}
		}
		seed.applied = true
		return nil
	case links == 0 && sidecars == 0 && foreignLinks == 0:
		// zoekt fell back to a full build and deleted the seeds itself.
		seed.applied = false
		return nil
	default:
		return fmt.Errorf(
			"delta stage is inconsistent: %d of %d links, %d sidecars, %d regular, %d foreign links",
			links, len(seed.entries), sidecars, regular, foreignLinks,
		)
	}
}

func sameInheritedIdentity(path string, entry deltaSeedEntry) bool {
	info, err := os.Lstat(path)
	return err == nil && sameInheritedInfo(info, entry)
}

// sameInheritedInfo requires the hashed inode, size and mtime, and a ctime
// that only this process's attested link-count operations moved since the
// hash. A same-size write that restores mtime still changes ctime outside
// the attested chain and is refused.
func sameInheritedInfo(info os.FileInfo, entry deltaSeedEntry) bool {
	return entry.identity != nil && info.Mode().IsRegular() &&
		os.SameFile(info, entry.identity) &&
		info.Size() == entry.member.ContentBytes &&
		info.Size() == entry.identity.Size() &&
		info.ModTime().Equal(entry.identity.ModTime()) &&
		(fileChangeTime(info) == entry.verifiedCtime && entry.verifiedCtime.Available ||
			latestAttested(info, entry.verifiedCtime))
}

// trustedDigest returns the current-generation member for a staged zoekt
// name whose inode, size and modification time still equal the seeded file.
func (seed *WholeDeltaSeed) trustedDigest(stageName string, info os.FileInfo) (WholeShardMember, bool) {
	if !seed.Applied() {
		return WholeShardMember{}, false
	}
	index, ok := seed.byZoektName[stageName]
	if !ok {
		return WholeShardMember{}, false
	}
	entry := seed.entries[index]
	if !sameInheritedInfo(info, entry) {
		return WholeShardMember{}, false
	}
	return entry.member, true
}

// trustedMember reports whether a manifest member at path is an inherited
// inode with the same declared content as the current generation's member.
// It holds for both the current generation and the candidate that inherits
// from it; every other member is hashed by the caller.
func (seed *WholeDeltaSeed) trustedMember(member WholeShardMember, path string) bool {
	if !seed.Applied() {
		return false
	}
	index, ok := seed.byName[member.Name]
	if !ok {
		return false
	}
	entry := seed.entries[index]
	return member.ContentDigest == entry.member.ContentDigest &&
		member.ContentBytes == entry.member.ContentBytes &&
		sameInheritedIdentity(path, entry)
}

// inheritedAllocatedBytes sums the allocated bytes of candidate members that
// are still the current generation's inodes. Retention counts them once.
func (seed *WholeDeltaSeed) inheritedAllocatedBytes(directory string, whole WholeManifest) (int64, bool) {
	if !seed.Applied() {
		return 0, true
	}
	var total int64
	for _, member := range whole.Members {
		path := filepath.Join(directory, member.Name)
		if !seed.trustedMember(member, path) {
			continue
		}
		info, err := os.Lstat(path)
		if err != nil {
			return 0, false
		}
		blocks, ok := allocatedFileBytes(info)
		if !ok {
			return 0, false
		}
		total += blocks
	}
	return total, true
}

// CurrentSearchSource returns the current whole-search generation's directory
// and its control-validated source manifest, for the incremental census when
// no delta seed is planned (for example a compaction build). Its members are
// re-hashed by the census as it streams them.
func CurrentSearchSource(
	ctx context.Context,
	indexDir, repository string,
) (string, repositoryindex.SourceManifest, bool, error) {
	root, err := ReadSearchGenerationRoot(indexDir, repository)
	if errors.Is(err, os.ErrNotExist) {
		return "", repositoryindex.SourceManifest{}, false, nil
	}
	if err != nil {
		return "", repositoryindex.SourceManifest{}, false, err
	}
	controls, err := ReadSearchGenerationControls(
		ctx, indexDir, repository, root.Current.GenerationDigest,
	)
	if err != nil {
		return "", repositoryindex.SourceManifest{}, false, err
	}
	return controls.Directory, controls.Source, true, nil
}
