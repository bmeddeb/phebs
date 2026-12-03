package servicecatalogv3

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/servicecatalog"
)

// PHEBS-62: projections for one catalog built at two different source
// commits. Every service's record and placement are unchanged.
func serviceLocalProjections(
	t *testing.T,
	catalog servicecatalog.Catalog,
	commit, census string,
) (Root, []servicecatalog.ServiceProjection) {
	t.Helper()
	binding := testBinding(catalog.Authority)
	binding.Source.Commit = commit
	binding.Source.CensusDigest = rawDigest([]byte(census))
	if catalog.Authority.Kind == servicecatalog.AuthorityCommitted {
		binding.Source.Commit = catalog.Authority.Version
	}
	binding.Source.Kind = servicecatalog.SourceOperator
	binding.Authority = servicecatalog.Authority{
		Kind: servicecatalog.AuthorityOperator, ID: "owner", Version: "v1",
	}
	catalog.Authority = binding.Authority
	generation, err := Build(binding, catalog)
	if err != nil {
		t.Fatal(err)
	}
	projections := []servicecatalog.ServiceProjection{}
	for _, member := range generation.Members {
		if member.Kind != "service" {
			continue
		}
		values, err := ProjectServiceMember(
			generation.Root, generation.Root.ServiceMembers[member.Ordinal], member.Content,
		)
		if err != nil {
			t.Fatal(err)
		}
		projections = append(projections, values...)
	}
	return generation.Root, projections
}

func TestServiceDesiredGenerationIgnoresRepositorySourceGeneration(t *testing.T) {
	catalog := acceptedCatalog(3, false)
	firstRoot, first := serviceLocalProjections(t, catalog, strings.Repeat("a", 40), "census-a")
	secondRoot, second := serviceLocalProjections(t, catalog, strings.Repeat("d", 40), "census-d")
	if firstRoot.Digest == secondRoot.Digest || len(first) != 3 || len(second) != 3 {
		t.Fatalf("fixture roots/projections = %q %q %d %d",
			firstRoot.Digest, secondRoot.Digest, len(first), len(second))
	}
	for index := range first {
		if first[index].SourceGeneration == second[index].SourceGeneration ||
			first[index].CatalogGeneration == second[index].CatalogGeneration {
			t.Fatal("fixture did not change the repository-wide generation")
		}
		if first[index].GenerationDigest != second[index].GenerationDigest {
			t.Fatalf("%s: source-only commit changed the projection digest",
				first[index].Service.Key)
		}
		left, err := ServiceDesiredGeneration(first[index], 1)
		if err != nil {
			t.Fatal(err)
		}
		right, err := ServiceDesiredGeneration(second[index], 1)
		if err != nil {
			t.Fatal(err)
		}
		if left != right {
			t.Fatalf("%s: source-only commit changed the desired generation",
				first[index].Service.Key)
		}
		reincarnated, err := ServiceDesiredGeneration(first[index], 2)
		if err != nil || reincarnated == left {
			t.Fatalf("incarnation did not change the desired generation: %v", err)
		}
		legacyLeft, err := LegacyServiceDesiredGeneration(first[index], 1)
		if err != nil {
			t.Fatal(err)
		}
		legacyRight, err := LegacyServiceDesiredGeneration(second[index], 1)
		if err != nil {
			t.Fatal(err)
		}
		if legacyLeft == legacyRight || legacyLeft == left {
			t.Fatal("legacy desired generation lost its source binding or domain")
		}
	}

	renamed := acceptedCatalog(3, false)
	renamed.Services[1].DisplayName += "-b"
	_, third := serviceLocalProjections(t, renamed, strings.Repeat("e", 40), "census-e")
	for index := range first {
		changed := first[index].GenerationDigest != third[index].GenerationDigest
		if changed != (index == 1) {
			t.Fatalf("%s: display-name rename changed=%t", first[index].Service.Key, changed)
		}
	}
}

