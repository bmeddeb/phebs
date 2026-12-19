package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// BackupSource identifies the live installation. The source epoch is a
// witness only. A restore must establish fresh target ownership.
type BackupSource struct {
	SchemaVersion int    `json:"schema_version"`
	Installation  string `json:"installation"`
	Epoch         int64  `json:"epoch"`
}

func (b BackupSource) Valid() bool {
	var id pgtype.UUID
	return b.SchemaVersion == len(migrations) && b.Epoch > 0 && id.Scan(b.Installation) == nil && id.Valid && id.Bytes != [16]byte{} && id.String() == b.Installation
}

var errBackupSnapshot = errors.New("postgresql backup snapshot unavailable")

func beginSnapshot(ctx context.Context, conn *pgx.Conn) (pgx.Tx, BackupSource, error) {
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, BackupSource{}, failure(ctx, errBackupSnapshot)
	}
	// The caller's context bounds this dedicated export. SET LOCAL leaves
	// ordinary session limits in place for subsequent owner checks.
	if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = 0; SET LOCAL idle_in_transaction_session_timeout = 0"); err != nil {
		return nil, BackupSource{}, failure(ctx, errBackupSnapshot)
	}
	var src BackupSource
	if err := tx.QueryRow(ctx, `SELECT v.version,i.identity::text,i.epoch
        FROM phebs.schema_version v CROSS JOIN phebs.installation i
        WHERE v.singleton AND i.singleton`).Scan(&src.SchemaVersion, &src.Installation, &src.Epoch); err != nil {
		return nil, BackupSource{}, failure(ctx, errBackupSnapshot)
	}
	if !src.Valid() {
		return nil, BackupSource{}, errBackupSnapshot
	}

	return tx, src, nil
}
