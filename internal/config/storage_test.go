package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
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
		t.Fatal("server accepted experimental settings")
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
