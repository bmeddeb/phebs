//go:build postgresintegration

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	sc "github.com/bmeddeb/phebs/internal/servicecatalog"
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

type serviceTargetStore interface {
	GetServiceStateV3Summary(context.Context, string) (*sc.RepositoryState, error)
	PinServiceCatalogV3RelationshipReference(context.Context, store.ServiceCatalogV3RelationshipReference) error
}

func serviceTargetRequest(t *testing.T, db serviceTargetStore, prior store.ServiceRuntimeSelector, id byte) store.ServiceRuntimeSelectionRequest {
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

func checkSelectedService(t *testing.T, db interface {
	store.ServiceStateV3ReadSource
	store.ServiceRuntimeSelectorReader
}, sel store.ServiceRuntimeSelector, display string) {
	ctx := t.Context()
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
		checkSelectedService(t, db, sel, display)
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
	// Neither a partial activation nor cleanup can release the selected
	// historical view, even when there is no additional rollback allowance.
	cursor := ""
	for range 6 {
		done := measureRetention(t, "selected-service")
		sweep, err := db.SweepServiceCatalogV3Lifecycle(ctx, cursor, 1, 1, 1)
		mustService(t, err)
		done(sweep.Deleted)
		if sweep.Deleted > 1 || sweep.RetiredLogicalBytes != 0 {
			t.Fatal(sweep)
		}
		cursor = sweep.Cursor
	}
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

// SQL filters in the PostgreSQL adapter depend on these persisted names.
func TestPostgresServiceSQLFields(t *testing.T) {
	check := func(v any, names ...string) {
		t.Helper()
		raw, err := json.Marshal(v)
		mustService(t, err)
		var fields map[string]json.RawMessage
		mustService(t, json.Unmarshal(raw, &fields))
		for _, name := range names {
			if _, ok := fields[name]; !ok {
				t.Errorf("%T missing SQL field %q", v, name)
			}
		}
	}
	check(sc.ServiceState{}, "Removed", "Disposition", "Status", "ActiveSearchGeneration")
	check(store.ServiceRuntimeSelector{}, "RelationshipGenerationDigest")
}

func TestPostgresServiceDelta(t *testing.T) {
	ctx := t.Context()
	const name = "phebs_service_delta"
	db := postgresFixture(t, name)()
	seedServices(t, db)
	admin := serviceAdmin(t, name)
	// Count inserts separately from retained rows. An unchanged count alone
	// cannot distinguish a no-op from a delete followed by a rewrite.
	_, err := admin.Exec(ctx, `CREATE TABLE phebs.service_writes(op text,n integer);
 GRANT INSERT ON phebs.service_writes TO phebs_runtime;
 CREATE FUNCTION phebs.record_writes() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN INSERT INTO phebs.service_writes SELECT TG_OP,count(*) FROM changed; RETURN NULL; END $$;
 CREATE TRIGGER count_inserts AFTER INSERT ON phebs.service_state REFERENCING NEW TABLE AS changed
 FOR EACH STATEMENT EXECUTE FUNCTION phebs.record_writes();
 CREATE TRIGGER count_deletes AFTER DELETE ON phebs.service_state REFERENCING OLD TABLE AS changed
 FOR EACH STATEMENT EXECUTE FUNCTION phebs.record_writes()`)
	mustService(t, err)
	const size = 513
	check := func(rows, summaries, writes int) {
		t.Helper()
		var got, n, ins, largest int
		mustService(t, admin.QueryRow(ctx, `SELECT (SELECT count(*) FROM phebs.service_state),
 (SELECT count(*) FROM phebs.service_summary),sum(n) FILTER(WHERE op='INSERT'),
 coalesce(max(n) FILTER(WHERE op='DELETE'),0) FROM phebs.service_writes`).Scan(&got, &n, &ins, &largest))
		if got != rows || n != summaries || ins != writes || largest > store.MaxServiceCatalogV3OrphanDelete {
			t.Fatalf("rows=%d summaries=%d inserts=%d max delete=%d", got, n, ins, largest)
		}
	}
	g := servicesFixture(t, size, "large", "Before")
	mustService(t, db.PublishServiceCatalogV3Candidate(ctx, g))
	if runServices(t, db, "") != size || runServices(t, db, candidateDigest('a')) != size {
		t.Fatal("cold service count")
	}
	old, err := db.SelectServiceRuntimeV3(ctx, serviceTargetRequest(t, db, store.ServiceRuntimeSelector{}, '1'))
	mustService(t, err)
	check(size, 1, size*2)
	mustService(t, db.PublishServiceCatalogV3Candidate(ctx, g))
	if !startServices(t, db, "").Noop || !startServices(t, db, candidateDigest('a')).Noop {
		t.Fatal("unchanged sync scheduled work")
	}
	check(size, 1, size*2)
	for i := range 3 {
		label := fmt.Sprintf("changed-%d", i)
		mustService(t, db.PublishServiceCatalogV3Candidate(ctx, servicesFixture(t, size, label, label)))
		if b := startServices(t, db, ""); b.Plan.RemovalChunks != 0 {
			t.Fatal("scheduled redundant removals")
		}
		if runServices(t, db, "") != 1 || runServices(t, db, candidateDigest('b'+byte(i))) != 1 {
			t.Fatal("unexpected service delta")
		}
		check(size+1, 2, size*2+2*(i+1))
	}
	row, err := db.GetServiceStateV3PointSnapshot(ctx, serviceRepo, "svc-0000", old.StateControlRevision, old.StateSummaryDigest)
	mustService(t, err)
	if row.DisplayName != "Before" {
		t.Fatal("lost selected service")
	}
	_, err = db.SelectServiceRuntimeV3(ctx, serviceTargetRequest(t, db, old, '3'))
	mustService(t, err)
	check(size, 1, size*2+6)
	t.Log("513 services, 1026 cold inserts, 0 unchanged, 2 per change, retained 514 pinned and 513 after handoff")
}

func TestPostgresServiceLegacyHistory(t *testing.T) {
	ctx := t.Context()
	const name = "phebs_service_history"
	db := postgresFixture(t, name)()
	seedServices(t, db)
	admin := serviceAdmin(t, name)
	mustService(t, db.PublishServiceCatalog(ctx, testCatalogPublication(t, serviceRepo, serviceHead, "legacy", "Orders")))
	p, err := db.GetServiceCatalog(ctx, serviceRepo)
	mustService(t, err)
	mustService(t, db.ReconcileServiceStates(ctx, *p))
	source, err := sc.SourceGenerationDigest(*p)
	mustService(t, err)
	var sel store.ServiceRuntimeSelector
	for i := range 6 {
		search := candidateDigest('a' + byte(i))
		n, err := db.ActivateServiceGeneration(ctx, serviceRepo, p.GenerationDigest, source, search)
		mustService(t, err)
		if n != 1 {
			t.Fatal("expected one activated row")
		}
		want := 2
		if i == 0 || i == 5 {
			v, err := db.GetServiceStateSummary(ctx, serviceRepo)
			mustService(t, err)
			sel, err = db.SelectServiceRuntimeV2(ctx, store.ServiceRuntimeSelectionRequest{Repository: serviceRepo, ExpectedControlRevision: sel.ControlRevision, ExpectedDigest: sel.Digest, Target: store.ServiceRuntimeTarget{
				CatalogGenerationDigest: p.GenerationDigest, CatalogControlRevision: p.ControlRevision, StateControlRevision: v.ControlRevision, StateSummaryDigest: v.SummaryDigest, SearchGenerationDigest: search,
				RelationshipGenerationDigest: candidateDigest('1'), RelationshipRootDigest: candidateDigest('2')}})
			mustService(t, err)
			want = 1
		}
		var rows, summaries, pinned int
		mustService(t, admin.QueryRow(ctx, `SELECT count(*),(SELECT count(*) FROM phebs.service_summary),
 count(*) FILTER(WHERE convert_from(payload,'UTF8')::json->>'ActiveSearchGeneration'=$1) FROM phebs.service_state`, sel.SearchGenerationDigest).Scan(&rows, &summaries, &pinned))
		if rows != want || summaries != want || pinned != 1 {
			t.Fatalf("cycle %d rows=%d summaries=%d pinned=%d", i, rows, summaries, pinned)
		}
	}
}

func TestPostgresServiceExhaustion(t *testing.T) {
	ctx := t.Context()
	const name = "phebs_service_exhaust"
	db := postgresFixture(t, name)()
	seedServices(t, db)
	admin := serviceAdmin(t, name)
	claim := func() *store.GenerationChunk {
		t.Helper()
		c, err := db.ClaimGenerationChunk(ctx, store.GenerationResourceCPU, "worker")
		mustService(t, err)
		return c
	}
	mustService(t, db.PublishServiceCatalogV3Candidate(ctx, servicesFixture(t, 513, "first", "First")))
	b := startServices(t, db, "")
	c := claim()
	_, err := db.ProcessServiceStateV3Chunk(ctx, *c)
	mustService(t, err)
	mustService(t, db.CompleteGenerationChunk(ctx, *c))
	for attempt := range store.MaxGenerationAttempts {
		c = claim()
		if c.Attempt != attempt || c.Offset != 1 {
			t.Fatalf("wrong lease %+v", c)
		}
		_, err = db.RetryGenerationChunk(ctx, *c, "permanent", time.Now().Add(-time.Second))
		if attempt+1 < store.MaxGenerationAttempts {
			mustService(t, err)
		} else if !errors.Is(err, store.ErrGenerationExhausted) {
			t.Fatalf("exhaustion: %v", err)
		}
	}
	failed, err := db.GetGenerationSchedule(ctx, serviceRepo, b.Schedule.Stage)
	mustService(t, err)
	if failed.Status == store.GenerationScheduleActive || failed.Failed != 1 || failed.Pending != 0 || failed.Running != 0 {
		t.Fatalf("stranded schedule %+v", failed)
	}
	var canceled int
	mustService(t, admin.QueryRow(ctx, "SELECT count(*) FROM phebs.generation_chunk WHERE digest=$1 AND status='canceled'", failed.Digest).Scan(&canceled))
	if canceled == 0 || canceled != failed.TotalChunks-2 {
		t.Fatalf("canceled %d of %d remaining chunks", canceled, failed.TotalChunks-2)
	}
	if _, err = db.ClaimGenerationChunk(ctx, store.GenerationResourceCPU, "next"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("claimed tail: %v", err)
	}
	repair := startServices(t, db, "")
	if repair.Plan.BaseChunk != 1 || repair.Plan.NextChunk != 1 || repair.Plan.Repair != 1 {
		t.Fatalf("bad repair %+v", repair.Plan)
	}
	next := servicesFixture(t, 1, "replacement", "Replacement")
	if err := db.PublishServiceCatalogV3Candidate(ctx, next); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("superseded live repair: %v", err)
	}
	c = claim()
	if c.Offset != 0 || c.ScheduleDigest != repair.Plan.ScheduleDigest {
		t.Fatal("wrong repair claim")
	}
	if _, err := db.GetServiceStateV3Point(ctx, serviceRepo, "svc-0000"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("private prefix visible: %v", err)
	}
	mustService(t, db.FailGenerationChunk(ctx, *c, "failed repair"))
	mustService(t, db.PublishServiceCatalogV3Candidate(ctx, next))
	var n int
	mustService(t, admin.QueryRow(ctx, "SELECT count(*) FROM phebs.service_state").Scan(&n))
	if n != 0 {
		t.Fatalf("leaked %d private rows", n)
	}
	if runServices(t, db, "") != 1 || runServices(t, db, candidateDigest('a')) != 1 {
		t.Fatal("replacement did not finish")
	}
}

func TestPostgresServiceActivationFence(t *testing.T) {
	ctx := t.Context()
	const name = "phebs_service_pending"
	db := postgresFixture(t, name)()
	seedServices(t, db)
	admin := serviceAdmin(t, name)
	mustService(t, db.PublishServiceCatalogV3Candidate(ctx, servicesFixture(t, 1, "first", "First")))
	runServices(t, db, "")
	search := candidateDigest('a')
	startServices(t, db, search)
	c, err := db.ClaimGenerationChunk(ctx, store.GenerationResourceCPU, "worker")
	mustService(t, err)
	_, err = db.ProcessServiceStateV3Chunk(ctx, *c)
	mustService(t, err)
	mustService(t, db.CompleteGenerationChunk(ctx, *c))
	c, err = db.ClaimGenerationChunk(ctx, store.GenerationResourceCPU, "worker")
	mustService(t, err)
	// Revert only the service payload to the valid pre-activation state,
	// leaving the summary counters and the plan cursor intact.
	var active []byte
	mustService(t, admin.QueryRow(ctx, "SELECT payload FROM phebs.service_state ORDER BY revision DESC LIMIT 1").Scan(&active))
	_, err = admin.Exec(ctx, `UPDATE phebs.service_state SET payload=(SELECT payload FROM phebs.service_state ORDER BY revision LIMIT 1)
 WHERE revision=(SELECT max(revision) FROM phebs.service_state)`)
	mustService(t, err)
	if _, err := db.ProcessServiceStateV3Chunk(ctx, *c); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("finished pending activation: %v", err)
	}
	if startServices(t, db, search).Noop {
		t.Fatal("marked unfinished activation complete")
	}
	_, err = admin.Exec(ctx, "UPDATE phebs.service_state SET payload=$1 WHERE revision=(SELECT max(revision) FROM phebs.service_state)", active)
	mustService(t, err)
	result, err := db.ProcessServiceStateV3Chunk(ctx, *c)
	mustService(t, err)
	if !result.Settled {
		t.Fatal("did not settle repaired activation")
	}
	mustService(t, db.CompleteGenerationChunk(ctx, *c))
}
