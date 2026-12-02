package focusedindex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/sourcegraph/zoekt"
	"github.com/sourcegraph/zoekt/index"

	"github.com/bmeddeb/phebs/internal/readaccounting"
	"github.com/bmeddeb/phebs/internal/repositoryindex"
	"github.com/bmeddeb/phebs/internal/store"
)

const WholeManifestSchema = "phebs-whole-shard-set-v1"

// WholeShardMember is the immutable member identity for a whole-repository
// publication. Whole shards are renamed into a repository-keyed namespace
// before publication so cleanup can identify ownership even if bytes become
// unreadable.
type WholeShardMember struct {
	Ordinal        int    `json:"ordinal"`
	Count          int    `json:"count"`
	Name           string `json:"name"`
	ContentDigest  string `json:"content_digest"`
	ContentBytes   int64  `json:"content_bytes"`
	MetadataDigest string `json:"metadata_digest"`
	// MetaDigest and MetaBytes bind the zoekt ".meta" sidecar that a delta
	// build writes beside every inherited shard (PHEBS-63). Zoekt reads
	// "<shard>.meta" in place of the embedded repository metadata, so the
	// sidecar carries the current branch versions and file tombstones. Both
	// are empty for full builds, which keeps full-build manifests
	// byte-identical to the pre-delta schema; an undeclared sidecar on disk
	// is refused.
	MetaDigest string `json:"meta_digest,omitempty"`
	MetaBytes  int64  `json:"meta_bytes,omitempty"`
}

// MetaName is the zoekt sidecar name for this member.
func (member WholeShardMember) MetaName() string {
	return member.Name + wholeMetaSuffix
}

const wholeMetaSuffix = ".meta"

// WholeManifest gives the asynchronous whole-repository reader an exact,
// durable generation receipt. Digest identifies publication content, not
// semantic Git identity: builder timestamps can change bytes across rebuilds.
type WholeManifest struct {
	Schema     string                  `json:"schema"`
	Repository string                  `json:"repository"`
	Revisions  []store.IndexedRevision `json:"revisions"`
	Members    []WholeShardMember      `json:"members"`
	// DeltaBuilds counts consecutive zoekt delta builds layered on the last
	// full build (PHEBS-63 compaction input). Zero, and omitted, for a full
	// build.
	DeltaBuilds int    `json:"delta_builds,omitempty"`
	Digest      string `json:"digest"`
}

func WholeManifestName(repository string) string {
	return "phebs-whole-" + repositoryKey(repository) + ".manifest.json"
}

func WholeShardPrefix(repository string) string {
	return "phebs-whole-" + repositoryKey(repository)
}

func WholeShardName(
	repository string,
	formatVersion, ordinal int,
) string {
	return fmt.Sprintf(
		"%s_v%d.%05d.zoekt",
		WholeShardPrefix(repository), formatVersion, ordinal,
	)
}

func validWholeShardName(
	repository, name string,
	ordinal int,
) bool {
	prefix := WholeShardPrefix(repository) + "_v"
	suffix := fmt.Sprintf(".%05d.zoekt", ordinal)
	if !strings.HasPrefix(name, prefix) ||
		!strings.HasSuffix(name, suffix) {
		return false
	}
	version := strings.TrimSuffix(
		strings.TrimPrefix(name, prefix), suffix,
	)
	parsed, err := strconv.Atoi(version)
	return err == nil && parsed > 0
}

func WholeManifestDigest(manifest WholeManifest) (string, error) {
	manifest.Digest = ""
	canonical, err := json.Marshal(manifest)
	if err != nil {
		return "", err
	}
	return digestBytes("phebs-whole-shard-set-v1\x00", canonical), nil
}

// ReadWholeManifest validates the canonical control-plane identity without
// re-hashing member bytes. Search uses it for its warm identity check; exact
// transition binding calls ValidateWholePublishedContext before mmap.
func ReadWholeManifest(
	indexDir, repository string,
	revisions []store.IndexedRevision,
) (WholeManifest, error) {
	return ReadWholeManifestContext(
		context.Background(), indexDir, repository, revisions,
	)
}

