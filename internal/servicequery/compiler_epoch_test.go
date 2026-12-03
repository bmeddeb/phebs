package servicequery

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/servicecatalog"
	"github.com/bmeddeb/phebs/internal/servicecatalogv3"
)

// TestCompileV3UnchangedServiceAnswersAtEpochHead proves the PHEBS-62 query
// boundary: a service row whose identity last changed at an older commit is
// not rewritten, yet it answers at the repository epoch's HEAD from the
// request root. A legacy summary keeps binding HEAD to the row's own root.
func TestCompileV3UnchangedServiceAnswersAtEpochHead(t *testing.T) {
	t.Parallel()
	older := testV3Scope(t, strings.Repeat("a", 40), 17)
	newer := testV3Scope(t, strings.Repeat("b", 40), 18)
	if older.CurrentRoot.Digest == newer.CurrentRoot.Digest ||
		older.DesiredProjection.GenerationDigest != newer.DesiredProjection.GenerationDigest {
		t.Fatal("fixture is not a source-only commit")
	}

	// The row keeps the provenance of the older root it was last written at.
	scope := newer
	scope.State = older.State
	prepared, err := PrepareV3(scope)
	if err != nil {
		t.Fatalf("unchanged service at the epoch HEAD: %v", err)
	}
	compiled, err := Compile(Request{
		Expression: "PHEBS62_NEEDLE", RevisionSelector: "HEAD",
		Scopes: []PreparedScope{prepared},
	})
	if err != nil {
		t.Fatal(err)
	}
	if compiled.Authority.RevisionCommit != strings.Repeat("b", 40) ||
		compiled.Authority.CurrentCatalogGeneration != newer.CurrentRoot.Digest ||
		compiled.Authority.ActiveCatalogGeneration != newer.CurrentRoot.Digest ||
		compiled.Authority.ActiveSourceGeneration != newer.Summary.ActiveSourceGeneration ||
		compiled.Authority.RepositorySearchGeneration != newer.Search.Digest {
		t.Fatalf("epoch authority = %+v", compiled.Authority)
	}

	for name, mutate := range map[string]func(*V3Scope){
		"epoch names another search": func(value *V3Scope) {
			value.Summary.ActiveSearchGeneration = older.Search.Digest
		},
		"epoch names another root": func(value *V3Scope) {
			value.Summary.ActiveCatalogGeneration = older.CurrentRoot.Digest
			value.Summary.ActiveSourceGeneration = older.Summary.ActiveSourceGeneration
		},
		"no epoch yet": func(value *V3Scope) {
			value.Summary.ActiveCatalogGeneration = ""
			value.Summary.ActiveSourceGeneration = ""
			value.Summary.ActiveSearchGeneration = ""
		},
	} {
		t.Run(name, func(t *testing.T) {
			value := scope
			mutate(&value)
			if err := servicecatalogv3.SetRepositoryStateDigest(&value.Summary); err != nil {
				t.Fatal(err)
			}
			if _, err := PrepareV3(value); !errors.Is(err, ErrInvalidScope) {
				t.Fatalf("mismatched epoch error = %v", err)
			}
		})
	}

	// Before activation the epoch still names the older root: the unchanged
	// row is served from it at the older HEAD while the request root is newer.
	pending := newer
	pending.State = older.State
	pending.ActiveRoot, pending.ActiveProjection = older.CurrentRoot, older.ActiveProjection
	pending.Search = older.Search
	pending.Summary.ActiveCatalogGeneration = older.CurrentRoot.Digest
	pending.Summary.ActiveSourceGeneration = older.Summary.ActiveSourceGeneration
	pending.Summary.ActiveSearchGeneration = older.Search.Digest
	if err := servicecatalogv3.SetRepositoryStateDigest(&pending.Summary); err != nil {
		t.Fatal(err)
	}
	pendingPrepared, err := PrepareV3(pending)
	if err != nil {
		t.Fatalf("unchanged service before activation: %v", err)
	}
	pendingCompiled, err := Compile(Request{
		Expression: "PHEBS62_NEEDLE", RevisionSelector: "HEAD",
		Scopes: []PreparedScope{pendingPrepared},
	})
	if err != nil || pendingCompiled.Authority.RevisionCommit != strings.Repeat("a", 40) ||
		pendingCompiled.Authority.ActiveCatalogGeneration != older.CurrentRoot.Digest {
		t.Fatalf("pending authority = %+v, %v", pendingCompiled.Authority, err)
	}
	pendingAhead := pending
	pendingAhead.Search = newer.Search
	if _, err := PrepareV3(pendingAhead); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("epoch-root service answered at a non-epoch search: %v", err)
	}

	// A stale row cannot borrow the request root's projection.
	stale := scope
	stale.State.ActiveDesiredGeneration = "sha256:" + strings.Repeat("9", 64)
	stale.State.Status = servicecatalog.StatusStale
	if err := servicecatalogv3.SetServiceStateDigest(&stale.State); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareV3(stale); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("stale row borrowed the request root: %v", err)
	}

	// Legacy (pre-PHEBS-62) state still binds HEAD to the row's active root.
	legacy := legacyV3Scope(t, older)
	if _, err := PrepareV3(legacy); err != nil {
		t.Fatalf("legacy scope at its own HEAD: %v", err)
	}
	legacyAhead := legacy
	legacyAhead.Search = newer.Search
	if _, err := PrepareV3(legacyAhead); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("legacy row answered at a later HEAD: %v", err)
	}
}

func legacyV3Scope(t *testing.T, scope V3Scope) V3Scope {
	t.Helper()
	desired, err := servicecatalogv3.LegacyServiceDesiredGeneration(scope.DesiredProjection, 1)
	if err != nil {
		t.Fatal(err)
	}
	scope.State.Schema = servicecatalogv3.LegacyServiceStateSchema
	scope.State.DesiredGeneration, scope.State.ActiveDesiredGeneration = desired, desired
	scope.State.ActiveSearchGeneration = scope.Search.Digest
	if err := servicecatalogv3.SetServiceStateDigest(&scope.State); err != nil {
		t.Fatal(err)
	}
	scope.Summary = servicecatalog.RepositoryState{
		Schema: servicecatalogv3.LegacyRepositoryStateSchema, Repository: testRepository,
		CatalogGeneration:      scope.CurrentRoot.Digest,
		CatalogControlRevision: scope.CurrentControlRevision, CatalogServiceCount: 1,
		LiveServiceCount: 1, CurrentCount: 1, ControlRevision: 4,
		UpdatedAt: time.Date(2026, 8, 31, 12, 1, 0, 0, time.UTC),
	}
	if err := servicecatalogv3.SetRepositoryStateDigest(&scope.Summary); err != nil {
		t.Fatal(err)
	}
	return scope
}
