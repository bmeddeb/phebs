package postgres

import (
	"context"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/jackc/pgx/v5"
)

// TransferTarget is a point-in-time observation. The importer must lock and
// recheck this identity and all emptiness conditions before the first write.
type TransferTarget struct {
	Installation  string `json:"installation"`
	SchemaVersion int    `json:"schema_version"`
}

func InspectTransferTarget(ctx context.Context, cfg config.Storage) (TransferTarget, error) {
	var zero TransferTarget
	ctx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	c, err := poolConfig(cfg, migrator)
	if err != nil {
		return zero, err
	}
	c.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	conn, err := pgx.ConnectConfig(ctx, c.ConnConfig)
	if err != nil {
		return zero, failure(ctx, errConnection)
	}
	defer closeSession(conn)
	if err := c.AfterConnect(ctx, conn); err != nil {
		return zero, err
	}
	return inspectLockedTransferTarget(ctx, conn)
}

func inspectLockedTransferTarget(ctx context.Context, conn *pgx.Conn) (TransferTarget, error) {
	var zero TransferTarget
	id, epoch, err := lockInstallation(ctx, conn)
	if err != nil {
		return zero, err
	}
	if epoch != 0 {
		return zero, errPopulated
	}
	if err := refusePendingRestore(ctx, conn); err != nil {
		return zero, err
	}
	if err := checkEmptyTables(ctx, conn); err != nil {
		return zero, err
	}
	return TransferTarget{Installation: id, SchemaVersion: len(migrations)}, nil
}
