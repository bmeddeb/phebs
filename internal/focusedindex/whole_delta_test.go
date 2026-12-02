package focusedindex

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
)

func testDeltaSeed(t *testing.T) (*WholeDeltaSeed, string, string) {
	t.Helper()
	generation, stage := t.TempDir(), t.TempDir()
	seed := &WholeDeltaSeed{byZoektName: map[string]int{}, byName: map[string]int{}}
	for ordinal, body := range []string{"zero", "one"} {
		name := WholeShardName("example.com/r", 16, ordinal)
		target := filepath.Join(generation, name)
		if err := os.WriteFile(target, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		digest, size, err := DigestRegularFile(target)
		if err != nil {
			t.Fatal(err)
		}
		entry := deltaSeedEntry{
			zoektName: zoektShardName("example.com/r", 16, ordinal),
			target:    target,
			member:    WholeShardMember{Name: name, ContentBytes: size, ContentDigest: digest},
		}
		seed.byZoektName[entry.zoektName] = ordinal
		seed.byName[name] = ordinal
		seed.entries = append(seed.entries, entry)
	}
	if err := seed.Seed(t.Context(), stage); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(seed.Close)
	return seed, generation, stage
}

func writeSidecars(t *testing.T, seed *WholeDeltaSeed, stage string) {
	t.Helper()
	for _, entry := range seed.entries {
		if err := os.WriteFile(filepath.Join(stage, entry.zoektName+wholeMetaSuffix), []byte("[]"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDeltaFinalizeClassifiesStage(t *testing.T) {
	if got := zoektShardName("example.com/a b", 16, 3); got != "example.com%2Fa+b_v16.00003.zoekt" {
		t.Fatalf("zoekt shard name = %q", got)
	}
	t.Run("delta converts links to the same inodes", func(t *testing.T) {
		seed, _, stage := testDeltaSeed(t)
		writeSidecars(t, seed, stage)
		if err := seed.Finalize(stage); err != nil || !seed.Applied() {
			t.Fatalf("finalize = %v applied=%t", err, seed.Applied())
		}
		for _, entry := range seed.entries {
			staged, err := os.Lstat(filepath.Join(stage, entry.zoektName))
			if err != nil || !staged.Mode().IsRegular() || !os.SameFile(staged, entry.identity) {
				t.Fatalf("staged %q is not the inherited inode: %v", entry.zoektName, err)
			}
			if !seed.trustedMember(entry.member, filepath.Join(stage, entry.zoektName)) {
				t.Fatalf("inherited %q is not trusted", entry.member.Name)
			}
			changed := entry.member
			changed.ContentDigest = "sha256:" + strings.Repeat("1", 64)
			if seed.trustedMember(changed, filepath.Join(stage, entry.zoektName)) {
				t.Fatal("a member with another digest was trusted")
			}
		}
	})
	t.Run("zoekt internal fallback", func(t *testing.T) {
		seed, generation, stage := testDeltaSeed(t)
		for _, entry := range seed.entries {
			if err := os.Remove(filepath.Join(stage, entry.zoektName)); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(stage, seed.entries[0].zoektName), []byte("full"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := seed.Finalize(stage); err != nil || seed.Applied() {
			t.Fatalf("fallback finalize = %v applied=%t", err, seed.Applied())
		}
		if _, err := os.Stat(filepath.Join(generation, seed.entries[1].member.Name)); err != nil {
			t.Fatalf("fallback removed a target: %v", err)
		}
	})
	t.Run("sidecars not replaced", func(t *testing.T) {
		seed, _, stage := testDeltaSeed(t)
		if err := seed.Finalize(stage); err == nil || seed.Applied() {
			t.Fatalf("inconsistent stage finalized: applied=%t", seed.Applied())
		}
	})
	t.Run("target replaced during build", func(t *testing.T) {
		seed, _, stage := testDeltaSeed(t)
		writeSidecars(t, seed, stage)
		target := seed.entries[1].target
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
		// Different bytes of the same size: refused whether the background
		// hash saw the old inode (link identity moves) or the new one
		// (digest mismatch).
		if err := os.WriteFile(target, []byte("ONE"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := seed.Finalize(stage); err == nil || seed.Applied() {
			t.Fatalf("replaced target finalized: applied=%t", seed.Applied())
		}
	})
}

// PHEBS-63 retention bound: inodes the current generation hard-links from
// exactly the retained prior are allocated once and counted once. (With the
// 48 GiB per-generation caps the 96 GiB pair cap cannot bind today; the
// discount keeps the allocated figure honest for any later cap change.)
func TestRetainedPairCountsInheritedBytesOnce(t *testing.T) {
	ref := func(digit string, allocated int64) SearchGenerationRef {
		digest := "sha256:" + strings.Repeat(digit, 64)
		return SearchGenerationRef{
			GenerationDigest: digest, Directory: strings.Repeat(digit, 64),
			Revisions:    []store.IndexedRevision{{Selector: "HEAD", Branch: "HEAD", Commit: strings.Repeat("a", 40)}},
			LogicalBytes: 1 << 30, AllocatedBytes: allocated, AllocatedState: "exact",
			ShardCount: 1, FileCount: 4,
		}
	}
	prior := ref("1", 40<<30)
	current := ref("2", 41<<30)
	root := SearchGenerationRoot{Schema: SearchGenerationRootSchema, Repository: "r", Current: current, Prior: &prior}
	if got := sharedWithPrior(root); got != 0 {
		t.Fatalf("shared without inheritance = %d", got)
	}
	root.Current.InheritedFrom = prior.GenerationDigest
	root.Current.InheritedAllocatedBytes = 39 << 30
	if got := sharedWithPrior(root); got != 39<<30 {
		t.Fatalf("shared with the prior = %d, want 39 GiB", got)
	}
	if err := validateSearchGenerationRoot(root, "r"); err != nil {
		t.Fatalf("inheriting root refused: %v", err)
	}
	root.Current.InheritedFrom = "sha256:" + strings.Repeat("3", 64)
	if got := sharedWithPrior(root); got != 0 {
		t.Fatalf("bytes inherited from another generation were discounted: %d", got)
	}
	root.Current.InheritedFrom = prior.GenerationDigest
	root.Current.InheritedAllocatedBytes = 42 << 30
	if err := validateSearchGenerationRoot(root, "r"); err == nil {
		t.Fatal("inherited bytes above the generation's own allocation were accepted")
	}
	root.Current.InheritedFrom = root.Current.GenerationDigest
	root.Current.InheritedAllocatedBytes = 1
	if err := validateSearchGenerationRoot(root, "r"); err == nil {
		t.Fatal("a generation inheriting from itself was accepted")
	}
}

func TestInheritedTrustFailsClosed(t *testing.T) {
	applied := func(t *testing.T) (*WholeDeltaSeed, string) {
		t.Helper()
		seed, _, stage := testDeltaSeed(t)
		writeSidecars(t, seed, stage)
		if err := seed.Finalize(stage); err != nil || !seed.Applied() {
			t.Fatalf("finalize = %v", err)
		}
		return seed, filepath.Join(stage, seed.entries[0].zoektName)
	}
	t.Run("same-size write with mtime restored", func(t *testing.T) {
		seed, path := applied(t)
		info, _ := os.Lstat(path)
		file, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.WriteAt([]byte("Z"), 0); err != nil {
			t.Fatal(err)
		}
		_ = file.Close()
		if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		if seed.trustedMember(seed.entries[0].member, path) {
			t.Fatal("rewritten inherited inode is still trusted")
		}
	})
	t.Run("swapped inode with equal bytes", func(t *testing.T) {
		seed, path := applied(t)
		info, _ := os.Lstat(path)
		raw, _ := os.ReadFile(path)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(path, info.ModTime(), info.ModTime())
		if seed.trustedMember(seed.entries[0].member, path) {
			t.Fatal("a different inode is trusted")
		}
	})
	t.Run("mtime-only change", func(t *testing.T) {
		seed, path := applied(t)
		later := time.Now().Add(time.Hour)
		if err := os.Chtimes(path, later, later); err != nil {
			t.Fatal(err)
		}
		if seed.trustedMember(seed.entries[0].member, path) {
			t.Fatal("an inode with a moved mtime is trusted")
		}
	})
	t.Run("corrupt current shard refuses the delta", func(t *testing.T) {
		seed, generation, stage := testDeltaSeed(t)
		_ = generation
		target := seed.entries[1].target
		info, _ := os.Lstat(target)
		if err := os.WriteFile(target, []byte("ONE"), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(target, info.ModTime(), info.ModTime())
		writeSidecars(t, seed, stage)
		if err := seed.Finalize(stage); !errors.Is(err, ErrInheritedCorrupt) || seed.Applied() {
			t.Fatalf("corrupt current shard finalize = %v applied=%t", err, seed.Applied())
		}
	})
}

// A ctime change is admitted only when this process's link-count operation
// caused it on an otherwise unchanged inode.
func TestAttestedChangeTime(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "shard")
	if err := os.WriteFile(path, []byte("bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	bound, _ := os.Lstat(path)
	time.Sleep(20 * time.Millisecond)
	if err := attestedLink(path, filepath.Join(directory, "link")); err != nil {
		t.Fatal(err)
	}
	linked, _ := os.Lstat(path)
	if FileChangeTime(linked) == FileChangeTime(bound) {
		t.Skip("filesystem did not move ctime on link")
	}
	if !AttestedChangeTime(linked, FileChangeTime(bound), FileChangeTime(linked)) {
		t.Fatal("own link transition not attested")
	}
	time.Sleep(20 * time.Millisecond)
	if err := os.Link(path, filepath.Join(directory, "foreign")); err != nil {
		t.Fatal(err)
	}
	foreign, _ := os.Lstat(path)
	if AttestedChangeTime(foreign, FileChangeTime(bound), FileChangeTime(foreign)) {
		t.Fatal("an unattested link transition was admitted")
	}
	time.Sleep(20 * time.Millisecond)
	if err := attestedRemove(filepath.Join(directory, "foreign")); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Lstat(path)
	if AttestedChangeTime(after, FileChangeTime(bound), FileChangeTime(after)) {
		t.Fatal("a chain broken by an unattested change was admitted from the old binding")
	}
}
