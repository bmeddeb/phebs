//go:build postgresintegration

package postgres

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/jackc/pgx/v5"
)

func TestPostgresBootstrap(t *testing.T) {
	port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
	if err != nil {
		t.Fatal("run make ci-postgres")
	}
	dir := os.Getenv("PHEBS_TEST_SOCKET")
	p := config.Postgres{Host: dir, Port: uint16(port), Database: "phebs_boot", MaxConns: 1}
	s := config.Storage{Backend: "postgresql", Postgres: &p}
	ctx := t.Context()
	rejected := func(want error) {
		t.Helper()
		if db, err := openPool(ctx, s); db != nil || !errors.Is(err, want) {
			t.Fatalf("invalid open returned store=%t, error=%v", db != nil, err)
		}
	}
	rejected(errSchema)
	if err := migrate(ctx, s, migrations[:1]); err != nil {
		t.Fatal(err)
	}
	rejected(errSchema)

	c, err := poolConfig(s, migrator)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.ConnectConfig(ctx, c.ConnConfig)
	if err != nil {
		t.Fatal("cannot connect to migration fixture")
	}
	defer func() { _ = admin.Close(context.Background()) }()
	exec := func(sql string) {
		t.Helper()
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("interrupted upgrade rolls back DDL and version", func(t *testing.T) {
		broken := []string{migrations[0], migrations[1] + "; SELECT pg_sleep(30)"}
		// Wait for the migration to reach the sleep after its DDL. Kill
		// only the other migration session in this disposable database.
		timed, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- migrate(timed, s, broken) }()
		for {
			var stopped bool
			err := admin.QueryRow(timed, `SELECT COALESCE(bool_or(pg_terminate_backend(pid)),false)
                FROM pg_stat_activity WHERE datname=current_database() AND usename=current_user
                AND pid<>pg_backend_pid() AND wait_event='PgSleep'
                AND query LIKE '%CREATE TABLE phebs.installation%'`).Scan(&stopped)
			if err != nil {
				t.Fatal("migration did not reach interruption point")
			}
			if stopped {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := <-done; !errors.Is(err, errMigration) {
			t.Fatalf("interrupted upgrade: %v", err)
		}
		var rolledBack bool
		err := admin.QueryRow(ctx, `SELECT version=1 AND to_regclass('phebs.installation') IS NULL FROM phebs.schema_version`).Scan(&rolledBack)
		if err != nil || !rolledBack {
			t.Fatal("partial migration became visible")
		}
	})
	t.Run("serialized upgrade and repeat", func(t *testing.T) {
		ch := make(chan error, 4)
		for range cap(ch) {
			go func() { ch <- Migrate(ctx, s) }()
		}
		for range cap(ch) {
			if err := <-ch; err != nil {
				t.Error(err)
			}
		}
		if err := Migrate(ctx, s); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("runtime privileges and timeouts", func(t *testing.T) {
		db, err := openPool(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close(context.Background()) }()
		for _, sql := range []string{"CREATE TABLE phebs.forbidden(x int)", "UPDATE phebs.schema_version SET version=1", "DELETE FROM phebs.installation"} {
			if _, err := db.pool.Exec(ctx, sql); err == nil {
				t.Errorf("runtime allowed %s", sql)
			}
		}
		var timeout string
		if err := db.pool.QueryRow(ctx, "SHOW statement_timeout").Scan(&timeout); err != nil || timeout != "10s" {
			t.Fatal("missing statement timeout")
		}
		conn, err := db.pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		timed, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		if extra, err := db.pool.Acquire(timed); !errors.Is(err, context.DeadlineExceeded) || extra != nil {
			t.Fatal("pool exceeded limit")
		}
		if err := db.Close(timed); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("shutdown ignored deadline")
		}
		conn.Release()
		if err := db.Close(ctx); err != nil {
			t.Fatal(err)
		}
		if err := db.pool.Ping(ctx); err == nil {
			t.Fatal("closed pool available")
		}
	})
	t.Run("verified TLS and redaction", func(t *testing.T) {
		read := func(name string) []byte {
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			return data
		}
		remote := p
		remote.Host = "localhost"
		remote.RootCA = read("ca.crt")
		remote.Password = strings.TrimSpace(string(read("password")))
		tlsSettings := config.Storage{Backend: "postgresql", Postgres: &remote}
		db, err := openPool(ctx, tlsSettings)
		if err != nil {
			t.Fatal(err)
		}
		var secure bool
		err = db.pool.QueryRow(ctx, "SELECT ssl FROM pg_stat_ssl WHERE pid=pg_backend_pid()").Scan(&secure)
		if err != nil || !secure {
			t.Fatal("TLS not active")
		}
		if err := db.Close(ctx); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct{ host, password string }{
			{"127.0.0.1", remote.Password}, {"localhost", "invalid-secret-marker"},
		} {
			remote.Host, remote.Password = tc.host, tc.password
			db, err := openPool(ctx, tlsSettings)
			if db != nil || !errors.Is(err, errConnection) {
				t.Fatal("invalid certificate name or password accepted")
			}
			if strings.Contains(fmt.Sprintf("%+v %#v %+v", err, err, tlsSettings), tc.password) {
				t.Fatal("credential leaked")
			}
		}
	})
	exec("UPDATE phebs.schema_version SET version=999")
	rejected(errSchema)
	if err := Migrate(ctx, s); !errors.Is(err, errSchema) {
		t.Fatal("accepted newer schema")
	}
	exec(fmt.Sprintf("UPDATE phebs.schema_version SET version=%d", len(migrations)))
	exec("GRANT CREATE ON SCHEMA phebs TO phebs_runtime")
	rejected(errConnection)
	exec("REVOKE CREATE ON SCHEMA phebs FROM phebs_runtime")
	exec("DROP TABLE phebs.installation")
	rejected(errSchema)
	if err := Migrate(ctx, s); !errors.Is(err, errSchema) {
		t.Fatal("accepted broken schema")
	}
}
