//go:build postgresintegration

package store_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/bmeddeb/phebs/internal/config"
	v3 "github.com/bmeddeb/phebs/internal/servicecatalogv3"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
	"github.com/jackc/pgx/v5"
)

func serviceAdmin(t *testing.T, name string) *pgx.Conn {
	t.Helper()
	admin, err := pgx.Connect(t.Context(), fmt.Sprintf("host=%s port=%s user=phebs_migrator dbname=%s sslmode=disable", os.Getenv("PHEBS_TEST_SOCKET"), os.Getenv("PHEBS_TEST_PORT"), name))
	mustService(t, err)
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	return admin
}

func serviceTargetRequest(t *testing.T, db *postgres.Store, prior store.ServiceRuntimeSelector, id byte) store.ServiceRuntimeSelectionRequest {
	t.Helper()
	ctx := t.Context()
	v, err := db.GetServiceStateV3Summary(ctx, serviceRepo)
	mustService(t, err)
	r := store.ServiceCatalogV3RelationshipReference{Repository: serviceRepo, CatalogRootDigest: v.CatalogGeneration, CatalogControlRevision: v.CatalogControlRevision, StateControlRevision: v.ControlRevision, StateSummaryDigest: v.SummaryDigest, RelationshipGenerationDigest: candidateDigest(id), RelationshipRootDigest: candidateDigest(id + 1)}
	mustService(t, db.PinServiceCatalogV3RelationshipReference(ctx, r))
	return store.ServiceRuntimeSelectionRequest{Repository: serviceRepo, ExpectedControlRevision: prior.ControlRevision, ExpectedDigest: prior.Digest, Target: store.ServiceRuntimeTarget{
		CatalogRootDigest: r.CatalogRootDigest, CatalogControlRevision: r.CatalogControlRevision, StateControlRevision: r.StateControlRevision, StateSummaryDigest: r.StateSummaryDigest,
		SearchGenerationDigest: v.ActiveSearchGeneration, RelationshipGenerationDigest: r.RelationshipGenerationDigest, RelationshipRootDigest: r.RelationshipRootDigest}}
}

func TestPostgresServiceRecovery(t *testing.T) {
	ctx := t.Context()
	const name = "phebs_service_fault"
	port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
	mustService(t, err)
	cfg := config.Storage{Backend: "postgresql", Postgres: &config.Postgres{Host: os.Getenv("PHEBS_TEST_SOCKET"), Port: uint16(port), Database: name, MaxConns: 6}}
	dir := t.TempDir()
	mustService(t, postgres.Migrate(ctx, cfg))
	db, err := postgres.Open(ctx, cfg, dir)
	mustService(t, err)
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	restart := func() {
		t.Helper()
		mustService(t, db.Close(ctx))
		db, err = postgres.Open(ctx, cfg, dir)
		mustService(t, err)
	}
	seedServices(t, db)
	admin := serviceAdmin(t, name)
	exec := func(sql string) {
		t.Helper()
		_, err := admin.Exec(ctx, sql)
		mustService(t, err)
	}
	mustService(t, db.PublishServiceCatalogV3Candidate(ctx, servicesFixture(t, 2, "first", "Before")))
	runServices(t, db, "")
	runServices(t, db, candidateDigest('a'))
	first, err := db.SelectServiceRuntimeV3(ctx, serviceTargetRequest(t, db, store.ServiceRuntimeSelector{}, '1'))
	mustService(t, err)
	assertSelected := func(sel store.ServiceRuntimeSelector, display string) {
		t.Helper()
		mustService(t, db.ConfirmServiceRuntimeSelector(ctx, sel))
		reader, err := store.NewServiceStateV3Reader(db, v3.NewDefaultReadCache())
		mustService(t, err)
		read, err := reader.OpenServiceSelected(ctx, sel, "svc-0000")
		mustService(t, err)
		defer read.Close()
		if read.Entry.State.DisplayName != display || read.Summary.SummaryDigest != sel.StateSummaryDigest || read.Root.Digest != sel.CatalogRootDigest {
			t.Fatal("mixed generation")
		}
		mustService(t, reader.Confirm(ctx, read))
	}
	mustService(t, db.PublishServiceCatalogV3Candidate(ctx, servicesFixture(t, 1, "second", "After")))
	runServices(t, db, "")
	removed, err := db.GetServiceStateV3Point(ctx, serviceRepo, "svc-0001")
	mustService(t, err)
	if !removed.Removed || removed.Incarnation != 1 {
		t.Fatal("missing tombstone")
	}
	startServices(t, db, candidateDigest('b'))
	stale, err := db.ClaimGenerationChunk(ctx, store.GenerationResourceCPU, "lost")
	mustService(t, err)
	if err := db.CompleteGenerationChunk(ctx, *stale); !errors.Is(err, store.ErrGenerationStale) {
		t.Fatalf("premature completion: %v", err)
	}
	_, err = db.ProcessServiceStateV3Chunk(ctx, *stale)
	mustService(t, err)
	// Simulate losing the worker after its prefix committed.
	restart()
	assertSelected(first, "Before")
	replay, err := db.ProcessServiceStateV3Chunk(ctx, *stale)
	mustService(t, err)
	if replay.Applied != 0 {
		t.Fatal("reapplied activation")
	}
	mustService(t, db.CompleteGenerationChunk(ctx, *stale))
	runServices(t, db, candidateDigest('b'))
	request := serviceTargetRequest(t, db, first, '3')
	exec("REVOKE UPDATE ON phebs.service_selector FROM phebs_runtime")
	if _, err := db.SelectServiceRuntimeV3(ctx, request); err == nil {
		t.Fatal("fault did not interrupt CAS")
	}
	exec("GRANT UPDATE ON phebs.service_selector TO phebs_runtime")
	restart()
	assertSelected(first, "Before")
	second, err := db.SelectServiceRuntimeV3(ctx, request)
	mustService(t, err)
	restart()
	assertSelected(second, "After")
	if _, err := db.SelectServiceRuntimeV3(ctx, request); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("replayed CAS: %v", err)
	}
	mustService(t, db.PublishServiceCatalogV3Candidate(ctx, servicesFixture(t, 2, "third", "Recreated")))
	runServices(t, db, "")
	runServices(t, db, candidateDigest('c'))
	if _, err := db.ProcessServiceStateV3Chunk(ctx, *stale); err == nil {
		t.Fatal("accepted obsolete activation")
	}
	row, err := db.GetServiceStateV3Point(ctx, serviceRepo, "svc-0001")
	mustService(t, err)
	if row.Removed || row.Incarnation != 2 {
		t.Fatal("wrong new incarnation")
	}
	assertSelected(second, "After")
	mustService(t, db.RestoreSelectedServiceStateV3ForRestore(ctx))
	restart()
	assertSelected(second, "After")
	restored, err := db.GetServiceStateV3SummaryPoint(ctx, serviceRepo)
	mustService(t, err)
	if restored.ControlRevision != second.StateControlRevision || restored.SummaryDigest != second.StateSummaryDigest {
		t.Fatal("wrong restored summary")
	}
	row, err = db.GetServiceStateV3Point(ctx, serviceRepo, "svc-0001")
	mustService(t, err)
	if !row.Removed || row.Incarnation != 1 {
		t.Fatal("restore lost tombstone")
	}
	mustService(t, db.Close(ctx))
	exec("UPDATE phebs.service_summary SET digest='corrupted' WHERE revision=(SELECT revision FROM phebs.service_selector)")
	broken, err := postgres.Open(ctx, cfg, dir)
	if broken != nil {
		_ = broken.Close(ctx)
		t.Fatal("served damaged selected summary")
	}
	if !errors.Is(err, store.ErrConflict) {
		t.Fatalf("wrong startup failure: %v", err)
	}
}

