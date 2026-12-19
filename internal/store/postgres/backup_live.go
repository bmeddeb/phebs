package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"path/filepath"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/focusedindex"
	sc "github.com/bmeddeb/phebs/internal/servicecatalog"
	v3 "github.com/bmeddeb/phebs/internal/servicecatalogv3"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

// Only a fixed-size digest travels to the owner session. No connection
// information or secret values are written to a runtime descriptor.
func backupApplication(digest string) string {
	sum := sha256.Sum256([]byte(digest))
	return "phebs-" + base64.RawURLEncoding.EncodeToString(sum[:])
}

func liveSource(ctx context.Context, q querier, src BackupSource, digest string) error {
	var ok bool
	err := q.QueryRow(ctx, `SELECT EXISTS(
        SELECT FROM pg_locks l JOIN pg_stat_activity a USING(pid)
        CROSS JOIN phebs.installation i
        WHERE l.locktype='advisory' AND l.granted AND l.mode='ExclusiveLock'
        AND l.database=a.datid AND a.datname=current_database()
        AND l.classid=0 AND l.objid=$1 AND l.objsubid=1
        AND a.usename=current_user AND a.application_name=$2
        AND i.singleton AND i.identity::text=$3 AND i.epoch=$4)`,
		ownershipLock, backupApplication(digest), src.Installation, src.Epoch).Scan(&ok)
	if err != nil {
		return failure(ctx, errConnection)
	}
	if !ok {
		return ErrIdentity
	}
	return nil
}

// ExportArchive runs in the backup process. Keep the live server's owner
// session untouched and read both the export and selectors from the same tx.
func ExportArchive(ctx context.Context, cfg config.Storage, dir, digest string, w io.Writer,
	validate func(ArchiveView, []store.ServiceRuntimeSelector) error,
	capture func([]store.ServiceRuntimeSelector) error,
) (BackupSource, error) {
	c, err := poolConfig(cfg, runtimeRole)
	if err != nil {
		return BackupSource{}, err
	}
	conn, err := pgx.ConnectConfig(ctx, c.ConnConfig)
	if err != nil {
		return BackupSource{}, failure(ctx, errConnection)
	}
	defer closeSession(conn)
	if err := c.AfterConnect(ctx, conn); err != nil {
		return BackupSource{}, err
	}
	if err := checkSchema(ctx, conn); err != nil {
		return BackupSource{}, err
	}
	release, err := focusedindex.AcquireBackupLock(ctx, filepath.Join(dir, "index"))
	if err != nil {
		return BackupSource{}, err
	}
	defer release()
	tx, src, err := beginSnapshot(ctx, conn)
	if err != nil {
		return BackupSource{}, err
	}
	if err := liveSource(ctx, tx, src, digest); err != nil {
		return BackupSource{}, err
	}
	if err := bindDirectory(dir, src.Installation, src.Epoch); err != nil {
		return BackupSource{}, err
	}
	if err := writeArchive(ctx, tx, w, src); err != nil {
		return BackupSource{}, err
	}
	view := ArchiveView{tx}
	selectors, err := view.ListServiceRuntimeSelectors(ctx)
	if err != nil {
		return BackupSource{}, err
	}
	if err := validate(view, selectors); err != nil {
		return BackupSource{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return BackupSource{}, failure(ctx, errBackupSnapshot)
	}
	if err := liveSource(ctx, conn, src, digest); err != nil {
		return BackupSource{}, err
	}
	// The publication lock keeps the selected generations stable. Release
	// the snapshot before filesystem I/O, then fence any owner change
	// during capture with a fresh read before returning the archive.
	if err := capture(selectors); err != nil {
		return BackupSource{}, err
	}
	if err := liveSource(ctx, conn, src, digest); err != nil {
		return BackupSource{}, err
	}
	return src, ctx.Err()
}

// ArchiveView exposes only the service witnesses required by the existing
// cross-checks for focused and relationship generations.
type ArchiveView struct{ tx pgx.Tx }

func (v ArchiveView) ListServiceRuntimeSelectors(ctx context.Context) ([]store.ServiceRuntimeSelector, error) {
	rows, err := v.tx.Query(ctx, selectorQuery+" ORDER BY repo LIMIT $1", store.MaxServiceRuntimeSelectors+1)
	if err != nil {
		return nil, failure(ctx, errService)
	}
	all, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.ServiceRuntimeSelector, error) { return scanSelector(row) })
	if err != nil {
		return nil, failure(ctx, errService)
	}
	if len(all) > store.MaxServiceRuntimeSelectors {
		return nil, store.ErrResultLimit
	}
	return all, nil
}
func (v ArchiveView) GetServiceRuntimeSelector(ctx context.Context, repo string) (store.ServiceRuntimeSelector, error) {
	return getSelector(ctx, v.tx, repo)
}
func (v ArchiveView) ConfirmServiceRuntimeSelector(ctx context.Context, sel store.ServiceRuntimeSelector) error {
	got, err := v.GetServiceRuntimeSelector(ctx, sel.Repository)
	if err != nil {
		return err
	}
	if got != sel {
		return store.ErrConflict
	}
	return nil
}
func (v ArchiveView) GetServiceCatalog(ctx context.Context, repo string) (*sc.Publication, error) {
	return legacyCatalog(ctx, v.tx, repo, "")
}
func (v ArchiveView) GetServiceStateSummary(ctx context.Context, repo string) (*sc.RepositoryState, error) {
	summary, err := serviceSummary(ctx, v.tx, repo, legacy, 0, "")
	return &summary, err
}
func (v ArchiveView) ReadServiceCatalogV3Root(ctx context.Context, repo, digest string) (v3.Root, error) {
	return serviceRoot(ctx, v.tx, repo, digest)
}
func (v ArchiveView) GetServiceStateV3SummarySnapshot(ctx context.Context, repo string, rev uint64, digest string) (sc.RepositoryState, error) {
	return serviceSummary(ctx, v.tx, repo, segmented, rev, digest)
}
func (v ArchiveView) ValidateServiceRuntimeDatabaseTarget(ctx context.Context, repo, backend string, t store.ServiceRuntimeTarget) error {
	if err := t.Validate(backend); err != nil {
		return err
	}
	return validateServiceTarget(ctx, v.tx, repo, backend, t, false)
}
