//go:build postgresintegration

package postgres

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPostgresPermissionReplacement(t *testing.T) {
	ctx := t.Context()
	cfg := ownerConfig(t, "phebs_acl")
	cfg.Postgres.MaxConns = 5
	if err := migrate(ctx, cfg, migrations[:7]); err != nil {
		t.Fatal(err)
	}
	if db, err := openPool(ctx, cfg); db != nil || !errors.Is(err, errSchema) {
		t.Fatal("pre-permission schema accepted")
	}
	if err := Migrate(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	db := openOwner(t, cfg, dir)
	const repo = "github.com/acme/private"
	if err := db.SetRepoPermissions(ctx, repo, []string{"host:orphan"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("grant without a repository")
	}
	if err := db.UpsertRepo(ctx, store.Repo{Name: repo}); err != nil {
		t.Fatal(err)
	}
	wide := []string{"host:a", "host:b", "host:c"}
	narrow := []string{"host:a"}
	replace := func(ids []string) {
		t.Helper()
		if err := db.SetRepoPermissions(ctx, repo, ids); err != nil {
			t.Fatal(err)
		}
	}
	replace([]string{" HOST:A ", "host:b", "host:c", "", "host:a"})
	check := func(t *testing.T, keys []string, want ...string) {
		t.Helper()
		names, err := db.ListPermittedRepos(ctx, keys)
		if err != nil || !slices.Equal(names, want) {
			t.Fatalf("granted repositories = %v, %v, want %v", names, err, want)
		}
	}
	check(t, []string{"HOST:A", "host:b"}, repo)
	check(t, []string{" host:a "})
	check(t, nil)

	// Read the entire set in one statement. Separate lookups by identity
	// could legitimately straddle two commits.
	read := func(t *testing.T) []string {
		t.Helper()
		var got []string
		err := db.pool.QueryRow(ctx, "SELECT ARRAY(SELECT identity FROM phebs.repo_permission WHERE repo=$1 ORDER BY identity)", repo).Scan(&got)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if !slices.Equal(read(t), wide) {
		t.Fatal("initial ACL not normalized")
	}
	t.Run("concurrent shrink and replacement", func(t *testing.T) {
		var writers sync.WaitGroup
		start := make(chan struct{})
		for _, set := range [][]string{wide, narrow} {
			writers.Go(func() {
				<-start
				for range 30 {
					if err := db.SetRepoPermissions(ctx, repo, set); err != nil {
						t.Error(err)
						return
					}
				}
			})
		}
		defer writers.Wait()
		close(start)
		for range 80 {
			if got := read(t); !slices.Equal(got, wide) && !slices.Equal(got, narrow) {
				t.Fatalf("partial ACL: %v", got)
			}
			check(t, []string{"host:a"}, repo)
		}
	})
	replace(wide)
	t.Run("replacement permits concurrent current job foreign key", func(t *testing.T) {
		tx, err := db.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		// Keep the foreign key's key-share lock until replacement finishes.
		if _, err := tx.Exec(ctx, `WITH j AS (
            INSERT INTO phebs.job(kind,target,created_at) VALUES ('indexing_job',$1,ARRAY[1,0])
            RETURNING kind,id,created_at)
            INSERT INTO phebs.current_job(repo,kind,id,created_at) SELECT $1,kind,id,created_at FROM j`, repo); err != nil {
			t.Fatal(err)
		}
		bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if err := db.SetRepoPermissions(bounded, repo, narrow); err != nil {
			t.Fatalf("replacement blocked by job: %v", err)
		}
	})
	check(t, []string{"host:b", "host:c"})
	c, err := poolConfig(cfg, migrator)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.ConnectConfig(ctx, c.ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer closeSession(admin)
	exec := func(sql string) {
		t.Helper()
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	// Revoke both DML privileges to detect even a redundant DELETE.
	replace(wide)
	exec("REVOKE INSERT,DELETE ON phebs.repo_permission FROM phebs_runtime")
	replace([]string{"HOST:C", " host:A ", "host:b", "host:c", ""})
	check(t, wide, repo)
	exec("GRANT INSERT,DELETE ON phebs.repo_permission TO phebs_runtime")
	replace(narrow)
	// Fail the insert after the delete. The previous grant must survive.
	exec("REVOKE INSERT ON phebs.repo_permission FROM phebs_runtime")
	if err := db.SetRepoPermissions(ctx, repo, []string{"host:other"}); !errors.Is(err, errRepository) {
		t.Fatal("expected classified replacement failure")
	}
	exec("GRANT INSERT ON phebs.repo_permission TO phebs_runtime")
	if !slices.Equal(read(t), narrow) {
		t.Fatal("failed replacement changed grants")
	}
	exec("REVOKE SELECT ON phebs.repo_permission FROM phebs_runtime")
	if err := db.SetRepoPermissions(ctx, repo, wide); !errors.Is(err, errRepository) {
		t.Fatal("failed comparison must abort replacement")
	}
	if names, err := db.ListPermittedRepos(ctx, narrow); err == nil || names != nil {
		t.Fatal("failed read returned grants or hid the error")
	}
	exec("GRANT SELECT ON phebs.repo_permission TO phebs_runtime")
	if !slices.Equal(read(t), narrow) {
		t.Fatal("failed comparison changed grants")
	}
	if err := db.Close(ctx); err != nil {
		t.Fatal(err)
	}
	db = openOwner(t, cfg, dir)
	check(t, narrow, repo)
	if err := db.DeleteRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertRepo(ctx, store.Repo{Name: repo}); err != nil {
		t.Fatal(err)
	}
	check(t, wide)
	replace(wide)
	if err := db.DeleteRepoPermissions(ctx, repo); err != nil {
		t.Fatal(err)
	}
	check(t, wide)
	exec("REVOKE INSERT,DELETE ON phebs.repo_permission FROM phebs_runtime")
	replace(nil)
	exec("GRANT INSERT,DELETE ON phebs.repo_permission TO phebs_runtime")
	replace(narrow)

	// End ownership after the driver receives a matching row, before the
	// caller can use it. No timing or external server restart is needed.
	admitted, err := db.Admit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(admitted)
	cancel()
	if _, err := db.AuthStats(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled authentication: %v", err)
	}
	admitted, err = db.Admit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hook := func(onRows func()) {
		t.Helper()
		config := db.pool.Config()
		config.ConnConfig.Tracer = loseGrantOwner{onRows}
		pool, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		db.pool.Close()
		db.pool = pool
	}
	hook(db.owner.cancel)
	if names, err := db.ListPermittedRepos(admitted, narrow); !errors.Is(err, ErrOwnerLost) || names != nil {
		t.Fatalf("grant read after owner loss = %v, %v", names, err)
	}
	if _, err := db.AuthStats(admitted); !errors.Is(err, ErrOwnerLost) {
		t.Fatalf("authentication after owner loss: %v", err)
	}
	if err := db.Close(ctx); err != nil {
		t.Fatal(err)
	}
	db = openOwner(t, cfg, dir)
	admitted, err = db.Admit(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Disconnect the real owner after receiving the matching row. The
	// idle watcher need not have noticed yet. A successor can acquire the
	// advisory lock and advance the epoch while the old pool is still open.
	control, err := pgx.ConnectConfig(ctx, db.pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer closeSession(control)
	var next *Store
	hook(func() {
		var stopped bool
		err := control.QueryRow(ctx, `SELECT pg_terminate_backend(pid,5000) FROM pg_locks
 WHERE locktype='advisory' AND granted AND database=(SELECT oid FROM pg_database WHERE datname=current_database())
 AND classid=0 AND objid=$1 AND objsubid=1`, ownershipLock).Scan(&stopped)
		if err != nil || !stopped {
			t.Fatalf("disconnect owner: %v", err)
		}
		successor := t.TempDir()
		if err := bindDirectory(successor, db.owner.id, 0); err != nil {
			t.Fatal(err)
		}
		next = openOwner(t, cfg, successor)
	})
	names, err := db.ListPermittedRepos(admitted, narrow)
	if next == nil || next.owner.epoch != db.owner.epoch+1 {
		t.Fatal("missing successor")
	}
	if !errors.Is(err, ErrOwnerLost) || names != nil {
		t.Fatalf("replaced owner returned grants: %v, %v", names, err)
	}
	if err := db.DeleteRepoPermissions(admitted, repo); !errors.Is(err, ErrOwnerLost) {
		t.Fatalf("obsolete grant write: %v", err)
	}
	names, err = next.ListPermittedRepos(ctx, narrow)
	if err != nil || !slices.Equal(names, []string{repo}) {
		t.Fatalf("successor grants: %v, %v", names, err)
	}
}

type loseGrantOwner struct{ afterRows func() }
type grantQuery struct{}

func (loseGrantOwner) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, grantQuery{}, strings.Contains(data.SQL, "FROM phebs.repo_permission"))
}

func (tr loseGrantOwner) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(grantQuery{}) == true && data.Err == nil && data.CommandTag.RowsAffected() == 1 {
		tr.afterRows()
	}
}
