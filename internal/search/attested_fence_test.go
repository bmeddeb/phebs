package search

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// PHEBS-63: the identity fence still refuses a ctime change this process did
// not cause by an attested link-count operation (here a foreign hard link).
func TestFenceRefusesUnattestedChangeTime(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "member")
	if err := os.WriteFile(path, []byte("bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	identity := func() focusedFingerprint {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		return focusedFingerprint{{name: "member", info: info, changeTime: fileInfoChangeTime(info)}}
	}
	bound := identity()
	time.Sleep(20 * time.Millisecond)
	if err := os.Link(path, filepath.Join(directory, "foreign")); err != nil {
		t.Fatal(err)
	}
	observed := identity()
	if bound[0].changeTime == observed[0].changeTime {
		t.Skip("filesystem did not move ctime on link")
	}
	if equalFocusedFingerprint(bound, observed) {
		t.Fatal("an unattested ctime change passed the fence")
	}
}
