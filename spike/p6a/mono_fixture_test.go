package p6a

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bmeddeb/phebs/internal/servicecatalog"
)

// Keep the same operator inputs through edits and cross-bucket moves.
// Both services include shared/, while the large lib/ tree is unowned.
func monoCatalog(t *testing.T) []byte {
	t.Helper()
	c := servicecatalog.Catalog{
		Schema:    servicecatalog.Schema,
		Authority: servicecatalog.Authority{Kind: servicecatalog.AuthorityOperator, ID: "p6b", Version: "v1"},
	}
	for _, key := range []string{"orders", "billing"} {
		c.Services = append(c.Services, servicecatalog.Service{Key: key, DisplayName: key, Disposition: servicecatalog.DispositionAccepted, Origin: servicecatalog.OriginBase})
		c.Memberships = append(c.Memberships,
			servicecatalog.Membership{ServiceKey: key, Path: key, Role: servicecatalog.RolePrimary, Origin: servicecatalog.OriginBase},
			servicecatalog.Membership{ServiceKey: key, Path: "shared", Role: servicecatalog.RoleShared, Origin: servicecatalog.OriginBase})
	}
	for _, path := range []string{"000.txt", "001.txt", "lib", "ignored", ".sourcegraph", "large.txt"} {
		c.Unowned = append(c.Unowned, servicecatalog.UnownedPlacement{Path: path, Origin: servicecatalog.OriginBase})
	}
	data, err := servicecatalog.Canonical(c)
	must(t, err)
	return data
}

// A and stable start together. A later edit of 000.txt changes its size,
// so the direct delta builder can order its two placements unambiguously.
func makeMonoCorpus(t *testing.T) *corpus {
	t.Helper()
	if ctags := os.Getenv("PHEBS_P6B_CTAGS"); ctags != "" {
		t.Setenv("PATH", ctags+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	f := makeCorpus(t, 2)
	f.sources[1].IsFork = false
	dir := f.dirs[0]
	write := func(path string, data []byte) {
		name := filepath.Join(dir, path)
		must(t, os.MkdirAll(filepath.Dir(name), 0700))
		must(t, os.WriteFile(name, data, 0600))
	}
	write("000.txt", []byte("sharedNeedle initialToken baseline\n"))
	write("orders/orders.txt", []byte("sharedNeedle serviceNeedle orders\n"))
	write("billing/client.txt", []byte("sharedNeedle serviceNeedle billing\n"))
	write("shared/common.txt", []byte("sharedNeedle serviceNeedle shared\n"))
	write("shared/feature.go", []byte("package shared\n\nfunc PartitionExample() int { return 42 }\n"))
	write(".sourcegraph/ignore", []byte("ignored/**\n"))
	write("ignored/private.txt", []byte("blockedMarker\n"))
	write("large.txt", append([]byte("oversizedMarker\n"), bytes.Repeat([]byte("x"), monoFileLimit)...))
	// Equal-length text files create ties across all four buckets. Give
	// the first one more payload to exercise skew independently of count.
	for n := 100; n < 347; n++ {
		var body strings.Builder
		body.WriteString("sharedNeedle tieNeedle\n")
		lines := 12
		switch n {
		case 100:
			lines = 500
			body.WriteString("movedMarker\n")
		case 101:
			body.WriteString("deletedMarker\n")
		}
		for j := range lines {
			fmt.Fprintf(&body, "%x\n", sha256.Sum256([]byte(fmt.Sprintf("%d/%d", n, j))))
		}
		write(fmt.Sprintf("lib/%03d.txt", n), []byte(body.String()))
	}
	gitFixture(t, dir, "add", "--all")
	gitFixture(t, dir, "commit", "-qm", "monorepo A")
	gitFixture(t, dir, "tag", "-f", "stable")
	src := &f.sources[0]
	src.Head = gitFixture(t, dir, "rev-parse", "HEAD")
	src.Commits["stable"] = src.Head
	src.Catalog = monoCatalog(t)
	return f
}

func renameMono(t *testing.T, f *corpus) {
	t.Helper()
	const oldPath, newPath = "lib/100.txt", "lib/renamed.txt"
	if monoBucket(oldPath, 4) == monoBucket(newPath, 4) {
		t.Fatal("rename no longer crosses buckets")
	}
	dir := f.dirs[0]
	gitFixture(t, dir, "mv", oldPath, newPath)
	gitFixture(t, dir, "rm", "-q", "lib/101.txt")
	gitFixture(t, dir, "commit", "-qm", "move and delete")
	f.sources[0].Head = gitFixture(t, dir, "rev-parse", "HEAD")
}
