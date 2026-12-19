package postgres

import (
	"context"
	"errors"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/jackc/pgx/v5"
)

// Install is nil for a rehearsal. Under both ownership locks it must
// durably fence the source and install the verified directory in that order.
type TransferCutover struct {
	Binding, Target, Stage string
	Validate               func(ArchiveView) error
	Install                func() error
}

func commitTransfer(ctx context.Context, tx pgx.Tx, id string, cut TransferCutover) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := cut.Install(); err != nil {
		return failure(ctx, errors.New("offline transfer installation failed, check quarantine before rollback"))
	}
	// After file installation finish the epoch, quarantine removal and
	// commit as a unit even if the caller cancels. Bound a stalled server.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), startupTimeout)
	defer cancel()
	tag, err := tx.Exec(ctx, `UPDATE phebs.installation SET epoch=1 WHERE singleton AND identity::text=$1 AND epoch=0
 AND EXISTS(SELECT FROM phebs.restore_pending WHERE singleton AND installation=$1 AND manifest=$2 AND target=$3 AND next_page=0)`, id, cut.Binding, cut.Target)
	if err != nil || tag.RowsAffected() != 1 {
		return failure(ctx, errTransfer)
	}
	if _, err := tx.Exec(ctx, "DROP TABLE phebs.restore_pending"); err != nil {
		return failure(ctx, errTransfer)
	}
	if err := tx.Commit(ctx); err != nil {
		return errors.New("transfer commit uncertain, keep both installations stopped and check the target epoch")
	}
	return nil
}

// RollbackOffline invalidates the target before releasing the source. A
// failed or interrupted rollback can repeat this step. No database or
// installed file is deleted. Runtime admission increments epoch beyond 1.
func RollbackOffline(ctx context.Context, cfg config.Storage, expected, binding, target string, release func() error) error {
	c, err := poolConfig(cfg, migrator)
	if err != nil {
		return err
	}
	conn, err := pgx.ConnectConfig(ctx, c.ConnConfig)
	if err != nil {
		return failure(ctx, errConnection)
	}
	defer closeSession(conn)
	if err := c.AfterConnect(ctx, conn); err != nil {
		return err
	}
	id, epoch, err := lockInstallation(ctx, conn)
	if err != nil {
		return err
	}
	if id != expected {
		return ErrIdentity
	}
	if epoch > 1 {
		return errors.New("rollback refused after PostgreSQL runtime admission")
	}
	pending, err := pendingRestore(ctx, conn)
	if err != nil {
		return err
	}
	if pending {
		var match bool
		if err := conn.QueryRow(ctx, `SELECT EXISTS(SELECT FROM phebs.restore_pending WHERE singleton AND manifest=$1 AND target=$2 AND installation=$3 AND next_page=0)`, binding, target, id).Scan(&match); err != nil || !match {
			return ErrRestorePending
		}
	} else {
		if epoch != 1 || bindDirectory(target, id, epoch) != nil || bindRestoreReceipt(target, id, binding, target, false) != nil {
			return ErrIdentity
		}
		if err := quarantineTarget(ctx, conn, id, binding, target); err != nil {
			return failure(ctx, errTransfer)
		}
	}
	return release()
}