func serviceLocalState(
	t *testing.T,
	projection servicecatalog.ServiceProjection,
) servicecatalog.ServiceState {
	t.Helper()
	desired, err := ServiceDesiredGeneration(projection, 1)
	if err != nil {
		t.Fatal(err)
	}
	state := servicecatalog.ServiceState{
		Schema: ServiceStateSchema, Repository: projection.Repository,
		ServiceKey: projection.Service.Key, DisplayName: projection.Service.DisplayName,
		Disposition: projection.Service.Disposition, Origin: projection.Service.Origin,
		Successors: []string{}, Incarnation: 1, DesiredGeneration: desired,
		DesiredSourceGeneration:  projection.SourceGeneration,
		DesiredCatalogGeneration: projection.CatalogGeneration,
		ActiveDesiredGeneration:  desired,
		ActiveSourceGeneration:   projection.SourceGeneration,
		ActiveCatalogGeneration:  projection.CatalogGeneration,
		Status:                   servicecatalog.StatusCurrent, ControlRevision: 1,
		ChangedAt: time.Unix(1, 0).UTC(),
	}
	if err := SetServiceStateDigest(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestCurrentStateProjectionServesUnchangedRowFromLaterRoot(t *testing.T) {
	catalog := acceptedCatalog(2, false)
	_, first := serviceLocalProjections(t, catalog, strings.Repeat("a", 40), "census-a")
	_, second := serviceLocalProjections(t, catalog, strings.Repeat("d", 40), "census-d")
	state := serviceLocalState(t, first[0])

	if err := ValidateStateProjection(state, first[0], true); err != nil {
		t.Fatalf("pinned root active projection: %v", err)
	}
	if err := ValidateStateProjection(state, second[0], false); err != nil {
		t.Fatalf("later root desired projection: %v", err)
	}
	if err := ValidateStateProjection(state, second[0], true); !errors.Is(err, ErrInvalid) {
		t.Fatalf("root-exact active validation accepted a later root: %v", err)
	}
	if err := ValidateCurrentStateProjection(state, second[0]); err != nil {
		t.Fatalf("current row from later root: %v", err)
	}
	if err := ValidateCurrentStateProjection(state, second[1]); !errors.Is(err, ErrInvalid) {
		t.Fatalf("current row accepted a sibling projection: %v", err)
	}

	// The provenance root's own projection must keep an exact source binding.
	wrongSource := state
	wrongSource.DesiredSourceGeneration = second[0].SourceGeneration
	wrongSource.ActiveSourceGeneration = second[0].SourceGeneration
	if err := SetServiceStateDigest(&wrongSource); err != nil {
		t.Fatal(err)
	}
	if err := ValidateStateProjection(wrongSource, first[0], false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("provenance root accepted a different source generation: %v", err)
	}

	// A stale row (active identity differs) never borrows a later root.
	stale := state
	stale.ActiveDesiredGeneration = "sha256:" + strings.Repeat("9", 64)
	stale.Status = servicecatalog.StatusStale
	if err := SetServiceStateDigest(&stale); err != nil {
		t.Fatal(err)
	}
	if err := ValidateCurrentStateProjection(stale, second[0]); !errors.Is(err, ErrInvalid) {
		t.Fatalf("stale row borrowed a later root: %v", err)
	}
}

func TestServiceStatePoliciesSeparateRowSearchAndSummaryEpoch(t *testing.T) {
	catalog := acceptedCatalog(1, false)
	root, projections := serviceLocalProjections(t, catalog, strings.Repeat("a", 40), "census-a")
	state := serviceLocalState(t, projections[0])
	search := "sha256:" + strings.Repeat("4", 64)

	withSearch := state
	withSearch.ActiveSearchGeneration = search
	if err := SetServiceStateDigest(&withSearch); err != nil {
		t.Fatal(err)
	}
	if err := ValidateServiceState(withSearch, true); err == nil {
		t.Fatal("v2 row carried a repository search generation")
	}

	// A legacy row keeps its per-row search and its source-bound identity.
	legacyDesired, err := LegacyServiceDesiredGeneration(projections[0], 1)
	if err != nil {
		t.Fatal(err)
	}
	legacy := withSearch
	legacy.Schema = LegacyServiceStateSchema
	legacy.DesiredGeneration, legacy.ActiveDesiredGeneration = legacyDesired, legacyDesired
	if err := SetServiceStateDigest(&legacy); err != nil {
		t.Fatal(err)
	}
	if err := ValidateServiceState(legacy, true); err != nil {
		t.Fatalf("legacy row: %v", err)
	}
	for _, active := range []bool{false, true} {
		if err := ValidateStateProjection(legacy, projections[0], active); err != nil {
			t.Fatalf("legacy projection active=%t: %v", active, err)
		}
	}
	if err := ValidateCurrentStateProjection(legacy, projections[0]); err == nil {
		t.Fatal("legacy row used the v2 current-row path")
	}

	source, err := SourceGenerationDigest(root)
	if err != nil {
		t.Fatal(err)
	}
	summary := servicecatalog.RepositoryState{
		Schema: RepositoryStateSchema, Repository: root.Binding.Repository,
		CatalogGeneration: root.Digest, CatalogControlRevision: 1,
		CatalogServiceCount: 1, LiveServiceCount: 1, CurrentCount: 1,
		ControlRevision: 2, UpdatedAt: time.Unix(2, 0).UTC(),
	}
	if err := SetRepositoryStateDigest(&summary); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRepositoryState(summary, true); err != nil {
		t.Fatalf("summary before first activation: %v", err)
	}
	if _, _, _, ok := RepositoryEpoch(summary); ok {
		t.Fatal("summary before first activation reported an epoch")
	}
	epoch := summary
	epoch.ActiveCatalogGeneration, epoch.ActiveSourceGeneration = root.Digest, source
	epoch.ActiveSearchGeneration = search
	if err := SetRepositoryStateDigest(&epoch); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRepositoryState(epoch, true); err != nil {
		t.Fatalf("activated summary: %v", err)
	}
	if epoch.SummaryDigest == summary.SummaryDigest {
		t.Fatal("summary digest does not bind the activated epoch")
	}
	if gotRoot, gotSource, gotSearch, ok := RepositoryEpoch(epoch); !ok ||
		gotRoot != root.Digest || gotSource != source || gotSearch != search {
		t.Fatalf("epoch = %q %q %q %t", gotRoot, gotSource, gotSearch, ok)
	}
	for name, mutate := range map[string]func(*servicecatalog.RepositoryState){
		"partial epoch": func(value *servicecatalog.RepositoryState) {
			value.ActiveSearchGeneration = ""
		},
		"stale under its own epoch": func(value *servicecatalog.RepositoryState) {
			value.CurrentCount, value.StaleCount = 0, 1
		},
		"legacy schema epoch": func(value *servicecatalog.RepositoryState) {
			value.Schema = LegacyRepositoryStateSchema
		},
	} {
		t.Run(name, func(t *testing.T) {
			value := epoch
			mutate(&value)
			if err := SetRepositoryStateDigest(&value); err != nil {
				t.Fatal(err)
			}
			if err := ValidateRepositoryState(value, true); err == nil {
				t.Fatal("invalid summary epoch was admitted")
			}
		})
	}
}
