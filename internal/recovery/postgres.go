package recovery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/bmeddeb/phebs/internal/callerpublication"
	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/focusedindex"
	"github.com/bmeddeb/phebs/internal/observationpublication"
	"github.com/bmeddeb/phebs/internal/relationshippublication"
	"github.com/bmeddeb/phebs/internal/resolvercatalog"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
	"golang.org/x/sys/unix"
)

func capturePostgresFiles(ctx context.Context, dir, stage string, selectors []store.ServiceRuntimeSelector) error {
	var search []focusedindex.ArchiveSearchGeneration
	var relationships []relationshippublication.ArchiveRelationshipGeneration
	for _, sel := range selectors {
		search = append(search, focusedindex.ArchiveSearchGeneration{Repository: sel.Repository, GenerationDigest: sel.SearchGenerationDigest})
		relationships = append(relationships, relationshippublication.ArchiveRelationshipGeneration{
			Repository: sel.Repository, GenerationDigest: sel.RelationshipGenerationDigest, RootDigest: sel.RelationshipRootDigest, V3: sel.Backend == store.ServiceRuntimeV3})
	}
	if _, err := focusedindex.CreateArchiveWithSelections(ctx, filepath.Join(dir, "index"), filepath.Join(stage, FocusedIndexName), search); err != nil {
		return err
	}
	if _, err := resolvercatalog.CreateArchiveWithReportContext(ctx, filepath.Join(dir, "resolver-catalogs"), filepath.Join(stage, ResolverCatalogName)); err != nil {
		return err
	}
	if _, err := callerpublication.CreateArchiveWithReportContext(ctx, filepath.Join(dir, "caller-leaves"), filepath.Join(stage, CallerPublicationName)); err != nil {
		return err
	}
	if _, err := observationpublication.CreateArchive(ctx, filepath.Join(dir, "observations"), filepath.Join(stage, ObservationPublicationName)); err != nil {
		return err
	}
	if _, err := relationshippublication.CreateArchiveWithSelections(ctx, dir, filepath.Join(stage, RelationshipPublicationName), relationships); err != nil {
		return err
	}
	_, err := captureManagedRevisions(dir, stage)
	return err
}

func verifyPostgresFiles(ctx context.Context, dir string, m PostgresManifest) error {
	f, err := openRecoveryRegular(filepath.Join(dir, postgresDataName))
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := postgres.VerifyArchive(ctx, f, m.Source); err != nil {
		return err
	}
	if _, err := focusedindex.VerifyArchiveWithReportContext(ctx, filepath.Join(dir, FocusedIndexName)); err != nil {
		return err
	}
	if _, err := resolvercatalog.VerifyArchiveWithReportContext(ctx, filepath.Join(dir, ResolverCatalogName)); err != nil {
		return err
	}
	if _, err := callerpublication.VerifyArchiveWithReportContext(ctx, filepath.Join(dir, CallerPublicationName)); err != nil {
		return err
	}
	if _, err := observationpublication.VerifyArchive(ctx, filepath.Join(dir, ObservationPublicationName)); err != nil {
		return err
	}
	_, err = relationshippublication.VerifyArchive(ctx, filepath.Join(dir, RelationshipPublicationName))
	return err
}

