package recovery

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
)

func managedFixture(t *testing.T) managedContents {
	t.Helper()
	raw, err := config.EncodeManagedRevisions(config.RevisionAllowlist{
		"example.com/team/project": {"stable": "refs/heads/release/1", "old": "refs/tags/v1.0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	connections, err := config.EncodeManagedConnections([]config.ManagedConnection{{Name: "work", Source: "project"}})
	if err != nil {
		t.Fatal(err)
	}
	return managedContents{raw, connections}
}

func checkManagedBackup(t *testing.T, backup string, inventory []Artifact, raw managedContents, verify func() error) {
	t.Helper()
	if len(inventory) != 8 || inventory[6].Path != config.ManagedRevisionsFile || inventory[7].Path != config.ManagedConnectionsFile {
		t.Fatal("missing or misordered managed inventory")
	}
	manifest, err := os.ReadFile(filepath.Join(backup, ManifestName))
	if err != nil || bytes.Contains(manifest, []byte("refs/heads/")) ||
		bytes.Contains(manifest, []byte("example.com/team/project")) || bytes.Contains(manifest, []byte(`"project"`)) {
		t.Fatalf("manifest missing or exposed managed data: %v", err)
	}
	for i, file := range managedFiles {
		path := filepath.Join(backup, file.name)
		from, to := "release/1", "release/2"
		if file.name == config.ManagedConnectionsFile {
			from, to = "work", "team"
		}
		if err := os.WriteFile(path, bytes.ReplaceAll(raw[i], []byte(from), []byte(to)), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := file.read(backup); err != nil {
			t.Fatalf("expected valid mutation of %s: %v", file.name, err)
		}
		if verify() == nil {
			t.Fatalf("accepted a same-size change to %s", file.name)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if verify() == nil {
			t.Fatalf("accepted missing %s", file.name)
		}
		if err := os.Symlink(filepath.Join(backup, ManifestName), path); err != nil {
			t.Fatal(err)
		}
		if verify() == nil {
			t.Fatalf("accepted linked %s", file.name)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw[i], 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := verify(); err != nil {
		t.Fatal(err)
	}
}

func checkManagedRestore(t *testing.T, dst string, want managedContents) {
	t.Helper()
	for i, file := range managedFiles {
		got, err := file.read(dst)
		if err != nil || !bytes.Equal(got, want[i]) {
			t.Fatalf("restored %s differs: %v", file.name, err)
		}
	}
}

func TestManagedFileInventories(t *testing.T) {
	data := managedFixture(t)
	for _, tc := range []struct {
		name  string
		files managedContents
		names []string
	}{
		{"none", managedContents{}, nil},
		{"revisions", managedContents{data[0], nil}, []string{config.ManagedRevisionsFile}},
		{"connections", managedContents{nil, data[1]}, []string{config.ManagedConnectionsFile}},
		{"both", data, []string{config.ManagedRevisionsFile, config.ManagedConnectionsFile}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source, backup := t.TempDir(), t.TempDir()
			if err := tc.files.install(source); err != nil {
				t.Fatal(err)
			}
			captured, err := captureManagedFiles(source, backup)
			if err != nil {
				t.Fatal(err)
			}
			extra := captured.artifacts()
			if len(extra) != len(tc.names) {
				t.Fatalf("unexpected managed inventory: %v", extra)
			}
			for i, name := range tc.names {
				if extra[i].Path != name || extra[i].Classification != "precious" || extra[i].MediaType != "application/json" {
					t.Fatalf("unexpected artifact: %+v", extra[i])
				}
			}
			m := Manifest{Schema: ManifestSchema, Inventory: append(make([]Artifact, baseArtifactCount), extra...)}
			if !validManagedInventory(m) {
				t.Fatal("rejected valid inventory")
			}
			got, err := verifiedManagedFiles(backup, m.Inventory)
			if err != nil || !slices.EqualFunc(got[:], tc.files[:], bytes.Equal) {
				t.Fatalf("verification lost a managed file: %v", err)
			}
			m.Schema = legacyManifestSchema
			if validManagedInventory(m) != (len(extra) == 0) {
				t.Fatal("legacy schema only accepts six artifacts")
			}
		})
	}
	parts := data.artifacts()
	for _, extra := range [][]Artifact{{parts[1], parts[0]}, {parts[1], parts[1]}, {parts[0], parts[1], parts[1]}} {
		if validManagedInventory(Manifest{Schema: ManifestSchema, Inventory: append(make([]Artifact, baseArtifactCount), extra...)}) {
			t.Fatal("accepted duplicate or misordered managed files")
		}
	}
}

// Even a manifest with a matching digest cannot admit credentials or other
// fields outside the managed connection document format.
func TestManagedConnectionBackupRejectsUnknownFields(t *testing.T) {
	const canary = "private-connection-canary"
	dir := t.TempDir()
	data := managedFixture(t)
	data[0] = nil
	data[1] = append([]byte(`{"token":"`+canary+`",`), data[1][1:]...)
	if err := data.install(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := captureManagedFiles(dir, t.TempDir()); err == nil || strings.Contains(err.Error(), canary) {
		t.Fatal("accepted or exposed an unknown connection field on backup")
	}
	m := append(make([]Artifact, baseArtifactCount), data.artifacts()...)
	if _, err := verifiedManagedFiles(dir, m); err == nil || strings.Contains(err.Error(), canary) {
		t.Fatal("accepted or exposed an unknown connection field on restore")
	}
}

func TestManagedRevisionsSurrealRestore(t *testing.T) {
	if _, err := exec.LookPath("surreal"); err != nil {
		t.Skip("surreal binary not installed")
	}
	ctx := t.Context()
	opts := Options{DataDir: t.TempDir(), Config: []byte("{}"), PhebsVersion: "test"}
	raw := managedFixture(t)
	if err := raw.install(opts.DataDir); err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenLocalWithConfig(ctx, opts.DataDir, ConfigDigest(opts.Config))
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "backup")
	m, err := Create(ctx, BackupOptions{Options: opts, Output: backup})
	if closeErr := db.Close(context.Background()); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	checkManagedBackup(t, backup, m.Inventory, raw, func() error {
		_, err := VerifyContext(ctx, backup, opts)
		return err
	})
	// Offline transfer also binds the stopped source to the exact backup.
	if err := os.Remove(filepath.Join(opts.DataDir, config.ManagedConnectionsFile)); err != nil {
		t.Fatal(err)
	}
	release, err := store.ClaimDataDirectory(opts.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	err = WithTransferSource(ctx, opts.DataDir, filepath.Join(t.TempDir(), "transfer"), m, func(*store.Surreal) error {
		t.Fatal("opened source with stale managed connections")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "stopped managed files") {
		t.Fatalf("missing source connection check: %v", err)
	}

	opts.DataDir = filepath.Join(t.TempDir(), "restored")
	if _, err := Restore(ctx, RestoreOptions{Options: opts, Backup: backup}); err != nil {
		t.Fatal(err)
	}
	checkManagedRestore(t, opts.DataDir, raw)

	// A correctly sealed six-file manifest must not import an extra mapping.
	m.Inventory = m.Inventory[:baseArtifactCount]
	m.ManifestSHA256, err = manifestDigest(m)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(backup, ManifestName)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := writeManifest(path, m); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyContext(ctx, backup, opts); err == nil {
		t.Fatal("accepted undeclared managed files")
	}
}

// Exercise the complete filesystem side of a PostgreSQL restore, including a
// resumed installation. The SQL stream is covered by the real CLI integration.
func TestManagedRevisionsPostgresRestore(t *testing.T) {
	ctx := t.Context()
	source, backup := t.TempDir(), t.TempDir()
	raw := managedFixture(t)
	if err := raw.install(source); err != nil {
		t.Fatal(err)
	}
	if err := capturePostgresFiles(ctx, source, backup, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backup, postgresDataName), []byte("database fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	opts := Options{PhebsVersion: "test"}
	src := postgres.BackupSource{SchemaVersion: 19, Installation: "d4646ba8-b5ad-4ad5-a4b1-2a329691c14a", Epoch: 2}
	m, err := SealPostgresInventory(ctx, backup, opts, src, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	checkManagedBackup(t, backup, m.Inventory, raw, func() error {
		_, err := VerifyPostgresInventory(ctx, backup, opts)
		return err
	})
	if _, err := stagePostgresInputs(ctx, backup, t.TempDir(), m.Inventory[:baseArtifactCount]); err == nil {
		t.Fatal("an inventory without managed files acquired an undeclared file")
	}
	input := t.TempDir()
	managed, err := stagePostgresInputs(ctx, backup, input, m.Inventory)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range managedFiles {
		if err := os.Remove(filepath.Join(backup, file.name)); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(t.TempDir(), "installed")
	publish := func(resume bool) error {
		stage := t.TempDir()
		if err := extractPostgresFiles(ctx, input, stage, managed); err != nil {
			t.Fatal(err)
		}
		return publishTransferFiles(ctx, stage, target, resume)
	}
	if err := publish(false); err != nil {
		t.Fatal(err)
	}
	checkManagedRestore(t, target, raw)
	if err := publish(true); err != nil {
		t.Fatal(err)
	}
	for _, file := range managedFiles {
		path := filepath.Join(target, file.name)
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		if publish(true) == nil {
			t.Fatalf("resumed with exposed %s", file.name)
		}
		if err := os.Chmod(path, 0600); err != nil {
			t.Fatal(err)
		}
	}
}