// ReadWholeManifestContext is the request-accounted form of ReadWholeManifest.
func ReadWholeManifestContext(
	ctx context.Context,
	indexDir, repository string,
	revisions []store.IndexedRevision,
) (WholeManifest, error) {
	if err := readaccounting.Charge(ctx, readaccounting.ControlFileRead, 1); err != nil {
		return WholeManifest{}, err
	}
	var manifest WholeManifest
	if err := readControlFileContext(ctx,
		filepath.Join(indexDir, WholeManifestName(repository)), &manifest,
	); err != nil {
		return WholeManifest{}, err
	}
	if err := validateWholeManifestIdentity(
		manifest, repository, revisions,
	); err != nil {
		return WholeManifest{}, err
	}
	return manifest, nil
}

func ReadWholeManifestSelfContained(
	indexDir, repository string,
) (WholeManifest, error) {
	var manifest WholeManifest
	if err := readControlFile(
		filepath.Join(indexDir, WholeManifestName(repository)), &manifest,
	); err != nil {
		return WholeManifest{}, err
	}
	if err := validateWholeManifestIdentity(
		manifest, repository, manifest.Revisions,
	); err != nil {
		return WholeManifest{}, err
	}
	return manifest, nil
}

func createWholeStageManifest(
	ctx context.Context,
	stageDir, repository string,
	revisions []store.IndexedRevision,
) (WholeManifest, error) {
	return createWholeStageManifestInherited(
		ctx, stageDir, repository, revisions, nil,
	)
}

// createWholeStageManifestInherited canonicalizes zoekt's stage names. A
// shard inherited from the current generation keeps that generation's
// content digest only while the staged name is still the same inode, size and
// modification time that the seed recorded; any other shard, including an
// inherited one whose identity moved, is hashed.
func createWholeStageManifestInherited(
	ctx context.Context,
	stageDir, repository string,
	revisions []store.IndexedRevision,
	seed *WholeDeltaSeed,
) (WholeManifest, error) {
	if err := ValidateRevisions(revisions); err != nil {
		return WholeManifest{}, err
	}
	shards, err := filepath.Glob(filepath.Join(stageDir, "*.zoekt"))
	if err != nil {
		return WholeManifest{}, err
	}
	sort.Strings(shards)
	if len(shards) == 0 {
		return WholeManifest{}, errors.New(
			"whole-repository builder produced no shards",
		)
	}
	if len(shards) > MaxSearchGenerationShards {
		return WholeManifest{}, fmt.Errorf(
			"whole-repository builder produced %d shards, above %d",
			len(shards), MaxSearchGenerationShards,
		)
	}
	sidecars, err := filepath.Glob(filepath.Join(stageDir, "*.zoekt"+wholeMetaSuffix))
	if err != nil {
		return WholeManifest{}, err
	}
	shardSet := make(map[string]bool, len(shards))
	for _, shard := range shards {
		shardSet[shard] = true
	}
	for _, sidecar := range sidecars {
		if !shardSet[strings.TrimSuffix(sidecar, wholeMetaSuffix)] {
			return WholeManifest{}, errors.New(
				"whole-repository stage contains an orphan metadata sidecar",
			)
		}
	}
	expectedBranches := wholeExpectedBranches(revisions)
	manifest := WholeManifest{
		Schema: WholeManifestSchema, Repository: repository,
		Revisions: append([]store.IndexedRevision(nil), revisions...),
		Members:   make([]WholeShardMember, 0, len(shards)),
	}
	if seed != nil && seed.applied {
		manifest.DeltaBuilds = seed.deltaBuilds + 1
	}
	for ordinal, shard := range shards {
		if err := ctx.Err(); err != nil {
			return WholeManifest{}, err
		}
		info, err := os.Lstat(shard)
		if err != nil || !info.Mode().IsRegular() {
			return WholeManifest{}, errors.New(
				"whole-repository stage contains a special shard",
			)
		}
		repositories, metadata, err := index.ReadMetadataPath(shard)
		if err != nil {
			return WholeManifest{}, err
		}
		if err := validateWholeRepositoryMetadata(
			repositories, repository, expectedBranches,
		); err != nil {
			return WholeManifest{}, err
		}
		if metadata == nil || metadata.IndexFormatVersion <= 0 {
			return WholeManifest{}, errors.New(
				"whole-repository staged shard has no format identity",
			)
		}
		name := WholeShardName(
			repository, metadata.IndexFormatVersion, ordinal,
		)
		canonicalPath := filepath.Join(stageDir, name)
		inherited, trusted := seed.trustedDigest(filepath.Base(shard), info)
		// Inherited ordinals keep their canonical names; a renamed inherited
		// inode is hashed rather than trusted.
		trusted = trusted && inherited.Name == name
		hasSidecar := false
		sidecarInfo, sidecarErr := os.Lstat(shard + wholeMetaSuffix)
		switch {
		case sidecarErr == nil && sidecarInfo.Mode().IsRegular():
			hasSidecar = true
		case sidecarErr == nil:
			return WholeManifest{}, errors.New(
				"whole-repository stage contains a special metadata sidecar",
			)
		case !errors.Is(sidecarErr, os.ErrNotExist):
			return WholeManifest{}, sidecarErr
		}
		if err := attestedRename(shard, canonicalPath); err != nil {
			return WholeManifest{}, err
		}
		member := WholeShardMember{
			Ordinal: ordinal, Count: len(shards), Name: name,
		}
		if hasSidecar {
			if err := attestedRename(
				shard+wholeMetaSuffix, canonicalPath+wholeMetaSuffix,
			); err != nil {
				return WholeManifest{}, err
			}
			member.MetaDigest, member.MetaBytes, err = DigestRegularFileContext(
				ctx, canonicalPath+wholeMetaSuffix,
			)
			if err != nil {
				return WholeManifest{}, err
			}
			if member.MetaBytes <= 0 {
				return WholeManifest{}, errors.New(
					"whole-repository metadata sidecar is empty",
				)
			}
		}
		if trusted {
			member.ContentDigest = inherited.ContentDigest
			member.ContentBytes = inherited.ContentBytes
		} else {
			member.ContentDigest, member.ContentBytes, err = DigestRegularFileContext(
				ctx, canonicalPath,
			)
			if err != nil {
				return WholeManifest{}, err
			}
			if err := syncFile(canonicalPath); err != nil {
				return WholeManifest{}, err
			}
		}
		member.MetadataDigest, err = shardMetadataDigest(repositories, metadata)
		if err != nil {
			return WholeManifest{}, err
		}
		if hasSidecar {
			if err := syncFile(canonicalPath + wholeMetaSuffix); err != nil {
				return WholeManifest{}, err
			}
		}
		manifest.Members = append(manifest.Members, member)
	}
	manifest.Digest, err = WholeManifestDigest(manifest)
	if err != nil {
		return WholeManifest{}, err
	}
	if err := WriteControlFile(
		filepath.Join(stageDir, WholeManifestName(repository)), manifest,
	); err != nil {
		return WholeManifest{}, err
	}
	if err := syncDirectory(stageDir); err != nil {
		return WholeManifest{}, err
	}
	return manifest, nil
}

