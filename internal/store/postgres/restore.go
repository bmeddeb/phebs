package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/jackc/pgx/v5"
)

var ErrRestorePending = errors.New("postgresql restore incomplete: resume with the same archive and target")
var ErrAlreadyRestored = errors.New("postgresql backup already restored to this target")
var errRestore = errors.New("postgresql restore failed")
var errPopulated = errors.New("postgresql restore requires an unused migrated database")

func pendingRestore(ctx context.Context, q querier) (bool, error) {
	var pending bool
	if err := q.QueryRow(ctx, "SELECT to_regclass('phebs.restore_pending') IS NOT NULL").Scan(&pending); err != nil {
		return false, failure(ctx, errRestore)
	}
	return pending, nil
}

func refusePendingRestore(ctx context.Context, q querier) error {
	pending, err := pendingRestore(ctx, q)
	if err != nil {
		return err
	}
	if pending {
		return ErrRestorePending
	}
	return nil
}

// This receipt travels with the installed tree, so its presence alone
// cannot distinguish a completed restore from a rolled-back final commit.
func bindRestoreReceipt(dir, id, manifest, target string, create bool) error {
	digest := sha256.Sum256([]byte(id + "\x00" + manifest + "\x00" + target))
	return bindMarker(dir, ".phebs-postgres-restore", fmt.Sprintf("%x", digest), create)
}

// The caller closes the dedicated session to release the installation lock.
func lockInstallation(ctx context.Context, c *pgx.Conn) (string, int64, error) {
	var locked bool
	if err := c.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", ownershipLock).Scan(&locked); err != nil {
		return "", 0, failure(ctx, errConnection)
	}
	if !locked {
		return "", 0, ErrOwned
	}
	if err := checkSchema(ctx, c); err != nil {
		return "", 0, err
	}
	var id string
	var epoch int64
	if err := c.QueryRow(ctx, "SELECT identity::text,epoch FROM phebs.installation WHERE singleton").Scan(&id, &epoch); err != nil {
		return "", 0, failure(ctx, errRestore)
	}
	return id, epoch, nil
}

func checkEmptyTables(ctx context.Context, c *pgx.Conn) error {
	// Check the closed schema inventory, including every table normally
	// omitted on recovery. The one initial auth_setup row must be pristine.
	var checks []string
	for _, group := range [][]string{archiveTables, regeneratedTables} {
		for _, name := range group {
			if name != "auth_setup" {
				checks = append(checks, "NOT EXISTS (SELECT FROM phebs."+name+")")
			}
		}
	}
	var clean bool
	if err := c.QueryRow(ctx, `SELECT (SELECT count(*) FROM pg_tables WHERE schemaname='phebs')=$1
   AND EXISTS (SELECT FROM phebs.auth_setup WHERE singleton AND completed_at IS NULL)
   AND `+strings.Join(checks, " AND "), len(archiveTables)+len(regeneratedTables)+2).Scan(&clean); err != nil {
		return failure(ctx, errRestore)
	}
	if !clean {
		return errPopulated
	}
	return nil
}

// Only the migrator can create the quarantine record. The same installation
// lock serializes migration, runtime admission and offline restore.
func admitRestore(ctx context.Context, c *pgx.Conn, src BackupSource, manifest, target string, resume bool) (string, int64, error) {
	id, epoch, err := lockInstallation(ctx, c)
	if err != nil {
		return "", 0, err
	}
	pending, err := pendingRestore(ctx, c)
	if err != nil {
		return "", 0, err
	}
	if epoch != 0 || id == src.Installation {
		if resume && epoch > 0 && !pending && id != src.Installation &&
			bindDirectory(target, id, epoch) == nil && bindRestoreReceipt(target, id, manifest, target, false) == nil {
			return "", 0, ErrAlreadyRestored
		}
		return "", 0, errPopulated
	}
	if pending {
		if !resume {
			return "", 0, ErrRestorePending
		}
		var cursor int64
		if err := c.QueryRow(ctx, `SELECT next_page FROM phebs.restore_pending
      WHERE manifest=$1 AND target=$2 AND installation=$3 AND singleton`, manifest, target, id).Scan(&cursor); err != nil {
			return "", 0, failure(ctx, ErrRestorePending)
		}
		return id, cursor, nil
	}
	if resume {
		return "", 0, errors.New("no matching interrupted PostgreSQL restore")
	}
	if err := checkEmptyTables(ctx, c); err != nil {
		return "", 0, err
	}
	err = quarantineTarget(ctx, c, id, manifest, target)
	if err != nil {
		return "", 0, failure(ctx, errRestore)
	}
	return id, 0, nil
}

