//go:build postgresintegration

package postgres

import (
	"context"
	"errors"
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
	db := openOwner(t, cfg, dir)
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

	readGrant := func(snapshot string) (string, error) {
		tx, err := db.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			return "", err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if snapshot != "" {
			if _, err := tx.Exec(ctx, "SET TRANSACTION SNAPSHOT $1", pgx.QueryExecModeSimpleProtocol, snapshot); err != nil {
				return "", err
			}
		}
		var grant string
		err = tx.QueryRow(ctx, "SELECT identity FROM phebs.repo_permission WHERE repo=$1", repo).Scan(&grant)
		return grant, err
	}
	var token string
	must(db.WithBackupSnapshot(ctx, func(work context.Context, src BackupSource, snapshot string) error {
		if !src.Valid() || src.Installation != db.owner.id || src.Epoch != db.owner.epoch {
			t.Fatal("wrong backup identity")
		}
		token = snapshot
		blocked, stop := context.WithTimeout(work, 100*time.Millisecond)
		defer stop()
		if release, err := focusedindex.AcquireMutationLock(blocked, idx); err == nil {
			release()
			t.Fatal("index publication crossed backup lock")
		} else if blocked.Err() == nil {
			t.Fatal(err)
		}
		// The only worker connection remains available for unrelated writes.
		must(db.SetRepoPermissions(work, repo, []string{"after"}))
		grant, err := readGrant(snapshot)
		must(err)
		if grant != "before" {
			t.Fatal("snapshot saw a later grant")
		}
		return nil
	}))
	unlocked()
	if _, err := readGrant(token); err == nil {
		t.Fatal("snapshot still importable")
	}
	grant, err := readGrant("")
	must(err)
	if grant != "after" {
		t.Fatal("live grant lost")
	}

	// An exhausted worker pool must not prevent opening or confirming
	// the dedicated snapshot while holding the publication lock.
	worker, err := db.pool.Acquire(ctx)
	must(err)
	short, stop := context.WithTimeout(ctx, 2*time.Second)
	err = db.WithBackupSnapshot(short, func(context.Context, BackupSource, string) error { return nil })
	stop()
	worker.Release()
	must(err)
	unlocked()

	sentinel := errors.New("copy interrupted")
	err = db.WithBackupSnapshot(ctx, func(context.Context, BackupSource, string) error { return sentinel })
	if !errors.Is(err, sentinel) {
		t.Fatalf("staging failure: %v", err)
	}
	unlocked()
	aborted, abort := context.WithCancel(ctx)
	defer abort()
	err = db.WithBackupSnapshot(aborted, func(context.Context, BackupSource, string) error { abort(); return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled backup: %v", err)
	}
	unlocked()

	err = db.WithBackupSnapshot(ctx, func(work context.Context, _ BackupSource, _ string) error {
		db.owner.cancel()
		<-work.Done()
		return work.Err()
	})
	if !errors.Is(err, ErrOwnerLost) {
		t.Fatalf("lost owner: %v", err)
	}
	unlocked()
}
