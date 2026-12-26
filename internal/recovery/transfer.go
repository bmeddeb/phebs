package recovery

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/lifecycle"
	"github.com/bmeddeb/phebs/internal/relationshippublication"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
)

var errOfflineCopy = errors.New("cannot verify private copy of stopped SurrealDB source")

// The caller holds the offline owner lock. Never start a storage engine on
// the original files, even for a read. Startup can replay the WAL.
func copyOfflineFile(ctx context.Context, from, to string) error {
	named, err := os.Lstat(from)
	if err != nil || !named.Mode().IsRegular() {
		return errOfflineCopy
	}
	in, err := openRecoveryRegular(from)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	before, err := in.Stat()
	if err != nil || !os.SameFile(named, before) {
		return errOfflineCopy
	}
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, contextReader{ctx, in})
	if err = errors.Join(err, out.Close()); err != nil {
		return err
	}
	after, err := in.Stat()
	if err != nil || n != before.Size() || after.Size() != n || !after.ModTime().Equal(before.ModTime()) {
		return errOfflineCopy
	}
	return nil
}

func cloneOfflineSource(ctx context.Context, source, dir string) error {
	from := filepath.Join(source, "db")
	if err := filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		to := filepath.Join(dir, rel)
		if d.IsDir() {
			return os.Mkdir(to, 0700)
		}
		if !d.Type().IsRegular() {
			return errOfflineCopy
		}
		return copyOfflineFile(ctx, path, to)
	}); err != nil {
		return err
	}
	const pass = ".surreal-child-pass"
	return copyOfflineFile(ctx, filepath.Join(source, pass), filepath.Join(dir, pass))
}

// CheckTransferSpace checks a lower bound beside the target, where both
// temporary trees live. PostgreSQL data and WAL may be on another host.
func CheckTransferSpace(ctx context.Context, source, target string, m Manifest) error {
	capacity, err := lifecycle.ProbeCapacity(ctx, filepath.Dir(target))
	if err != nil {
		return errors.Join(ctx.Err(), errors.New("cannot inspect transfer scratch capacity"))
	}
	return checkScratchBytes(ctx, source, m, capacity.AvailableBytes)
}

func checkScratchBytes(ctx context.Context, source string, m Manifest, available int64) error {
	charge := func(size int64) error {
		if size < 0 || size > available {
			return errors.New("insufficient scratch space beside transfer target for cold copy, export and archives")
		}
		available -= size
		return nil
	}
	for _, a := range m.Inventory {
		if err := charge(a.Size); err != nil {
			return err
		}
	}
	count := func(path string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return errOfflineCopy
		}
		return charge(info.Size())
	}
	if err := count(filepath.Join(source, ".surreal-child-pass")); err != nil {
		return err
	}
	return filepath.WalkDir(filepath.Join(source, "db"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return errOfflineCopy
		}
		if entry.IsDir() {
			return ctx.Err()
		}
		return count(path)
	})
}

// WithTransferSource requires a verified v9 manifest and a held offline
// lock. Compare a fresh export before opening the clone through the store,
// which applies schema migrations. Never return child output or credentials.
func WithTransferSource(ctx context.Context, source, target string, m Manifest, visit func(*store.Surreal) error) (retErr error) {
	if m.Schema != ManifestSchema || !validManagedInventory(m) || m.Inventory[0].Path != DatabaseName {
		return errOfflineCopy
	}
	if _, err := verifiedManagedRevisions(source, m.Inventory); err != nil {
		return errors.New("stopped managed revisions differ from backup, take a fresh backup after quiescing writes")
	}
	dir, err := os.MkdirTemp(filepath.Dir(target), ".phebs-transfer-")
	if err != nil {
		return errOfflineCopy
	}
	defer func() {
		if os.RemoveAll(dir) != nil {
			retErr = errors.New("private transfer scratch cleanup failed")
		}
	}()
	if err := cloneOfflineSource(ctx, source, dir); err != nil {
		return errors.Join(ctx.Err(), errOfflineCopy)
	}
	rt, stop, err := store.StartLocalImport(ctx, dir)
	if err != nil {
		return errors.Join(ctx.Err(), errOfflineCopy)
	}
	defer stop()
	if rt.Surreal.SHA256 != m.Surreal.SHA256 || rt.Surreal.Version != m.Surreal.Version {
		return errOfflineCopy
	}
	path := filepath.Join(dir, DatabaseName)
	if err := runSurreal(ctx, rt.Surreal.Path, databaseExportCommand(cliEndpoint(rt.Endpoint), path)[1:], rt.Pass); err != nil {
		return errors.Join(ctx.Err(), errOfflineCopy)
	}
	sum, err := digestFile(ctx, path, m.Inventory[0].Size)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || sum != m.Inventory[0].SHA256 {
		return errors.New("stopped database differs from backup, take a fresh backup after quiescing writes")
	}
	db, err := store.Open(ctx, rt.Endpoint, "root", rt.Pass, "phebs", "phebs")
	if err != nil {
		return errors.Join(ctx.Err(), errOfflineCopy)
	}
	defer func() {
		if db.Close(context.WithoutCancel(ctx)) != nil {
			retErr = errors.New("closing transfer source failed")
		}
	}()
	return visit(db)
}

