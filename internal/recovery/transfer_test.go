package recovery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestOfflineCloneCustody(t *testing.T) {
	src := t.TempDir()
	db := filepath.Join(src, "db")
	if err := os.Mkdir(db, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, ".surreal-child-pass"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(db, "data")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	m := Manifest{Inventory: []Artifact{{Size: 11}, {Size: 12}}}
	const required = 11 + 12 + len("fixture") + len("original")
	if err := checkScratchBytes(t.Context(), src, m, int64(required-1)); err == nil {
		t.Fatal("admitted insufficient scratch capacity")
	}
	if err := checkScratchBytes(t.Context(), src, m, int64(required)); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	if err := cloneOfflineSource(t.Context(), src, dest); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "db", "data"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "original" {
		t.Fatal("clone aliases the source")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := cloneOfflineSource(ctx, src, t.TempDir()); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation ignored")
	}
	if err := os.Symlink(path, filepath.Join(db, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := cloneOfflineSource(t.Context(), src, t.TempDir()); !errors.Is(err, errOfflineCopy) {
		t.Fatal("copied symlink")
	}
}
