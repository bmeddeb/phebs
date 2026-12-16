//go:build postgresintegration

package postgres

import (
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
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
	replace(narrow)
	check(t, []string{"host:b", "host:c"})
	// Fail the INSERT after DELETE has succeeded, without affecting any
	// other test database. The original grant must survive rollback.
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
	exec("REVOKE INSERT ON phebs.repo_permission FROM phebs_runtime")
	if err := db.SetRepoPermissions(ctx, repo, []string{"host:other"}); !errors.Is(err, errRepository) {
		t.Fatal("expected classified replacement failure")
	}
	exec("GRANT INSERT ON phebs.repo_permission TO phebs_runtime")
	if !slices.Equal(read(t), narrow) {
		t.Fatal("failed replacement changed grants")
	}
	exec("REVOKE SELECT ON phebs.repo_permission FROM phebs_runtime")
	if names, err := db.ListPermittedRepos(ctx, narrow); err == nil || names != nil {
		t.Fatal("failed read returned grants or hid the error")
	}
	exec("GRANT SELECT ON phebs.repo_permission TO phebs_runtime")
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
}