// CreatePostgres publishes only a complete, independently verified directory.
func CreatePostgres(ctx context.Context, opts BackupOptions, cfg config.Storage) (PostgresManifest, error) {
	var zero PostgresManifest
	dir, err := absoluteCleanPath("data directory", opts.DataDir)
	if err != nil {
		return zero, err
	}
	output, err := absoluteCleanPath("backup output", opts.Output)
	if err != nil {
		return zero, err
	}
	if err := requireAbsent(output, "backup output"); err != nil {
		return zero, err
	}
	parent := filepath.Dir(output)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return zero, err
	}
	stage, err := os.MkdirTemp(parent, ".phebs-backup-")
	if err != nil {
		return zero, err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	f, err := os.OpenFile(filepath.Join(stage, postgresDataName), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return zero, err
	}
	src, err := postgres.ExportArchive(ctx, cfg, dir, ConfigDigest(opts.Config), f, func(view postgres.ArchiveView, selectors []store.ServiceRuntimeSelector) error {
		return validateServiceRuntimeSelections(ctx, dir, view, selectors)
	}, func(selectors []store.ServiceRuntimeSelector) error {
		if err := f.Sync(); err != nil {
			return err
		}
		return capturePostgresFiles(ctx, dir, stage, selectors)
	})
	if err = errors.Join(err, f.Close()); err != nil {
		return zero, err
	}
	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}
	m, err := SealPostgresInventory(ctx, stage, opts.Options, src, now())
	if err != nil {
		return zero, err
	}
	if err := verifyPostgresFiles(ctx, stage, m); err != nil {
		return zero, err
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if err := publishDirectory(stage, output); err != nil {
		return zero, err
	}
	if err := syncDirectory(parent); err != nil {
		return zero, err
	}
	return m, nil
}

func extractPostgresFiles(ctx context.Context, backup, stage string, managed []byte) error {
	if err := observationpublication.RestoreArchive(ctx, filepath.Join(backup, ObservationPublicationName), filepath.Join(stage, "observations")); err != nil {
		return err
	}
	if err := focusedindex.RestoreArchiveContext(ctx, filepath.Join(backup, FocusedIndexName), filepath.Join(stage, "index")); err != nil {
		return err
	}
	if err := resolvercatalog.RestoreArchiveContext(ctx, filepath.Join(backup, ResolverCatalogName), filepath.Join(stage, "resolver-catalogs")); err != nil {
		return err
	}
	if err := callerpublication.RestoreArchiveContext(ctx, filepath.Join(backup, CallerPublicationName), filepath.Join(stage, "caller-leaves")); err != nil {
		return err
	}
	if err := relationshippublication.RestoreArchive(ctx, filepath.Join(backup, RelationshipPublicationName), stage); err != nil {
		return err
	}
	return installManagedRevisions(stage, managed)
}

// An interruption can occur between the directory rename and the database
// commit. Only accept that directory on explicit resume after comparing every
// restored file, including the new installation marker, to a fresh extraction.
func compareRestoreTrees(ctx context.Context, stage, target string) error {
	mismatch := errors.New("interrupted restore directory differs from backup")
	count := func(dir, other string) (int, error) {
		n := 0
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				return err
			}
			n++
			if other == "" {
				return nil
			}
			peer := filepath.Join(other, rel)
			info, err := os.Lstat(peer)
			if err != nil || info.Mode().Type() != d.Type() {
				return mismatch
			}
			if d.IsDir() {
				return nil
			}
			if !d.Type().IsRegular() {
				return mismatch
			}
			if rel == config.ManagedRevisionsFile {
				// The resumed target must retain both the exact bytes and
				// private file permissions of the verified staging copy.
				a, err := config.ReadManagedRevisionBytes(dir)
				if err != nil || a == nil {
					return mismatch
				}
				b, err := config.ReadManagedRevisionBytes(other)
				if err != nil || !slices.Equal(a, b) {
					return mismatch
				}
				return nil
			}
			a, err := digestFile(ctx, path, maxArtifactBytes)
			if err != nil {
				return err
			}
			b, err := digestFile(ctx, peer, maxArtifactBytes)
			if err != nil {
				return err
			}
			if a != b {
				return mismatch
			}
			return nil
		})
		return n, err
	}
	n, err := count(stage, target)
	if err != nil {
		return err
	}
	m, err := count(target, "")
	if err != nil {
		return err
	}
	if n != m {
		return mismatch
	}
	return nil
}

func installPostgresFiles(ctx context.Context, stage, target string, resume bool, view postgres.ArchiveView) error {
	if err := ValidateServiceRuntimeSelections(ctx, stage, view); err != nil {
		return err
	}
	return publishTransferFiles(ctx, stage, target, resume)
}

