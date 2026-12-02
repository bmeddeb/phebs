package repositoryindex

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/bmeddeb/phebs/internal/store"
)

// PHEBS-63: the incremental census must be byte-identical to a full census
// across adds, deletes, renames, mode changes, symlink and gitlink moves,
// file/directory type changes and member-boundary shifts, for one and for
// several revisions, and chained over successive commits.
func TestIncrementalCensusEqualsFullCensus(t *testing.T) {
	repo := t.TempDir()
	git(t, repo, "init", "-b", "main")
	write(t, repo, "a.go", "package a\n", 0o644)
	write(t, repo, "b.go", "package b\n", 0o644)
	write(t, repo, "keep.sh", "#!/bin/sh\n", 0o755)
	write(t, repo, "mode.txt", "mode\n", 0o644)
	write(t, repo, "typechg", "regular\n", 0o644)
	write(t, repo, "file2dir", "file\n", 0o644)
	write(t, repo, "a b.txt", "space\n", 0o644)
	for _, dir := range []string{"dir", "deep/nested", "bulk"} {
		if err := os.MkdirAll(filepath.Join(repo, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(t, repo, "dir/x.txt", "x\n", 0o644)
	write(t, repo, "dir/y.txt", "y\n", 0o644)
	write(t, repo, "deep/nested/z.go", "package z\n", 0o644)
	// More than MaxRecordsPerMember owners, so an early insertion shifts
	// every later member boundary.
	for index := 0; index < MaxRecordsPerMember+700; index++ {
		write(t, repo, fmt.Sprintf("bulk/f%05d.txt", index), fmt.Sprintf("%d\n", index%7), 0o644)
	}
	if err := os.Symlink("a.go", filepath.Join(repo, "link")); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "A")
	commitA := git(t, repo, "rev-parse", "HEAD")
	git(t, repo, "update-index", "--add", "--cacheinfo", "160000,"+commitA+",sub")
	git(t, repo, "commit", "-q", "-m", "A with gitlink")
	commitA = git(t, repo, "rev-parse", "HEAD")

	write(t, repo, "b.go", "package b // changed\n", 0o644)
	git(t, repo, "rm", "-q", "dir/y.txt")
	git(t, repo, "mv", "a.go", "renamed.go")
	git(t, repo, "rm", "-q", "--cached", "link")
	if err := os.Remove(filepath.Join(repo, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("renamed.go", filepath.Join(repo, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(repo, "mode.txt"), 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "rm", "-q", "--cached", "typechg")
	if err := os.Remove(filepath.Join(repo, "typechg")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("b.go", filepath.Join(repo, "typechg")); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "rm", "-q", "file2dir")
	if err := os.MkdirAll(filepath.Join(repo, "file2dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, repo, "file2dir/inner.txt", "inner\n", 0o644)
	write(t, repo, "bulk/a-first.txt", "inserted\n", 0o644)
	git(t, repo, "rm", "-q", "bulk/f00003.txt")
	git(t, repo, "add", "-A")
	git(t, repo, "update-index", "--add", "--cacheinfo", "160000,"+git(t, repo, "rev-parse", "HEAD~1")+",sub")
	git(t, repo, "update-index", "--add", "--cacheinfo", "160000,"+commitA+",sub2")
	git(t, repo, "commit", "-q", "-m", "B")
	commitB := git(t, repo, "rev-parse", "HEAD")

	write(t, repo, "deep/nested/z.go", "package z // C\n", 0o644)
	git(t, repo, "rm", "-q", "-r", "--cached", "sub")
	write(t, repo, "sub", "gitlink became a file\n", 0o644)
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "C")
	commitC := git(t, repo, "rev-parse", "HEAD")

	const name = "example.com/acme/incremental"
	head := func(commit string) []store.IndexedRevision {
		return []store.IndexedRevision{{Selector: "HEAD", Branch: "HEAD", Commit: commit}}
	}
	two := func(first, second string) []store.IndexedRevision {
		return []store.IndexedRevision{
			{Selector: "HEAD", Branch: "HEAD", Commit: first},
			{Selector: "release", Branch: "release", Commit: second},
		}
	}
	full := func(revisions []store.IndexedRevision) (string, SourceManifest) {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "source")
		manifest, err := BuildSourceGeneration(t.Context(), repo, dir, name, revisions)
		if err != nil {
			t.Fatal(err)
		}
		return dir, manifest
	}
	for _, tc := range []struct {
		name  string
		steps [][]store.IndexedRevision
	}{
		{"head A to B to C", [][]store.IndexedRevision{head(commitA), head(commitB), head(commitC)}},
		{"two revisions one moves", [][]store.IndexedRevision{two(commitA, commitA), two(commitB, commitA)}},
		{"two revisions both move", [][]store.IndexedRevision{two(commitA, commitB), two(commitC, commitA), two(commitC, commitC)}},
		{"no-op revision set", [][]store.IndexedRevision{head(commitB), head(commitB)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			priorDir, prior := full(tc.steps[0])
			for _, revisions := range tc.steps[1:] {
				wantDir, want := full(revisions)
				gotDir := filepath.Join(t.TempDir(), "source")
				got, err := BuildSourceGenerationIncremental(
					t.Context(), repo, gotDir, name, revisions, priorDir, prior,
				)
				if err != nil {
					t.Fatal(err)
				}
				if got.Digest != want.Digest || !reflect.DeepEqual(got, want) {
					t.Fatalf("incremental manifest differs:\n got %+v\nwant %+v", got, want)
				}
				assertSameDirectoryBytes(t, gotDir, wantDir)
				priorDir, prior = gotDir, got // chain on the incremental output
			}
		})
	}

	t.Run("corrupt prior member is refused", func(t *testing.T) {
		priorDir, prior := full(head(commitA))
		member := filepath.Join(priorDir, prior.Members[0].Name)
		raw, err := os.ReadFile(member)
		if err != nil {
			t.Fatal(err)
		}
		raw[len(raw)/2] ^= 0x01
		if err := os.WriteFile(member, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err = BuildSourceGenerationIncremental(
			t.Context(), repo, filepath.Join(t.TempDir(), "source"), name, head(commitB), priorDir, prior,
		)
		if !errors.Is(err, ErrIncrementalRefused) {
			t.Fatalf("corrupt prior = %v, want ErrIncrementalRefused", err)
		}
	})
	t.Run("forged prior root is refused", func(t *testing.T) {
		// A prior built at B but claiming A: the A..C diff's old sides
		// cannot match B's placements.
		priorDir, prior := full(head(commitB))
		forged := prior
		forged.Revisions = head(commitA)
		_, err := BuildSourceGenerationIncremental(
			t.Context(), repo, filepath.Join(t.TempDir(), "source"), name, head(commitC), priorDir, forged,
		)
		if !errors.Is(err, ErrIncrementalRefused) {
			t.Fatalf("forged prior = %v, want ErrIncrementalRefused", err)
		}
	})
}

func assertSameDirectoryBytes(t *testing.T, got, want string) {
	t.Helper()
	gotEntries, err := os.ReadDir(got)
	if err != nil {
		t.Fatal(err)
	}
	wantEntries, err := os.ReadDir(want)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotEntries) != len(wantEntries) {
		t.Fatalf("member count %d, want %d", len(gotEntries), len(wantEntries))
	}
	for index, entry := range wantEntries {
		if gotEntries[index].Name() != entry.Name() {
			t.Fatalf("member %d = %q, want %q", index, gotEntries[index].Name(), entry.Name())
		}
		left, err := os.ReadFile(filepath.Join(got, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		right, err := os.ReadFile(filepath.Join(want, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(left, right) {
			t.Fatalf("member %q bytes differ", entry.Name())
		}
	}
}
