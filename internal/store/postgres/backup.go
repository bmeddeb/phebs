package postgres

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/bmeddeb/phebs/internal/focusedindex"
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

// WithBackupSnapshot holds the publication lock and a repeatable-read snapshot
// until stage returns. Stage must finish importing the transient snapshot and
// copying files before returning. Publish only after this method succeeds.
func (s *Store) WithBackupSnapshot(ctx context.Context, stage func(context.Context, BackupSource, string) error) error {
	if stage == nil {
		return errBackupSnapshot
	}
	if err := s.Ready(ctx); err != nil {
		return err
	}
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.owner.ctx, cancel)
	defer stop()
	err := s.stageBackup(work, stage)
	if s.owner.ctx.Err() != nil {
		return ErrOwnerLost
	}
	if err != nil {
		return err
	}
	return ctx.Err()
}

func (s *Store) stageBackup(ctx context.Context, stage func(context.Context, BackupSource, string) error) error {
	release, err := focusedindex.AcquireBackupLock(ctx, filepath.Join(s.owner.dir, "index"))
	if err != nil {
		return err
	}
	defer release()

	// Do not take the only worker slot on a single-connection installation.
	cfg := s.pool.Config()
	conn, err := pgx.ConnectConfig(ctx, cfg.ConnConfig)
	if err != nil {
		return failure(ctx, errConnection)
	}
	defer closeSession(conn)
	if err := cfg.AfterConnect(ctx, conn); err != nil {
		return failure(ctx, errConnection)
	}
	tx, src, snapshot, err := beginSnapshot(ctx, conn)
	if err != nil {
		return err
	}
	if src.Installation != s.owner.id || src.Epoch != s.owner.epoch {
		return ErrOwnerLost
	}
	if err := stage(ctx, src, snapshot); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return failure(ctx, errBackupSnapshot)
	}
	// Use a fresh statement outside the snapshot. Waiting for a worker
	// here could deadlock a publisher waiting on the same filesystem lock.
	return s.probeOwnership(ctx, conn)
}

func beginSnapshot(ctx context.Context, conn *pgx.Conn) (pgx.Tx, BackupSource, string, error) {
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, BackupSource{}, "", failure(ctx, errBackupSnapshot)
	}
	// Export can outlive the ordinary 15s idle limit. Connection close on
	// any failure rolls back this read-only transaction and drops the token.
	if _, err := tx.Exec(ctx, "SET LOCAL idle_in_transaction_session_timeout = '15min'"); err != nil {
		return nil, BackupSource{}, "", failure(ctx, errBackupSnapshot)
	}
	var src BackupSource
	var snapshot string
	if err := tx.QueryRow(ctx, `SELECT v.version,i.identity::text,i.epoch,pg_export_snapshot()
        FROM phebs.schema_version v CROSS JOIN phebs.installation i
        WHERE v.singleton AND i.singleton`).Scan(&src.SchemaVersion, &src.Installation, &src.Epoch, &snapshot); err != nil {
		return nil, BackupSource{}, "", failure(ctx, errBackupSnapshot)
	}
	if !src.Valid() || snapshot == "" {
		return nil, BackupSource{}, "", errBackupSnapshot
	}

	return tx, src, snapshot, nil
}