func TestPostgresServiceDelta(t *testing.T) {
	ctx := t.Context()
	const name = "phebs_service_delta"
	db := postgresFixture(t, name)()
	seedServices(t, db)
	admin := serviceAdmin(t, name)
	count := func() int {
		t.Helper()
		var n int
		mustService(t, admin.QueryRow(ctx, "SELECT count(*) FROM phebs.service_state").Scan(&n))
		return n
	}
	const size = 513
	g := servicesFixture(t, size, "large", "Before")
	mustService(t, db.PublishServiceCatalogV3Candidate(ctx, g))
	if runServices(t, db, "") != size || runServices(t, db, candidateDigest('a')) != size {
		t.Fatal("cold service counts")
	}
	old, err := db.SelectServiceRuntimeV3(ctx, serviceTargetRequest(t, db, store.ServiceRuntimeSelector{}, '1'))
	mustService(t, err)
	before := count()
	mustService(t, db.PublishServiceCatalogV3Candidate(ctx, g))
	if !startServices(t, db, "").Noop || !startServices(t, db, candidateDigest('a')).Noop || count() != before {
		t.Fatal("unchanged rows rewritten")
	}
	mustService(t, db.PublishServiceCatalogV3Candidate(ctx, servicesFixture(t, size, "changed", "After")))
	if runServices(t, db, "") != 1 || runServices(t, db, candidateDigest('b')) != 1 || count() != before+2 {
		t.Fatal("unexpected service delta")
	}
	var turns, maxBatch int
	for {
		n, err := db.DrainServiceStateV3PreimageBacklog(ctx, serviceRepo)
		mustService(t, err)
		if n == 0 {
			break
		}
		turns++
		maxBatch = max(maxBatch, n)
		if n > store.MaxServiceCatalogV3OrphanDelete || turns > size {
			t.Fatal("unbounded drain")
		}
	}
	row, err := db.GetServiceStateV3PointSnapshot(ctx, serviceRepo, "svc-0000", old.StateControlRevision, old.StateSummaryDigest)
	mustService(t, err)
	if row.DisplayName != "Before" || count() != size+1 {
		t.Fatalf("lost selected row or retained stale rows: %d", count())
	}
	next, err := db.SelectServiceRuntimeV3(ctx, serviceTargetRequest(t, db, old, '3'))
	mustService(t, err)
	drain, err := db.DrainServiceStateV3PreimageHandoff(ctx, next)
	mustService(t, err)
	if !drain.Done || count() != size {
		t.Fatal("old versions survived handoff")
	}
	t.Logf("services=%d initial=%d unchanged=0 single change=2 drain turns=%d max=%d after=%d", size, before, turns, maxBatch, count())
}
