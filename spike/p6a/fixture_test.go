package p6a

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bmeddeb/phebs/internal/store"
)

const readerID = "fixture:both"
const restrictedID = "fixture:limited"

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type corpus struct {
	origins map[string]string
	dirs    []string
	sources []Source
}

func gitFixture(t testing.TB, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "user.name=Fleet", "-c", "user.email=fleet@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func makeCorpus(t testing.TB, n int) *corpus {
	t.Helper()
	sizes := []int{2, 3, 4, 8, 16, 32, 64, 128}
	f := &corpus{origins: map[string]string{}}
	for i, count := range sizes[:n] {
		dir := t.TempDir()
		name := fmt.Sprintf("example.org/p6/r%d", i)
		f.dirs = append(f.dirs, dir)
		f.origins[name] = (&url.URL{Scheme: "file", Path: dir}).String()
		gitFixture(t, dir, "init", "-q", "-b", "main")
		for j := range count {
			text := fmt.Sprintf("sharedNeedle document %03d\n", j)
			if j == 0 {
				text = "sharedNeedle initialToken\n"
			}
			must(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("%03d.txt", j)), []byte(text), 0600))
		}
		gitFixture(t, dir, "add", "--all")
		gitFixture(t, dir, "commit", "-qm", "base")
		gitFixture(t, dir, "tag", "stable")
		head := gitFixture(t, dir, "rev-parse", "HEAD")
		src := Source{Repo: name, Head: head, IsFork: i == 1, Refs: map[string]string{"stable": "refs/tags/stable"}, Commits: map[string]string{"stable": head}}
		if i == 0 {
			catalog, err := FixtureCatalog("orders", "000.txt", "001.txt")
			must(t, err)
			src.Catalog = catalog
		}
		f.sources = append(f.sources, src)
	}
	return f
}

func (f *corpus) advance(t testing.TB, i int) {
	t.Helper()
	dir := f.dirs[i]
	must(t, os.WriteFile(filepath.Join(dir, "000.txt"), []byte("sharedNeedle updatedToken\n"), 0600))
	gitFixture(t, dir, "commit", "-qam", "change")
	f.sources[i].Head = gitFixture(t, dir, "rev-parse", "HEAD")
}

func (f *corpus) seed(t testing.TB, st Catalog) {
	t.Helper()
	for i, src := range f.sources {
		must(t, st.UpsertRepo(t.Context(), store.Repo{Name: src.Repo, CloneURL: f.origins[src.Repo], IsFork: src.IsFork}))
		ids := []string{readerID}
		if i == 0 {
			ids = append(ids, restrictedID)
		}
		must(t, st.SetRepoPermissions(t.Context(), src.Repo, ids))
	}
}

func openSurreal(t testing.TB, dir string) Catalog {
	t.Helper()
	if os.Getenv("PHEBS_SKIP_SURREAL_TESTS") == "1" {
		t.Skip("requires SurrealDB")
	}
	st, err := store.OpenLocal(t.Context(), dir)
	must(t, err)
	return st
}
func closeCatalog(t testing.TB, st Catalog) {
	if err := st.Close(context.Background()); err != nil {
		t.Error(err)
	}
}
