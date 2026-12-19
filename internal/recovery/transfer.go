package recovery

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/bmeddeb/phebs/internal/store"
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

// WithTransferSource requires a verified v9 manifest and a held offline
// lock. Compare a fresh export before opening the clone through the store,
// which applies schema migrations. Never return child output or credentials.
func WithTransferSource(ctx context.Context, source, target string, m Manifest, visit func(*store.Surreal) error) (retErr error) {
	if m.Schema != ManifestSchema || len(m.Inventory) != 6 || m.Inventory[0].Path != DatabaseName {
		return errOfflineCopy
	}
	dir, err := os.MkdirTemp(target, ".phebs-transfer-")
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
