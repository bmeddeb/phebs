package recovery

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/bmeddeb/phebs/internal/store"
)

// Exercise a real full-table v8 export. The v9 writer excludes typed execution
// and generation tables, so changing only the schema label would miss regressions.
func TestLegacyV8Restore(t *testing.T) {
	if _, err := exec.LookPath("surreal"); err != nil {
		t.Skip("surreal binary not installed")
	}
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	opts := Options{DataDir: t.TempDir(), Config: []byte("{}"), PhebsVersion: "test"}
	db, err := store.OpenLocalWithConfig(ctx, opts.DataDir, ConfigDigest(opts.Config))
	must(err)
	defer func() {
		if db != nil {
			_ = db.Close(context.Background())
		}
	}()
	const repo = "example.invalid/legacy"
	must(db.UpsertRepo(ctx, store.Repo{Name: repo}))
	current := filepath.Join(t.TempDir(), "current")
	m, err := Create(ctx, BackupOptions{Options: opts, Output: current})
	must(err)
	dir := t.TempDir()
	for _, a := range m.Inventory[1:] {
		must(os.Link(filepath.Join(current, a.Path), filepath.Join(dir, a.Path)))
	}
	runtime, err := store.ReadLocalRuntime(opts.DataDir)
	must(err)
	path := filepath.Join(dir, DatabaseName)
	args := slices.Clone(legacyExportCommand[1:])
	args[2], args[len(args)-1] = cliEndpoint(runtime.Endpoint), path
	must(runSurreal(ctx, runtime.Surreal.Path, args, runtime.Pass))
	must(os.Chmod(path, 0600))
	must(db.Close(ctx))
	db = nil
	m.Schema = legacyManifestSchema
	m.ExportCommand = slices.Clone(legacyExportCommand)
	m.DerivedExclusions = slices.Clone(legacyDerivedExclusions)
	m.Inventory[0], err = inspectArtifact(ctx, path, DatabaseName, "precious", "application/surrealql")
	must(err)
	m.ManifestSHA256, err = manifestDigest(m)
	must(err)
	must(writeManifest(filepath.Join(dir, ManifestName), m))
	opts.DataDir = filepath.Join(t.TempDir(), "restored")
	_, err = Restore(ctx, RestoreOptions{Options: opts, Backup: dir})
	must(err)
	restored, err := store.OpenLocal(ctx, opts.DataDir)
	must(err)
	defer func() { _ = restored.Close(context.Background()) }()
	got, err := restored.GetRepo(ctx, repo)
	must(err)
	if got == nil || got.Name != repo {
		t.Fatal("missing restored v8 repository")
	}
}
