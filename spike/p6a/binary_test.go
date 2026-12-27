package p6a

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/bmeddeb/phebs/internal/indexer"
)

func indexBinary(t testing.TB) string {
	t.Helper()
	if os.Getenv("PHEBS_ZOEKT_GIT_INDEX") != "" {
		path, err := indexer.FindBinary()
		if err != nil {
			t.Fatal(err)
		}
		return path
	}
	path := filepath.Join(t.TempDir(), "zoekt-git-index")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-trimpath", "-o", path, "github.com/sourcegraph/zoekt/cmd/zoekt-git-index")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build indexer: %v: %s", err, out)
	}
	return path
}
