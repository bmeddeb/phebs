package store

import (
	"context"
	"errors"
	"fmt"
	"testing"

	surrealdb "github.com/surrealdb/surrealdb.go"

	"github.com/bmeddeb/phebs/internal/servicecatalog"
)

func TestServiceStateV3PreimageBacklogBoundedCleanup(t *testing.T) {
	fixture := newServiceRuntimeSelectorFixture(t)
	ctx := t.Context()
	selectedTarget := fixture.v3
	selected, err := fixture.store.SelectServiceRuntimeV3(ctx, ServiceRuntimeSelectionRequest{
		Repository: fixture.repository, Target: fixture.v3,
	})
	if err != nil {
		t.Fatal(err)
	}
	check := func(want int) {
		t.Helper()
		deleted, err := fixture.store.DrainServiceStateV3PreimageBacklog(ctx, fixture.repository)
		if err != nil || deleted != want {
			t.Fatalf("backlog cleanup = %d, %v, want %d", deleted, err, want)
		}
		if err := fixture.store.ValidateServiceRuntimeDatabaseTarget(ctx, fixture.repository, ServiceRuntimeV3,
			selectedTarget); err != nil {
			t.Fatal("selected target lost during cleanup", err)
		}
	}
	check(0)
	services := make([]servicecatalog.Service, 18)
	for index := range services {
		services[index] = servicecatalog.Service{
			Key: fmt.Sprintf("service-%02d", index), DisplayName: fmt.Sprintf("Service %02d", index),
			Disposition: servicecatalog.DispositionAccepted, Origin: servicecatalog.OriginBase,
		}
	}
	services[0].Key, services[0].DisplayName = "orders", "Orders V3"
	target := preimageHandoffTarget(t, fixture, "backlog-b", services)
	check(0) // The preimage still belongs to the selected A snapshot.
	selectTarget := func(target ServiceRuntimeTarget) {
		t.Helper()
		selected, err = fixture.store.SelectServiceRuntimeV3(ctx, ServiceRuntimeSelectionRequest{
			Repository: fixture.repository, Target: target,
			ExpectedControlRevision: selected.ControlRevision, ExpectedDigest: selected.Digest,
		})
		if err != nil {
			t.Fatal(err)
		}
		selectedTarget = target
	}
	selectTarget(target)
	check(1)
	for index := range services {
		services[index].DisplayName += " changed"
	}
	target = preimageHandoffTarget(t, fixture, "backlog-c", services)
	check(0)
	selectTarget(target)
	check(MaxServiceCatalogV3OrphanDelete)
	check(3) // Eighteen changed rows plus their summary, across two turns.
	check(0)
	if _, err := fixture.store.ValidateServiceCatalogV3Precious(ctx); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if deleted, err := fixture.store.DrainServiceStateV3PreimageBacklog(canceled, fixture.repository); deleted != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled cleanup = %d, %v", deleted, err)
	}
}

func TestServiceStateV3PreimageBacklogRefusesInvalidOwnership(t *testing.T) {
	for _, mode := range []string{"malformed_summary", "orphan", "foreign_owner"} {
		t.Run(mode, func(t *testing.T) {
			fixture := newServiceRuntimeSelectorFixture(t)
			ctx := t.Context()
			if _, err := fixture.store.SelectServiceRuntimeV3(ctx, ServiceRuntimeSelectionRequest{
				Repository: fixture.repository, Target: fixture.v3,
			}); err != nil {
				t.Fatal(err)
			}
			preimageHandoffTarget(t, fixture, "backlog-invalid", []servicecatalog.Service{{
				Key: "orders", DisplayName: "Changed orders", Disposition: servicecatalog.DispositionAccepted,
				Origin: servicecatalog.OriginBase,
			}})
			query := "UPDATE service_state_v3_repository_preimage SET snapshot_digest = 'malformed' WHERE repository = $repository"
			switch mode {
			case "orphan":
				query = "DELETE service_state_v3_repository_preimage WHERE repository = $repository"
			case "foreign_owner":
				query = "UPDATE $owner SET repository = 'example.com/foreign/owner'"
			}
			if _, err := surrealdb.Query[any](ctx, fixture.store.db, query, map[string]any{
				"repository": fixture.repository, "owner": serviceCatalogV3LifecycleID(fixture.v3.CatalogRootDigest),
			}); err != nil {
				t.Fatal(err)
			}
			if deleted, err := fixture.store.DrainServiceStateV3PreimageBacklog(ctx, fixture.repository); err == nil || deleted != 0 {
				t.Fatalf("invalid ownership cleanup = %d, %v", deleted, err)
			}
			rows, err := surrealdb.Query[[]serviceStateRec](ctx, fixture.store.db,
				"SELECT * FROM service_state_v3_preimage WHERE repository = $repository",
				map[string]any{"repository": fixture.repository})
			if err != nil || len(firstDomainRows(rows)) != 1 {
				t.Fatalf("invalid ownership deleted protected row: %+v, %v", rows, err)
			}
		})
	}
}