func ValidateWholePublishedContext(
	ctx context.Context,
	indexDir, repository string,
	revisions []store.IndexedRevision,
) (WholeManifest, error) {
	return validateWholePublishedContext(
		ctx, indexDir, repository, revisions, false,
	)
}

// ValidateRepositorySearchGeneration proves the T34.1 source/search root
// against the already strict whole-shard publication it names.
func ValidateRepositorySearchGeneration(
	ctx context.Context,
	indexDir, repository string,
	revisions []store.IndexedRevision,
) (repositoryindex.SearchManifest, error) {
	whole, err := ValidateWholePublishedContext(
		ctx, indexDir, repository, revisions,
	)
	if err != nil {
		return repositoryindex.SearchManifest{}, err
	}
	return repositoryindex.ValidatePublished(
		ctx, indexDir, repository, revisions, wholePhysicalRoot(whole),
	)
}

// validateRepositorySearchGenerationTrusted is ValidateRepositorySearchGeneration
// with the publishing indexer's inherited-inode trust (nil trusts nothing).
func validateRepositorySearchGenerationTrusted(
	ctx context.Context,
	indexDir, repository string,
	revisions []store.IndexedRevision,
	seed *WholeDeltaSeed,
) (repositoryindex.SearchManifest, error) {
	whole, err := validateWholePublishedTrusted(
		ctx, indexDir, repository, revisions, false, seed,
	)
	if err != nil {
		return repositoryindex.SearchManifest{}, err
	}
	return repositoryindex.ValidatePublished(
		ctx, indexDir, repository, revisions, wholePhysicalRoot(whole),
	)
}

