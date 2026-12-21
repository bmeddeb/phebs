package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStorageSelection(t *testing.T) {
	p := Postgres{Host: "/private", Port: 5432, Database: "phebs", MaxConns: 4}
	for _, tc := range []struct {
		backend string
		p       *Postgres
		want    string
	}{
		{"", nil, "surrealdb"}, {"surrealdb", nil, "surrealdb"}, {"postgresql", &p, "postgresql"},
		{"", &p, ""}, {"surrealdb", &p, ""}, {"postgresql", nil, ""}, {"postgres", &p, ""}, {"postgresql", &Postgres{}, ""},
	} {
		got, err := (Storage{Backend: tc.backend, Postgres: tc.p}).Selected()
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("backend %q = %q, %v", tc.backend, got, err)
		}
	}
	for _, change := range []func(*Postgres){
		func(p *Postgres) { p.Host = "localhost" }, func(p *Postgres) { p.Password = "secret" },
		func(p *Postgres) { p.RootCA = []byte("cert") }, func(p *Postgres) { p.MaxConns = 65 },
		func(p *Postgres) { p.Database = "" }, func(p *Postgres) { p.Port = 0 },
	} {
		bad := p
		change(&bad)
		if _, err := (Storage{Backend: "postgresql", Postgres: &bad}).Selected(); err == nil {
			t.Error("accepted incomplete or contradictory settings")
		}
	}
	if _, err := ParseLiteral([]byte("storage:\n  backend: postgresql\n")); err == nil {
		t.Fatal("literal launch accepted PostgreSQL storage")
	}
}

func TestPostgresRedacted(t *testing.T) {
	p := Postgres{Password: "secret-marker"}
	s := Storage{Backend: "postgresql", Postgres: &p}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	for _, handler := range []slog.Handler{slog.NewTextHandler(&buf, nil), slog.NewJSONHandler(&buf, nil)} {
		slog.New(handler).Info("connecting", "storage", s, "postgres", p)
	}
	if strings.Contains(buf.String(), p.Password) {
		t.Fatal("logged connection secret")
	}
	if strings.Contains(fmt.Sprintf("%v %+v %#v %+v %#v %s", p, &p, p, s, s, b), p.Password) {
		t.Fatal("connection secret disclosed")
	}
}

func TestStorageSelectionServer(t *testing.T) {
	legacy, err := Parse([]byte("server: {}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if backend, err := legacy.Storage.Selected(); err != nil || backend != "surrealdb" {
		t.Fatal(backend, err)
	}
	const socket = "storage:\n  backend: postgresql\n  postgresql:\n    host: /private\n    port: 5432\n    database: phebs\n    max_conns: 4\n"
	cfg, err := Parse([]byte(socket))
	if err != nil {
		t.Fatal(err)
	}
	if diff := Diff(legacy, cfg).String(); !strings.Contains(diff, "storage") || strings.Contains(diff, "/private") {
		t.Fatal(diff)
	}
	for _, bad := range []string{"storage:\n", "storage: {}", "storage: {backend: mysql}", "<<: {storage: {backend: mysql}}", strings.Replace(socket, "backend: postgresql", "backend: surrealdb", 1), socket + "    password: no\n", socket + "    password_env: TEST_PG\n", strings.Replace(socket, "/private", "localhost", 1), socket + "    dsn: invalid\n"} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Fatal("accepted invalid storage")
		}
	}
	if _, err := ParseLiteral([]byte("server: {data_dir: /tmp/test}\n" + socket)); err == nil {
		t.Fatal("accepted PostgreSQL literal launch")
	}
	ca := filepath.Join(t.TempDir(), "root.pem")
	require := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	require(os.WriteFile(ca, []byte("fixture trust anchor"), 0600))
	tls, err := Parse([]byte(strings.Replace(socket, "/private", "db.example.invalid", 1) + "    password_env: PHEBS_TEST_SECRET\n    root_ca_file: " + ca + "\n"))
	require(err)
	t.Setenv("PHEBS_TEST_SECRET", "")
	if _, err = tls.Storage.ResolveServer(); err == nil {
		t.Fatal("missing secret accepted")
	}
	t.Setenv("PHEBS_TEST_SECRET", "password-marker")
	resolved, err := tls.Storage.ResolveServer()
	require(err)
	if resolved.Postgres.Password != "password-marker" || len(resolved.Postgres.RootCA) == 0 || tls.Storage.Postgres.Password != "" || tls.Storage.Postgres.RootCA != nil {
		t.Fatal("credential lifetime")
	}
	if _, err := resolved.Selected(); err != nil {
		t.Fatal(err)
	}
}

func TestStorageSelectionDeployment(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "deploy", "postgresql", "phebs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	pg := cfg.Storage.Postgres
	if cfg.Storage.Backend != "postgresql" || pg == nil || pg.Database != "phebs" ||
		pg.Host != "postgres.example.invalid" || pg.MaxConns != 6 || pg.Port != 5432 ||
		pg.RootCAFile != "/etc/phebs-ca/root.pem" || pg.PasswordEnv != "PHEBS_DATABASE_PASSWORD" ||
		cfg.Server.DataDir != "/data" || cfg.Server.Addr != "0.0.0.0:3070" {
		t.Fatal("deployment example no longer matches the database, TLS or local volume instructions")
	}
	t.Setenv(pg.PasswordEnv, "")
	if _, err := cfg.Storage.ResolveServer(); err == nil {
		t.Fatal("missing runtime secret accepted")
	}
}