// TransferPostgres is called with the source locked and a verified v9
// inventory. Only private copies are opened by the database and repair code.
func TransferPostgres(ctx context.Context, source, backup, target string, m Manifest, cfg config.Storage, expected postgres.TransferTarget, binding string) (report *postgres.TransferReport, retErr error) {
	parent := filepath.Dir(target)
	scratch, err := os.MkdirTemp(parent, ".phebs-transfer-files-")
	if err != nil {
		return nil, errOfflineCopy
	}
	defer func() {
		if os.RemoveAll(scratch) != nil {
			retErr = errors.New("transfer artifact cleanup failed")
		}
	}()
	stage := filepath.Join(scratch, "installed")
	if err := os.Mkdir(stage, 0700); err != nil {
		return nil, errOfflineCopy
	}
	managed, err := stagePostgresInputs(ctx, backup, scratch, m.Inventory)
	if err != nil {
		return nil, errors.Join(ctx.Err(), errOfflineCopy)
	}
	if err := extractPostgresFiles(ctx, scratch, stage, managed); err != nil {
		return nil, errors.Join(ctx.Err(), errors.New("transfer artifact extraction failed"))
	}
	err = WithTransferSource(ctx, source, target, m, func(db *store.Surreal) error {
		excluded, err := db.OfflineExclusions(ctx)
		if err != nil {
			return err
		}
		before, err := db.OfflineRevisionCounts(ctx)
		if err != nil {
			return err
		}
		if _, err := db.RepairServiceCatalogV3Startup(ctx); err != nil {
			return errors.Join(ctx.Err(), errOfflineCopy)
		}
		recovered, err := relationshippublication.RecoverAll(ctx, stage, db)
		if err != nil || recovered.Invalid != 0 {
			return errors.Join(ctx.Err(), errors.New("invalid relationship generation"))
		}
		// Use native recovery order so the selected V3 snapshot survives
		// partial progress and caller revisions advance exactly once.
		if db.RestoreSelectedServiceStateV3ForRestore(ctx) != nil || clearGenerationScheduleState(ctx, db) != nil ||
			db.ClearTypedIndexForRestore(ctx) != nil || clearCallerPublicationState(ctx, db) != nil ||
			clearCandidateManifestPublications(ctx, db) != nil || clearResolverCatalogPublications(ctx, db) != nil ||
			ValidateServiceRuntimeSelections(ctx, stage, db) != nil {
			return errors.Join(ctx.Err(), errors.New("private transfer source recovery failed"))
		}
		after, err := db.OfflineRevisionCounts(ctx)
		if err != nil {
			return err
		}
		for name, count := range before {
			if after[name] > count {
				return errors.New("unexpected growth during private transfer recovery")
			}
			excluded[name] = count - after[name]
		}
		cut := postgres.TransferCutover{Target: target, Stage: stage, Binding: binding, Validate: func(v postgres.ArchiveView) error {
			return ValidateServiceRuntimeSelections(ctx, stage, v)
		}}
		if binding != "" {
			cut.Install = func() error {
				if err := store.FenceTransferSource(source, binding); err != nil {
					return err
				}
				return publishTransferFiles(ctx, stage, target, false)
			}
		}
		report, err = postgres.TransferOffline(ctx, cfg, expected, db, m.CreatedAt, cut)
		if err == nil {
			report.ExcludedRows = excluded
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return report, nil
}
