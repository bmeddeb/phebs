//go:build postgresintegration

package postgres

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/focusedindex"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

func TestPostgresBackupSnapshot(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cfg := ownerConfig(t, "phebs_backup")
	cfg.Postgres.MaxConns = 1
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(Migrate(ctx, cfg))
	dir := t.TempDir()
	db, err := OpenServer(ctx, cfg, dir, "test")
	must(err)
	defer func() { must(db.Close(context.Background())) }()
	idx := filepath.Join(dir, "index")
	unlocked := func() {
		t.Helper()
		short, stop := context.WithTimeout(ctx, 2*time.Second)
		defer stop()
		release, err := focusedindex.AcquireMutationLock(short, idx)
		must(err)
		release()
		if db.pool.Stat().AcquiredConns() != 0 {
			t.Fatal("worker connection retained")
		}
	}
	const repo = "example.invalid/source"
	must(db.UpsertRepo(ctx, store.Repo{Name: repo}))
	must(db.SetRepoPermissions(ctx, repo, []string{"before"}))

	locked := func() {
		t.Helper()
		blocked, stop := context.WithTimeout(ctx, 150*time.Millisecond)
		defer stop()
		if release, err := focusedindex.AcquireMutationLock(blocked, idx); err == nil {
			release()
			t.Fatal("index publication crossed backup lock")
		} else if blocked.Err() == nil {
			t.Fatal(err)
		}
	}
	export := func(work context.Context, validate func(ArchiveView, []store.ServiceRuntimeSelector) error, capture func([]store.ServiceRuntimeSelector) error) error {
		t.Helper()
		src, err := ExportArchive(work, cfg, dir, "test", io.Discard, validate, capture)
		if err == nil && (!src.Valid() || src.Installation != db.owner.id || src.Epoch != db.owner.epoch) {
			t.Fatal("wrong backup identity")
		}
		return err
	}
	const grantSQL = "SELECT identity FROM phebs.repo_permission WHERE repo=$1"
	var conn *pgx.Conn
	var copied bool
	must(export(ctx, func(view ArchiveView, _ []store.ServiceRuntimeSelector) error {
		conn = view.tx.Conn()
		var statement, idle, isolation, readOnly string
		must(view.tx.QueryRow(ctx, `SELECT current_setting('statement_timeout'),
          current_setting('idle_in_transaction_session_timeout'),current_setting('transaction_isolation'),
          current_setting('transaction_read_only')`).Scan(&statement, &idle, &isolation, &readOnly))
		if statement != "0" || idle != "0" || isolation != "repeatable read" || readOnly != "on" {
			t.Fatalf("unexpected export settings: %s %s %s %s", statement, idle, isolation, readOnly)
		}
		locked()
		// The only worker slot stays available for unrelated writes.
		must(db.SetRepoPermissions(ctx, repo, []string{"after"}))
		var grant string
		must(view.tx.QueryRow(ctx, grantSQL, repo).Scan(&grant))
		if grant != "before" {
			t.Fatal("snapshot saw a later grant")
		}
		// Keep the copy phase longer than this transaction's idle budget.
		_, err := view.tx.Exec(ctx, "SET LOCAL idle_in_transaction_session_timeout = '50ms'")
		return err
	}, func(_ []store.ServiceRuntimeSelector) error {
		if conn == nil || conn.PgConn().TxStatus() != 'I' {
			t.Fatal("snapshot still open during file copy")
		}
		locked()
		copied = true
		var timeout string
		must(conn.QueryRow(ctx, "SHOW statement_timeout").Scan(&timeout))
		if timeout != "10s" {
			t.Fatalf("session timeout after commit: %q", timeout)
		}
		return nil
	}))
	if !copied {
		t.Fatal("missing file capture")
	}
	unlocked()
	var grant string
	must(db.pool.QueryRow(ctx, grantSQL, repo).Scan(&grant))
	if grant != "after" {
		t.Fatal("live grant lost")
	}

	valid := func(ArchiveView, []store.ServiceRuntimeSelector) error { return nil }
	copyFiles := func([]store.ServiceRuntimeSelector) error { return nil }
	worker, err := db.pool.Acquire(ctx)
	must(err)
	short, stop := context.WithTimeout(ctx, 2*time.Second)
	err = export(short, valid, copyFiles)
	stop()
	worker.Release()
	must(err)
	unlocked()

	sentinel := errors.New("interrupted")
	refuse := func([]store.ServiceRuntimeSelector) error {
		t.Fatal("copy after failed export")
		return nil
	}
	err = export(ctx, func(ArchiveView, []store.ServiceRuntimeSelector) error { return sentinel }, refuse)
	if !errors.Is(err, sentinel) {
		t.Fatalf("validation failure: %v", err)
	}
	unlocked()
	err = export(ctx, valid, func([]store.ServiceRuntimeSelector) error { return sentinel })
	if !errors.Is(err, sentinel) {
		t.Fatalf("staging failure: %v", err)
	}
	unlocked()
	aborted, abort := context.WithCancel(ctx)
	defer abort()
	err = export(aborted, func(ArchiveView, []store.ServiceRuntimeSelector) error { abort(); return nil }, refuse)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled backup: %v", err)
	}
	unlocked()

	adminConfig, err := poolConfig(cfg, migrator)
	must(err)
	admin, err := pgx.ConnectConfig(ctx, adminConfig.ConnConfig)
	must(err)
	defer closeSession(admin)
	_, err = admin.Exec(ctx, "ALTER TABLE phebs.evidence_attempt ADD COLUMN drift text")
	must(err)
	if err := export(ctx, valid, refuse); !errors.Is(err, errArchive) {
		t.Fatalf("projection drift on empty table: %v", err)
	}
	unlocked()
	_, err = admin.Exec(ctx, "ALTER TABLE phebs.evidence_attempt DROP COLUMN drift")
	must(err)
	err = export(ctx, valid, func([]store.ServiceRuntimeSelector) error { return db.Close(ctx) })
	if !errors.Is(err, ErrIdentity) {
		t.Fatalf("lost owner during file copy: %v", err)
	}
	unlocked()
}