func copyArchivePage(ctx context.Context, c *pgx.Conn, table string, pos int64, n uint32, page []byte) error {
	err := pgx.BeginFunc(ctx, c, func(tx pgx.Tx) error {
		if table == "auth_setup" {
			if _, err := tx.Exec(ctx, "DELETE FROM phebs.auth_setup WHERE singleton AND completed_at IS NULL"); err != nil {
				return err
			}
		}
		columns := ""
		if table == "evidence_run" {
			columns = "(" + runColumns + ")"
		}
		stream := io.MultiReader(strings.NewReader(copyPrefix), bytes.NewReader(page), strings.NewReader("\xff\xff"))
		tag, err := tx.Conn().PgConn().CopyFrom(ctx, stream, "COPY phebs."+table+columns+" FROM STDIN (FORMAT binary)")
		if err != nil || tag.RowsAffected() != int64(n) {
			return errRestore
		}
		tag, err = tx.Exec(ctx, "UPDATE phebs.restore_pending SET next_page=next_page+1 WHERE next_page=$1", pos)
		if err != nil || tag.RowsAffected() != 1 {
			return errRestore
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("restore %s page %d: %w", table, pos, failure(ctx, errRestore))
	}
	return nil
}

// RestoreArchive imports only fixed, data-only frames. An interrupted page
// rolls back with its cursor. The caller installs verified files while the
// target still refuses all runtime sessions.
func RestoreArchive(ctx context.Context, cfg config.Storage, src BackupSource, manifest, target, stage string, resume bool, in io.Reader, install func(ArchiveView) error) error {
	if !src.Valid() || manifest == "" || !filepath.IsAbs(target) || install == nil {
		return errArchive
	}
	config, err := poolConfig(cfg, migrator)
	if err != nil {
		return err
	}
	conn, err := pgx.ConnectConfig(ctx, config.ConnConfig)
	if err != nil {
		return failure(ctx, errConnection)
	}
	defer closeSession(conn)
	if err := config.AfterConnect(ctx, conn); err != nil {
		return err
	}
	id, cursor, err := admitRestore(ctx, conn, src, manifest, target, resume)
	if err != nil {
		return err
	}
	// The migrator connection is dedicated to this offline import. COPY and
	// the final proof checks can exceed the ordinary request timeout.
	if _, err := conn.Exec(ctx, "SET statement_timeout = '15min'"); err != nil {
		return failure(ctx, errRestore)
	}
	if err := bindDirectory(stage, id, 0); err != nil {
		return err
	}
	if err := bindRestoreReceipt(stage, id, manifest, target, true); err != nil {
		return err
	}
	if info, err := os.Lstat(filepath.Join(target, identityFile)); err == nil {
		if !resume || !info.Mode().IsRegular() || bindDirectory(target, id, 1) != nil {
			return ErrIdentity
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return ErrIdentity
	}
	pages, err := walkArchive(ctx, in, src, func(table string, pos int64, n uint32, body []byte) error {
		if pos < cursor {
			return nil
		}
		return copyArchivePage(ctx, conn, table, pos, n, body)
	})
	if err != nil {
		return err
	}
	if pages < cursor {
		return errArchive
	}
	// Both the checkpoint and identity transition commit with removal of the
	// quarantine. If publication won but this commit did not, resume verifies
	// the installed tree before retrying this final transition.
	var localErr error
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL idle_in_transaction_session_timeout = '15min'"); err != nil {
			return err
		}
		var valid bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM phebs.restore_pending WHERE next_page=$1)
       AND NOT EXISTS(SELECT FROM phebs.job WHERE lease<>'' OR status IN ('claimed','running'))
       AND NOT EXISTS(SELECT FROM phebs.proof_bundle b CROSS JOIN LATERAL unnest(b.run_ids) r(id)
         WHERE NOT EXISTS(SELECT FROM phebs.evidence_pin p WHERE p.proof_id=b.id AND p.run_id=r.id))`, pages).Scan(&valid); err != nil || !valid {
			return errRestore
		}
		localErr = install(ArchiveView{tx})
		if localErr != nil {
			return localErr
		}
		tag, err := tx.Exec(ctx, "UPDATE phebs.installation SET epoch=1 WHERE singleton AND epoch=0 AND identity::text=$1", id)
		if err != nil || tag.RowsAffected() != 1 {
			return errRestore
		}
		_, err = tx.Exec(ctx, "DROP TABLE phebs.restore_pending")
		return err
	})
	if localErr != nil {
		return localErr
	}
	if err != nil {
		return failure(ctx, errRestore)
	}
	return nil
}

func quarantineTarget(ctx context.Context, c *pgx.Conn, id, manifest, target string) error {
	return pgx.BeginFunc(ctx, c, func(tx pgx.Tx) error {
		// Rollback must not release a source until this barrier survives a crash.
		if _, err := tx.Exec(ctx, `SET LOCAL synchronous_commit = on; CREATE TABLE phebs.restore_pending(
        singleton boolean PRIMARY KEY CHECK(singleton), manifest text NOT NULL,
        target text NOT NULL, installation text NOT NULL, next_page bigint NOT NULL CHECK(next_page>=0))`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "INSERT INTO phebs.restore_pending VALUES(true,$1,$2,$3,0)", manifest, target, id)
		return err
	})
}
