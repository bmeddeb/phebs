package recovery

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
)

func writeRevisionFixture(t *testing.T, dir string) []byte {
	t.Helper()
	raw, err := config.EncodeManagedRevisions(config.RevisionAllowlist{
		"example.com/team/project": {"stable": "refs/heads/release/1", "old": "refs/tags/v1.0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, config.ManagedRevisionsFile), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return raw
}

func checkRevisionBackup(t *testing.T, backup string, inventory []Artifact, raw []byte, verify func() error) {
	t.Helper()
	if len(inventory) != 7 || inventory[6] != managedArtifact(raw) {
		t.Fatal("missing managed revision inventory")
	}
	manifest, err := os.ReadFile(filepath.Join(backup, ManifestName))
	if err != nil || bytes.Contains(manifest, []byte("refs/heads/")) || bytes.Contains(manifest, []byte("example.com/team/project")) {
		t.Fatalf("manifest missing or exposed a mapping: %v", err)
	}
	path := filepath.Join(backup, config.ManagedRevisionsFile)
	if err := os.WriteFile(path, bytes.ReplaceAll(raw, []byte("release/1"), []byte("release/2")), 0600); err != nil {
		t.Fatal(err)
	}
	if verify() == nil {
		t.Fatal("accepted a same-size change of a valid mapping")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if verify() == nil {
		t.Fatal("accepted missing managed revisions")
	}
	if err := os.Symlink(filepath.Join(backup, ManifestName), path); err != nil {
		t.Fatal(err)
	}
	if verify() == nil {
		t.Fatal("accepted linked managed revisions")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := verify(); err != nil {
		t.Fatal(err)
	}
}

func TestManagedRevisionsSurrealRestore(t *testing.T) {
	if _, err := exec.LookPath("surreal"); err != nil {
		t.Skip("surreal binary not installed")
	}
	ctx := t.Context()
	opts := Options{DataDir: t.TempDir(), Config: []byte("{}"), PhebsVersion: "test"}
	raw := writeRevisionFixture(t, opts.DataDir)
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
	checkRevisionBackup(t, backup, m.Inventory, raw, func() error {
		_, err := VerifyContext(ctx, backup, opts)
		return err
	})
	opts.DataDir = filepath.Join(t.TempDir(), "restored")
	if _, err := Restore(ctx, RestoreOptions{Options: opts, Backup: backup}); err != nil {
		t.Fatal(err)
	}
	got, err := config.ReadManagedRevisionBytes(opts.DataDir)
	if err != nil || !bytes.Equal(raw, got) {
		t.Fatalf("restored managed revisions differ: %v", err)
	}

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
		t.Fatal("accepted undeclared managed revisions")
	}
}

// Exercise the complete filesystem side of a PostgreSQL restore, including a
// resumed installation. The SQL stream is covered by the real CLI integration.
func TestManagedRevisionsPostgresRestore(t *testing.T) {
	ctx := t.Context()
	source, backup := t.TempDir(), t.TempDir()
	raw := writeRevisionFixture(t, source)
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
	checkRevisionBackup(t, backup, m.Inventory, raw, func() error {
		_, err := VerifyPostgresInventory(ctx, backup, opts)
		return err
	})
	if _, err := stagePostgresInputs(ctx, backup, t.TempDir(), m.Inventory[:baseArtifactCount]); err == nil {
		t.Fatal("an inventory without managed revisions acquired an undeclared file")
	}
	input := t.TempDir()
	managed, err := stagePostgresInputs(ctx, backup, input, m.Inventory)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(backup, config.ManagedRevisionsFile)); err != nil {
		t.Fatal(err)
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
	got, err := config.ReadManagedRevisionBytes(target)
	if err != nil || !bytes.Equal(raw, got) {
		t.Fatalf("restored managed revisions differ: %v", err)
	}
	if err := publish(true); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(target, config.ManagedRevisionsFile), 0644); err != nil {
		t.Fatal(err)
	}
	if publish(true) == nil {
		t.Fatal("resumed with exposed revisions")
	}
}