// ReadRepositorySearchGeneration opens only the closed v2 control roots. It
// deliberately does not hash shard or source-member content; hot readers pair
// it with a whole-cache lease whose fill already performed the complete
// generation validation and retained identity fences for every named file.
func ReadRepositorySearchGeneration(
	indexDir, repository string,
	revisions []store.IndexedRevision,
) (repositoryindex.SearchManifest, repositoryindex.SourceManifest, error) {
	return ReadRepositorySearchGenerationContext(
		context.Background(), indexDir, repository, revisions,
	)
}

// ReadRepositorySearchGenerationContext is the request-accounted form of
// ReadRepositorySearchGeneration.
func ReadRepositorySearchGenerationContext(
	ctx context.Context,
	indexDir, repository string,
	revisions []store.IndexedRevision,
) (repositoryindex.SearchManifest, repositoryindex.SourceManifest, error) {
	if IsPublishing(indexDir, repository) {
		return repositoryindex.SearchManifest{}, repositoryindex.SourceManifest{},
			errors.New("whole-repository publication is in progress")
	}
	whole, err := ReadWholeManifestContext(ctx, indexDir, repository, revisions)
	if err != nil {
		return repositoryindex.SearchManifest{}, repositoryindex.SourceManifest{}, err
	}
	search, err := repositoryindex.ReadSearchManifestContext(ctx, indexDir, repository)
	if err != nil {
		return repositoryindex.SearchManifest{}, repositoryindex.SourceManifest{}, err
	}
	source, err := repositoryindex.ReadSourceManifestContext(ctx, indexDir, repository)
	if err != nil {
		return repositoryindex.SearchManifest{}, repositoryindex.SourceManifest{}, err
	}
	if err := repositoryindex.ValidateSearchControls(
		search, source, revisions, wholePhysicalRoot(whole),
	); err != nil {
		return repositoryindex.SearchManifest{}, repositoryindex.SourceManifest{}, err
	}
	return search, source, nil
}

// ValidateCommittedRepositorySearchGeneration permits only the prior-process
// publication marker used by startup recovery. Every v2 source/search/shard
// byte must otherwise validate before the marker can be retired.
func ValidateCommittedRepositorySearchGeneration(
	ctx context.Context,
	indexDir, repository string,
	revisions []store.IndexedRevision,
) (repositoryindex.SearchManifest, error) {
	whole, err := validateWholePublishedContext(
		ctx, indexDir, repository, revisions, true,
	)
	if err != nil {
		return repositoryindex.SearchManifest{}, err
	}
	return repositoryindex.ValidatePublished(
		ctx, indexDir, repository, revisions, wholePhysicalRoot(whole),
	)
}

func wholePhysicalRoot(manifest WholeManifest) repositoryindex.PhysicalRoot {
	root := repositoryindex.PhysicalRoot{
		Schema:         WholeManifestSchema,
		ManifestName:   WholeManifestName(manifest.Repository),
		ManifestDigest: manifest.Digest,
		Members:        make([]repositoryindex.PhysicalMember, 0, len(manifest.Members)),
	}
	for _, member := range manifest.Members {
		root.Members = append(root.Members, repositoryindex.PhysicalMember{
			Ordinal: member.Ordinal, Count: member.Count, Name: member.Name,
			ContentDigest:  member.ContentDigest,
			ContentBytes:   member.ContentBytes,
			MetadataDigest: member.MetadataDigest,
		})
	}
	return root
}

// ValidateCommittedWholePublication proves a whole publication while
// deliberately allowing a prior-process marker. Reconciliation uses it only
// to decide whether that marker can be removed.
func ValidateCommittedWholePublication(
	ctx context.Context,
	indexDir, repository string,
	revisions []store.IndexedRevision,
) (WholeManifest, error) {
	return validateWholePublishedContext(
		ctx, indexDir, repository, revisions, true,
	)
}

func validateWholePublishedContext(
	ctx context.Context,
	indexDir, repository string,
	revisions []store.IndexedRevision,
	allowPublicationMarker bool,
) (WholeManifest, error) {
	return validateWholePublishedTrusted(
		ctx, indexDir, repository, revisions, allowPublicationMarker, nil,
	)
}

