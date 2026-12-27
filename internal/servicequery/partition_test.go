package servicequery

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/bmeddeb/phebs/internal/repositoryindex"
	"github.com/bmeddeb/phebs/internal/servicecatalog"
)

// Reuse the direct compiler's catalog, state and HEAD + tag fixture.
// Partition preparation consumes a verified source root, never a direct
// shard manifest. No physical members are needed to exercise the compiler.
func partitionFixture(t *testing.T) (Scope, repositoryindex.SourceManifest, string) {
	t.Helper()
	pub := testPublicationWithRoles(t, strings.Repeat("1", 40))
	state, summary := testState(t, pub, pub, servicecatalog.StatusCurrent)
	root := digest("test-partition\x00", []byte(pub.SourceCommit))
	state.ActiveSearchGeneration = root
	if err := servicecatalog.SetServiceStateDigest(&state); err != nil {
		t.Fatal(err)
	}
	search := testSearchManifest(t, pub.SourceCommit)
	src := repositoryindex.SourceManifest{
		Schema: repositoryindex.SourceManifestSchema, Repository: testRepository,
		CensusPolicy: repositoryindex.CensusPolicy, Revisions: slices.Clone(search.Revisions),
		Members: []repositoryindex.SourceMember{},
	}
	for i, rev := range src.Revisions {
		src.RevisionMembers = append(src.RevisionMembers, repositoryindex.RevisionMember{
			Ordinal: i, Selector: rev.Selector, Branch: rev.Branch, Commit: rev.Commit,
			Digest: digest("phebs-repository-source-revision-v1\x00", nil),
		})
	}
	var err error
	src.Digest, err = repositoryindex.SourceManifestDigest(src)
	if err != nil {
		t.Fatal(err)
	}
	return Scope{CurrentCatalog: pub, ActiveCatalog: pub, Summary: summary, State: state}, src, root
}

func TestPartitionScopeIsolation(t *testing.T) {
	t.Parallel()
	s, src, root := partitionFixture(t)
	p, err := PreparePartition(s, src, root)
	if err != nil {
		t.Fatal(err)
	}
	a, paths, err := p.Bind("needle")
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidatePartitionAuthority(a); err != nil {
		t.Fatal(err)
	}
	if a.TopologyPolicy != PartitionTopology || a.RevisionSelector != "HEAD" || a.RevisionBranch != "HEAD" ||
		a.RevisionCommit != src.Revisions[0].Commit || a.RepositorySourceGeneration != src.Digest ||
		a.RepositorySearchGeneration != root || !slices.Equal(paths, []string{"service", "typed/index.scip"}) {
		t.Fatalf("unexpected authority %+v, paths %v", a, paths)
	}
	paths[0] = "other"
	again, fresh, err := p.Bind("needle")
	if err != nil || again != a || !slices.Equal(fresh, []string{"service", "typed/index.scip"}) {
		t.Fatalf("participant mutated prepared scope: %v, %v", fresh, err)
	}

	if err := ValidateAuthority(a); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("direct authority check returned %v", err)
	}
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeAuthority(raw); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("direct cursor accepted partition authority: %v", err)
	}
	s.Search = testSearchManifest(t, s.CurrentCatalog.SourceCommit)
	s.State.ActiveSearchGeneration = s.Search.Digest
	if err := servicecatalog.SetServiceStateDigest(&s.State); err != nil {
		t.Fatal(err)
	}
	direct, err := Compile(Request{Expression: "needle", RevisionSelector: "HEAD", Scopes: []PreparedScope{mustPrepare(t, s)}})
	if err != nil {
		t.Fatal(err)
	}
	worker, err := PartitionPaths(fresh)
	if err != nil {
		t.Fatal(err)
	}
	_, _, got := queryAtoms(worker)
	_, _, want := queryAtoms(direct.Query)
	if len(got) != a.PathCount || !slices.Equal(got, want) {
		t.Fatalf("worker paths %v differ from direct paths %v", got, want)
	}
	if err := ValidatePartitionAuthority(direct.Authority); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("partition accepted direct authority: %v", err)
	}
	s.Search.TopologyPolicy = PartitionTopology
	s.Search.Digest, err = repositoryindex.SearchManifestDigest(s.Search)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Prepare(s); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("direct preparation accepted partition policy: %v", err)
	}

	// Invalid fields remain inadmissible even with matching checksums.
	for name, edit := range map[string]func(*Authority){
		"selector": func(a *Authority) { a.RevisionSelector = "release" },
		"branch":   func(a *Authority) { a.RevisionBranch = src.Revisions[1].Branch },
		"stale":    func(a *Authority) { a.Status = servicecatalog.StatusStale },
		"catalog":  func(a *Authority) { a.ActiveCatalogGeneration = digest("other", nil) },
	} {
		t.Run(name, func(t *testing.T) {
			bad := a
			edit(&bad)
			var err error
			bad.Digest, err = authorityDigest(bad)
			if err != nil {
				t.Fatal(err)
			}
			if err := ValidatePartitionAuthority(bad); !errors.Is(err, ErrInvalidScope) {
				t.Fatalf("accepted out-of-policy authority: %v", err)
			}
		})
	}
}

func TestPartitionPreparationRejectsInvalidBindings(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"invalid-root", "other-root", "corrupt-census", "other-head", "selector", "stale", "other-catalog"} {
		t.Run(name, func(t *testing.T) {
			s, src, root := partitionFixture(t)
			switch name {
			case "invalid-root":
				root = "not-a-digest"
			case "other-root":
				root = digest("other", nil)
			case "corrupt-census":
				src.Digest = digest("corrupt", nil)
			case "other-head", "selector":
				if name == "other-head" {
					src.Revisions[0].Commit = strings.Repeat("2", 40)
					src.RevisionMembers[0].Commit = src.Revisions[0].Commit
				} else {
					src.Revisions[0].Selector = "tip"
					src.RevisionMembers[0].Selector = "tip"
				}
				var err error
				src.Digest, err = repositoryindex.SourceManifestDigest(src)
				if err != nil {
					t.Fatal(err)
				}
			case "stale":
				s.State.Status = servicecatalog.StatusStale
			case "other-catalog":
				s.ActiveCatalog = testPublicationWithRoles(t, strings.Repeat("3", 40))
			}
			if _, err := PreparePartition(s, src, root); err == nil {
				t.Fatal("invalid partition scope admitted")
			}
		})
	}
}

func TestPartitionPathBounds(t *testing.T) {
	t.Parallel()
	paths := make([]string, servicecatalog.MaxServicePaths)
	for i := range paths {
		paths[i] = fmt.Sprintf("%03d/", i) + strings.Repeat("x", servicecatalog.MaxServicePathBytes/len(paths)-4)
	}
	if _, err := PartitionPaths(paths); err != nil {
		t.Fatal(err)
	}
	moreBytes := slices.Clone(paths)
	moreBytes[0] += "x"
	tooMany := make([]string, len(paths)+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("p%d", i)
	}
	for name, bad := range map[string][]string{
		"empty": nil, "absolute": {"/service"}, "alias": {"service/../private"}, "option": {"-service"},
		"count": tooMany, "bytes": moreBytes,
	} {
		t.Run(name, func(t *testing.T) {
			if q, err := PartitionPaths(bad); q != nil || !errors.Is(err, ErrInvalidScope) {
				t.Fatalf("unexpected predicate or error: %v, %v", q, err)
			}
		})
	}
}