func publishTransferFiles(ctx context.Context, stage, target string, resume bool) error {
	if err := syncDirectory(stage); err != nil {
		return err
	}
	if err := requireEmptyOrAbsent(target); err != nil {
		if !resume {
			return err
		}
		if err := compareRestoreTrees(ctx, stage, target); err != nil {
			return err
		}
		return syncDirectory(filepath.Dir(target))
	}
	// Remove only an empty directory. An entry arriving before rmdir or a
	// competing directory arriving before exclusive rename wins the race.
	if err := unix.Rmdir(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := publishDirectory(stage, target); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(target))
}

// PostgreSQL restore and offline transfer share the publication archives.
// Transfer checks the stopped SurrealDB source separately. Keep the bounded
// revision file in memory so a later substitution cannot reach the target.
func stagePostgresInputs(ctx context.Context, backup, dir string, inventory []Artifact) ([]byte, error) {
	managed, err := verifiedManagedRevisions(backup, inventory)
	if err != nil {
		return nil, err
	}
	for _, a := range inventory {
		if a.Path == DatabaseName || a.Path == config.ManagedRevisionsFile {
			continue
		}
		if err := stagePostgresInput(ctx, backup, dir, a); err != nil {
			return nil, err
		}
	}
	return managed, nil
}

// Subsequent reads must use exactly the bytes we verified. In particular,
// a replaced input must never supply a page that a later resume will skip.
func stagePostgresInput(ctx context.Context, backup, dir string, a Artifact) error {
	in, err := openRecoveryRegular(filepath.Join(backup, a.Path))
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(filepath.Join(dir, a.Path), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(contextReader{ctx, in}, a.Size+1))
	if err = errors.Join(err, out.Close()); err != nil {
		return err
	}
	if n != a.Size || "sha256:"+hex.EncodeToString(h.Sum(nil)) != a.SHA256 {
		return errors.New("PostgreSQL archive changed during staging")
	}
	return nil
}

// RestorePostgres verifies and extracts locally before acquiring the database
// lock. Only restore to an unused database migrated by the same binary.
func RestorePostgres(ctx context.Context, opts RestoreOptions, cfg config.Storage, resume bool) (PostgresManifest, error) {
	var zero PostgresManifest
	target, err := absoluteCleanPath("data directory", opts.DataDir)
	if err != nil {
		return zero, err
	}
	backup, err := absoluteCleanPath("backup", opts.Backup)
	if err != nil {
		return zero, err
	}
	if !resume {
		if err := requireEmptyOrAbsent(target); err != nil {
			return zero, err
		}
	}
	m, err := VerifyPostgresInventory(ctx, backup, opts.Options)
	if err != nil {
		return zero, err
	}
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return zero, err
	}
	input, err := os.MkdirTemp(parent, ".phebs-input-")
	if err != nil {
		return zero, err
	}
	defer func() { _ = os.RemoveAll(input) }()
	managed, err := stagePostgresInputs(ctx, backup, input, m.Inventory)
	if err != nil {
		return zero, err
	}
	if err := verifyPostgresFiles(ctx, input, m); err != nil {
		return zero, err
	}
	stage, err := os.MkdirTemp(parent, ".phebs-restore-")
	if err != nil {
		return zero, err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	if err := extractPostgresFiles(ctx, input, stage, managed); err != nil {
		return zero, err
	}
	f, err := openRecoveryRegular(filepath.Join(input, postgresDataName))
	if err != nil {
		return zero, err
	}
	defer func() { _ = f.Close() }()
	err = postgres.RestoreArchive(ctx, cfg, m.Source, m.ManifestSHA256, target, stage, resume, f, func(view postgres.ArchiveView) error {
		return installPostgresFiles(ctx, stage, target, resume, view)
	})
	if err != nil {
		return zero, fmt.Errorf("restore PostgreSQL: %w", err)
	}
	return m, nil
}
