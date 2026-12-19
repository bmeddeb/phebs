package recovery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store/postgres"
)

func TestPostgresInventory(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	path := func(name string) string { return filepath.Join(dir, name) }
	write := func(name string, b []byte) { t.Helper(); must(os.WriteFile(path(name), b, 0600)) }
	// Synthetic bytes exercise only transport integrity. The archive readers
	// and database importer must validate contents before any restore.
	names := []string{postgresDataName, FocusedIndexName, CallerPublicationName, ObservationPublicationName, RelationshipPublicationName, ResolverCatalogName}
	for _, name := range names {
		write(name, []byte(name))
	}
	bin := filepath.Join(t.TempDir(), "phebs")
	must(os.WriteFile(bin, []byte("binary fixture"), 0700))
	opts := Options{PhebsBinary: bin, PhebsVersion: "test", Config: []byte("private-config-canary")}
	src := postgres.BackupSource{SchemaVersion: 19, Installation: "d4646ba8-b5ad-4ad5-a4b1-2a329691c14a", Epoch: 2}
	m, err := SealPostgresInventory(ctx, dir, opts, src, time.Now())
	must(err)
	if m.Source != src || len(m.Inventory) != len(names) || m.Backend != "postgresql" {
		t.Fatal("missing archive identity")
	}
	original, err := os.ReadFile(path(ManifestName))
	must(err)
	if bytes.Contains(original, opts.Config) || bytes.Contains(original, []byte(bin)) {
		t.Fatal("private inputs in manifest")
	}
	if _, err := readManifest(path(ManifestName)); err == nil {
		t.Fatal("legacy decoder accepted PostgreSQL")
	}
	if _, err := SealPostgresInventory(ctx, dir, opts, src, time.Now()); err == nil {
		t.Fatal("overwrote sealed inventory")
	}
	reject := func(why string, options Options) {
		t.Helper()
		got, err := VerifyPostgresInventory(ctx, dir, options)
		if err == nil || !reflect.DeepEqual(got, PostgresManifest{}) {
			t.Fatalf("accepted %s", why)
		}
	}
	changed := opts
	changed.Config = []byte("different")
	reject("configuration", changed)
	changed = opts
	changed.PhebsVersion = "other"
	reject("binary", changed)
	for _, name := range names {
		write(name, bytes.Repeat([]byte("x"), len(name)))
		reject("same-size corruption of "+name, opts)
		must(os.Remove(path(name)))
		reject("missing "+name, opts)
		must(os.Symlink(bin, path(name)))
		reject("symlink "+name, opts)
		must(os.Remove(path(name)))
		write(name, []byte(name))
	}
	write("extra", []byte("extra"))
	reject("undeclared entry", opts)
	must(os.Remove(path("extra")))
	for _, prefix := range []string{`{"backend":"postgresql",`, `{"unknown":1,`} {
		write(ManifestName, append([]byte(prefix), original[1:]...))
		reject("ambiguous manifest", opts)
	}
	for _, change := range []func(*PostgresManifest){
		func(m *PostgresManifest) { m.Backend = "surrealdb" },
		func(m *PostgresManifest) { m.Schema = ManifestSchema },
		func(m *PostgresManifest) { m.Source.SchemaVersion-- },
		func(m *PostgresManifest) { m.Source.Installation = "invalid" },
		func(m *PostgresManifest) { m.Source.Epoch = 0 },
		func(m *PostgresManifest) { m.Inventory[0].Path = "../outside" },
		func(m *PostgresManifest) { m.Inventory[1] = m.Inventory[0] },
	} {
		var altered PostgresManifest
		must(json.Unmarshal(original, &altered))
		change(&altered)
		altered.ManifestSHA256, err = altered.digest()
		must(err)
		data, err := json.Marshal(altered)
		must(err)
		write(ManifestName, append(data, '\n'))
		reject("incompatible resealed manifest", opts)
	}
	for _, schema := range []string{legacyManifestSchema, ManifestSchema} {
		write(ManifestName, []byte(`{"schema":"`+schema+`"}`))
		reject("SurrealDB archive", opts)
	}
	write(ManifestName, original)
	canceled, stop := context.WithCancel(ctx)
	stop()
	if _, err := VerifyPostgresInventory(canceled, dir, opts); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	got, err := VerifyPostgresInventory(ctx, dir, opts)
	must(err)
	if !reflect.DeepEqual(got, m) {
		t.Fatal("inventory changed on reread")
	}
}