// validateWholePublishedTrusted is validateWholePublishedContext with an
// optional inherited-shard trust set. Only the publishing indexer supplies
// one, for members it hard-linked from the current generation; a member whose
// path is no longer that exact inode, size and modification time is hashed.
func validateWholePublishedTrusted(
	ctx context.Context,
	indexDir, repository string,
	revisions []store.IndexedRevision,
	allowPublicationMarker bool,
	seed *WholeDeltaSeed,
) (WholeManifest, error) {
	if err := ctx.Err(); err != nil {
		return WholeManifest{}, err
	}
	if !allowPublicationMarker && IsPublishing(indexDir, repository) {
		return WholeManifest{}, errors.New(
			"whole-repository publication is in progress",
		)
	}
	manifest, err := ReadWholeManifestContext(ctx, indexDir, repository, revisions)
	if err != nil {
		return WholeManifest{}, err
	}
	expectedBranches := wholeExpectedBranches(revisions)
	for _, member := range manifest.Members {
		if err := ctx.Err(); err != nil {
			return WholeManifest{}, err
		}
		path := filepath.Join(indexDir, member.Name)
		if !seed.trustedMember(member, path) {
			contentDigest, contentBytes, err := DigestRegularFileContext(ctx, path)
			if err != nil || contentDigest != member.ContentDigest ||
				contentBytes != member.ContentBytes {
				if err != nil {
					return WholeManifest{}, err
				}
				return WholeManifest{}, fmt.Errorf(
					"whole-repository content mismatch for %q", member.Name,
				)
			}
		}
		if err := validateWholeMetaSidecar(ctx, indexDir, member, true); err != nil {
			return WholeManifest{}, err
		}
		repositories, metadata, err := index.ReadMetadataPath(path)
		if err != nil {
			return WholeManifest{}, err
		}
		if err := validateWholeRepositoryMetadata(
			repositories, repository, expectedBranches,
		); err != nil {
			return WholeManifest{}, err
		}
		metadataDigest, err := shardMetadataDigest(repositories, metadata)
		if err != nil || metadataDigest != member.MetadataDigest {
			if err != nil {
				return WholeManifest{}, err
			}
			return WholeManifest{}, fmt.Errorf(
				"whole-repository metadata mismatch for %q", member.Name,
			)
		}
	}
	return manifest, nil
}

// ValidateWholeReceipt checks the control identity, declared file identities,
// and decoded metadata without reading complete shard contents.
// Reconciliation uses this repository-local check on every pass; the search
// transition binder performs the full content-digest validation before opening
// an exact reader.
func ValidateWholeReceipt(
	indexDir, repository string,
	revisions []store.IndexedRevision,
) (WholeManifest, error) {
	if IsPublishing(indexDir, repository) {
		return WholeManifest{}, errors.New(
			"whole-repository publication is in progress",
		)
	}
	manifest, err := ReadWholeManifest(indexDir, repository, revisions)
	if err != nil {
		return WholeManifest{}, err
	}
	expectedBranches := wholeExpectedBranches(revisions)
	for _, member := range manifest.Members {
		path := filepath.Join(indexDir, member.Name)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() ||
			info.Size() != member.ContentBytes {
			return WholeManifest{}, fmt.Errorf(
				"whole-repository member %q identity mismatch",
				member.Name,
			)
		}
		if err := validateWholeMetaSidecar(
			context.Background(), indexDir, member, false,
		); err != nil {
			return WholeManifest{}, err
		}
		repositories, metadata, err := index.ReadMetadataPath(path)
		if err != nil {
			return WholeManifest{}, fmt.Errorf(
				"read whole-repository member %q metadata: %w",
				member.Name, err,
			)
		}
		if err := validateWholeRepositoryMetadata(
			repositories, repository, expectedBranches,
		); err != nil {
			return WholeManifest{}, fmt.Errorf(
				"validate whole-repository member %q metadata: %w",
				member.Name, err,
			)
		}
		metadataDigest, err := shardMetadataDigest(repositories, metadata)
		if err != nil || metadataDigest != member.MetadataDigest {
			if err != nil {
				return WholeManifest{}, fmt.Errorf(
					"digest whole-repository member %q metadata: %w",
					member.Name, err,
				)
			}
			return WholeManifest{}, fmt.Errorf(
				"whole-repository member %q metadata digest mismatch",
				member.Name,
			)
		}
	}
	return manifest, nil
}

