package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/focusedindex"
	"github.com/bmeddeb/phebs/internal/servicecatalog"
	"github.com/bmeddeb/phebs/internal/servicecatalogv3"
	"github.com/bmeddeb/phebs/internal/store"
)

func TestServiceRuntimePreimageBacklogProgressWithoutLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	st, err := store.OpenLocalMemory(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	const repository = "example.com/acme/backlog-progress"
	commit := strings.Repeat("a", 40)
	if err := st.UpsertRepo(ctx, store.Repo{Name: repository, CloneURL: "https://" + repository + ".git"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRepoIndexed(ctx, repository, commit, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	indexDir := filepath.Join(t.TempDir(), "index")
	exclusiveTurns := 0
	controller := &serviceRuntimeController{
		store: st,
		acquire: func(ctx context.Context) (func(), error) {
			return focusedindex.AcquireMutationLock(ctx, indexDir)
		},
		acquirePreimageCleanup: func(ctx context.Context) (func(), error) {
			exclusiveTurns++
			return focusedindex.AcquireExclusiveMutationLock(ctx, indexDir)
		},
	}
	build := func(version string) servicecatalogv3.Generation {
		t.Helper()
		authority := servicecatalog.Authority{Kind: servicecatalog.AuthorityOperator, ID: "backlog", Version: version}
		generation, err := servicecatalogv3.Build(servicecatalogv3.Binding{
			Repository: repository, Authority: authority,
			Source: servicecatalogv3.Source{
				Kind: servicecatalog.SourceOperator, Path: "/catalog.json", Commit: commit,
				CensusDigest: testRuntimeDigest("b"), FileCount: 1, AcceptedFileCount: 1,
			},
		}, servicecatalog.Catalog{
			Schema: servicecatalog.Schema, Authority: authority,
			Services: []servicecatalog.Service{{Key: "orders", DisplayName: "Orders " + version,
				Disposition: servicecatalog.DispositionAccepted, Origin: servicecatalog.OriginBase}},
			Memberships: []servicecatalog.Membership{{ServiceKey: "orders", Path: "svc",
				Role: servicecatalog.RolePrimary, Origin: servicecatalog.OriginBase}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return generation
	}
	run := func(begin store.ServiceStateV3Begin) {
		t.Helper()
		schedule := begin.Schedule
		for schedule.NextOffset < schedule.TotalItems {
			schedule, err = st.ExpandGenerationSchedule(ctx, repository, schedule.Stage, schedule.Generation)
			if err != nil {
				t.Fatal(err)
			}
		}
		for range begin.Plan.TotalChunks {
			chunk, err := st.ClaimGenerationChunk(ctx, store.GenerationResourceCPU, "backlog-test")
			if err != nil {
				t.Fatal(err)
			}
			_, err = controller.ProcessServiceStateV3Chunk(ctx, *chunk)
			if errors.Is(err, store.ErrServiceStateV3PreimageBacklog) {
				if !store.IsDeferral(err) || !errors.Is(err, store.ErrConflict) {
					t.Fatal("backlog lost its scheduler classification", err)
				}
				// Re-enter the same exact lease after its bounded cleanup.
				_, err = controller.ProcessServiceStateV3Chunk(ctx, *chunk)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := st.CompleteGenerationChunk(ctx, *chunk); err != nil {
				t.Fatal(err)
			}
		}
	}
	var selected store.ServiceRuntimeSelector
	for _, version := range []string{"a", "b", "a-return"} {
		generation := build(version)
		if err := st.PublishServiceCatalogV3Candidate(ctx, generation); err != nil {
			t.Fatal(err)
		}
		reconcile, err := st.BeginServiceStateV3Reconcile(ctx, repository)
		if err != nil {
			t.Fatal(err)
		}
		run(reconcile)
		activation, err := st.BeginServiceStateV3Activation(ctx, repository, testRuntimeDigest("c"))
		if err != nil {
			t.Fatal(err)
		}
		run(activation)
		pointer, err := st.GetServiceCatalogV3CandidatePointer(ctx, repository)
		if err != nil {
			t.Fatal(err)
		}
		summary, err := st.GetServiceStateV3SummaryPoint(ctx, repository)
		if err != nil {
			t.Fatal(err)
		}
		target := store.ServiceRuntimeTarget{
			CatalogRootDigest: pointer.RootDigest, CatalogControlRevision: pointer.ControlRevision,
			StateControlRevision: summary.ControlRevision, StateSummaryDigest: summary.SummaryDigest,
			SearchGenerationDigest:       testRuntimeDigest("c"),
			RelationshipGenerationDigest: generation.Root.Digest, RelationshipRootDigest: generation.Root.Digest,
		}
		if err := st.PinServiceCatalogV3RelationshipReference(ctx, store.ServiceCatalogV3RelationshipReference{
			Repository: repository, CatalogRootDigest: target.CatalogRootDigest,
			CatalogControlRevision: target.CatalogControlRevision, StateControlRevision: target.StateControlRevision,
			StateSummaryDigest: target.StateSummaryDigest, RelationshipGenerationDigest: target.RelationshipGenerationDigest,
			RelationshipRootDigest: target.RelationshipRootDigest,
		}); err != nil {
			t.Fatal(err)
		}
		selected, err = st.SelectServiceRuntimeV3(ctx, store.ServiceRuntimeSelectionRequest{
			Repository: repository, ExpectedControlRevision: selected.ControlRevision,
			ExpectedDigest: selected.Digest, Target: target,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if exclusiveTurns != 1 {
		t.Fatalf("ordinary backlog cleanup turns = %d, want 1", exclusiveTurns)
	}
	if _, err := st.ValidateServiceCatalogV3Precious(ctx); err != nil {
		t.Fatal(err)
	}
}
