package postgres

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/bmeddeb/phebs/internal/config"
)

func TestPostgresExplicitConfiguration(t *testing.T) {
	t.Setenv("PGSERVICE", "")
	t.Setenv("PGHOST", "unexpected,other")
	t.Setenv("PGUSER", "unexpected")
	t.Setenv("PGPASSWORD", "unexpected")
	t.Setenv("PGOPTIONS", "-c search_path=public")
	p := &config.Postgres{Host: t.TempDir(), Database: "fixture", Port: 5432, MaxConns: 2}
	if err := os.Chmod(p.Host, 0700); err != nil {
		t.Fatal(err)
	}
	s := config.Storage{Backend: "postgresql", Postgres: p}
	c, err := poolConfig(s, runtimeRole)
	if err != nil {
		t.Fatal(err)
	}
	cc := c.ConnConfig
	if cc.User != runtimeRole || cc.Host != p.Host || cc.Password != "" || cc.TLSConfig != nil || len(cc.Fallbacks) != 0 ||
		cc.RuntimeParams["default_transaction_isolation"] != "read committed" ||
		cc.RuntimeParams["options"] != "" || cc.RuntimeParams["search_path"] != "pg_catalog" || cc.ConnectTimeout != connectTimeout || c.MaxConns != 2 {
		t.Fatal("ambient settings changed connection policy")
	}
	t.Setenv("PGSERVICE", "unexpected")
	if _, err := poolConfig(s, runtimeRole); err == nil {
		t.Fatal("accepted service override")
	}
}

func TestPostgresLostOwnerRejectsWrites(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	db := &Store{owner: &ownership{ctx: ctx}}
	if err := db.write(t.Context(), nil); !errors.Is(err, ErrOwnerLost) {
		t.Fatal(err)
	}
}

func TestPostgresIdentityBinding(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		id     string
		epoch  int64
		accept bool
	}{
		{"abc", 1, false}, {"abc", 0, true}, {"abc", 0, true}, {"abc", 1, true}, {"xyz", 1, false}, {"xyz", 0, false},
	} {
		err := bindDirectory(dir, tc.id, tc.epoch)
		if (err == nil) != tc.accept {
			t.Errorf("bind %s at epoch %d: %v", tc.id, tc.epoch, err)
		}
	}
}