func validateWholeManifestIdentity(
	manifest WholeManifest,
	repository string,
	revisions []store.IndexedRevision,
) error {
	if err := ValidateRevisions(revisions); err != nil {
		return err
	}
	if manifest.Schema != WholeManifestSchema ||
		manifest.DeltaBuilds < 0 ||
		manifest.Repository != repository ||
		!slices.Equal(manifest.Revisions, revisions) ||
		len(manifest.Members) == 0 ||
		!validDigest(manifest.Digest) {
		return errors.New("whole-repository manifest identity mismatch")
	}
	digest, err := WholeManifestDigest(manifest)
	if err != nil || digest != manifest.Digest {
		return errors.New("whole-repository manifest digest mismatch")
	}
	names := make(map[string]bool, len(manifest.Members))
	var previousName string
	for ordinal, member := range manifest.Members {
		if member.Ordinal != ordinal ||
			member.Count != len(manifest.Members) ||
			filepath.Base(member.Name) != member.Name ||
			filepath.Ext(member.Name) != ".zoekt" ||
			!validWholeShardName(repository, member.Name, ordinal) ||
			!validDigest(member.ContentDigest) ||
			member.ContentBytes <= 0 ||
			!validDigest(member.MetadataDigest) ||
			(member.MetaDigest == "") != (member.MetaBytes == 0) ||
			(member.MetaDigest != "" && !validDigest(member.MetaDigest)) ||
			member.MetaBytes < 0 || member.MetaBytes > maxWholeMetaBytes ||
			names[member.Name] ||
			(ordinal > 0 && member.Name <= previousName) {
			return errors.New(
				"whole-repository manifest member identity mismatch",
			)
		}
		names[member.Name] = true
		previousName = member.Name
	}
	return nil
}

// maxWholeMetaBytes bounds one zoekt sidecar. It carries one repository's
// metadata plus the cumulative tombstoned paths; compaction forces a full
// build long before this bound.
const maxWholeMetaBytes int64 = 256 << 20

// validateWholeMetaSidecar binds a declared sidecar's bytes (or, when hash is
// false, its regular-file size) and refuses an undeclared sidecar: zoekt
// would otherwise read unbound metadata and tombstones for the shard.
func validateWholeMetaSidecar(
	ctx context.Context,
	directory string,
	member WholeShardMember,
	hash bool,
) error {
	path := filepath.Join(directory, member.MetaName())
	if member.MetaDigest == "" {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return err
			}
			return fmt.Errorf(
				"whole-repository member %q has an undeclared metadata sidecar",
				member.Name,
			)
		}
		return nil
	}
	if !hash {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() != member.MetaBytes {
			return fmt.Errorf(
				"whole-repository member %q metadata sidecar identity mismatch",
				member.Name,
			)
		}
		return nil
	}
	digest, size, err := DigestRegularFileContext(ctx, path)
	if err != nil {
		return err
	}
	if digest != member.MetaDigest || size != member.MetaBytes {
		return fmt.Errorf(
			"whole-repository member %q metadata sidecar mismatch", member.Name,
		)
	}
	return nil
}

func validateWholeRepositoryMetadata(
	repositories []*zoekt.Repository,
	repository string,
	expectedBranches []zoekt.RepositoryBranch,
) error {
	if len(repositories) != 1 ||
		repositories[0].Name != repository ||
		!slices.Equal(repositories[0].Branches, expectedBranches) {
		return errors.New(
			"whole-repository staged shard metadata mismatch",
		)
	}
	if strings.TrimSpace(
		repositories[0].Metadata["phebs.analysis_unit"],
	) != "" {
		return errors.New(
			"whole-repository staged shard carries focused metadata",
		)
	}
	return nil
}

func wholeExpectedBranches(
	revisions []store.IndexedRevision,
) []zoekt.RepositoryBranch {
	expected := make([]zoekt.RepositoryBranch, 0, len(revisions))
	for _, revision := range revisions {
		expected = append(expected, zoekt.RepositoryBranch{
			Name: revision.Branch, Version: revision.Commit,
		})
	}
	return expected
}
