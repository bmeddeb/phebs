//go:build postgresintegration

package store_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/readaccounting"
	sc "github.com/bmeddeb/phebs/internal/servicecatalog"
	v3 "github.com/bmeddeb/phebs/internal/servicecatalogv3"
	"github.com/bmeddeb/phebs/internal/store"
)

func TestPostgresServiceHolding(t *testing.T) {
	ctx := t.Context()
	open := postgresFixture(t, "phebs_service_holding")
	db := open()
	seedServices(t, db)
	mustService(t, db.PublishServiceCatalog(ctx, testCatalogPublication(t, serviceRepo, serviceHead, "legacy", "Orders")))
	p, err := db.GetServiceCatalog(ctx, serviceRepo)
	mustService(t, err)
	mustService(t, db.ReconcileServiceStates(ctx, *p))
	source, err := sc.SourceGenerationDigest(*p)
	mustService(t, err)
	search := candidateDigest('a')
	_, err = db.ActivateServiceGeneration(ctx, serviceRepo, p.GenerationDigest, source, search)
	mustService(t, err)
	v, err := db.GetServiceStateSummary(ctx, serviceRepo)
	mustService(t, err)
	req := store.ServiceRuntimeSelectionRequest{Repository: serviceRepo, Target: store.ServiceRuntimeTarget{
		CatalogGenerationDigest: p.GenerationDigest, CatalogControlRevision: p.ControlRevision, StateControlRevision: v.ControlRevision, StateSummaryDigest: v.SummaryDigest, SearchGenerationDigest: search,
		RelationshipGenerationDigest: candidateDigest('1'), RelationshipRootDigest: candidateDigest('2')}}
	sel, err := db.SelectServiceRuntimeV2(ctx, req)
	mustService(t, err)
	catalog, err := sc.Decode(p.Canonical)
	mustService(t, err)
	holding, err := v3.FromV2(*p, catalog)
	mustService(t, err)
	mustService(t, db.SetRepoIndexed(ctx, serviceRepo, strings.Repeat("8", 40), time.Now()))
	mustService(t, db.Close(ctx))
	db = open()
	if err := db.PublishServiceCatalogV3Candidate(ctx, holding); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("historical publication: %v", err)
	}
	wrong := servicesFixture(t, 1, "wrong", "Other")
	if err := db.PublishServiceCatalogV3Holding(ctx, sel, wrong); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("wrong mapping: %v", err)
	}
	mustService(t, db.PublishServiceCatalogV3Holding(ctx, sel, holding))
	mustService(t, db.ConfirmServiceRuntimeSelector(ctx, sel))
	ptr, err := db.GetServiceCatalogV3CandidatePointer(ctx, serviceRepo)
	mustService(t, err)
	if ptr.RootDigest != holding.Root.Digest {
		t.Fatal("wrong holding root")
	}
	req.ExpectedDigest, req.ExpectedControlRevision = sel.Digest, sel.ControlRevision
	_, err = db.SelectServiceRuntimeV2(ctx, req)
	mustService(t, err)
	if err := db.PublishServiceCatalogV3Holding(ctx, sel, holding); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale selector: %v", err)
	}
}

func TestPostgresServiceActivationTransition(t *testing.T) {
	ctx := t.Context()
	open := postgresFixture(t, "phebs_service_transition")
	db := open()
	seedServices(t, db)
	search := candidateDigest('a')
	mustService(t, db.PublishServiceCatalogV3Candidate(ctx, servicesFixture(t, 1, "one", "before")))
	runServices(t, db, "")
	runServices(t, db, search)
	prior, err := db.SelectServiceRuntimeV3(ctx, serviceTargetRequest(t, db, store.ServiceRuntimeSelector{}, '1'))
	mustService(t, err)
	const offset = store.ServiceStateV3ActivationTransitionTargetOffset
	g := servicesFixture(t, int(offset)*v3.MaxServicesPerMember+1, "two", "after")
	mustService(t, db.PublishServiceCatalogV3Candidate(ctx, g))
	runServices(t, db, "")
	b := startServices(t, db, search)
	active := b.Schedule
	spec := serviceScheduleSpec(active)
	replay, err := db.EnqueueGenerationSchedule(ctx, spec)
	mustService(t, err)
	if replay.Digest != active.Digest {
		t.Fatal("dispatch replaced an active plan")
	}
	r := store.ServiceStateV3ActivationTransitionRequest{Point: store.ServiceStateV3ActivationTransitionHit, ExpectedSelector: prior, PlanDigest: b.Plan.Digest, ScheduleDigest: b.Schedule.Digest}
	check := func() {
		t.Helper()
		budget := readaccounting.Counts{StoreReadAttempts: store.ServiceStateV3ActivationTransitionStoreReadAttempts}
		read, ledger, err := readaccounting.Start(ctx, budget)
		mustService(t, err)
		got, err := db.ReadServiceStateV3ActivationTransition(read, r)
		mustService(t, err)
		counts, err := ledger.Finish()
		mustService(t, err)
		if counts != budget || got.Point != r.Point || got.SelectorDigest != r.ExpectedSelector.Digest || got.UnitDigest != r.UnitDigest || got.CatalogRootDigest != g.Root.Digest || got.SearchGenerationDigest != search || got.PlanDigest != r.PlanDigest || got.ScheduleDigest != r.ScheduleDigest {
			t.Fatalf("snapshot %+v reads %+v", got, counts)
		}
	}
	for i := int64(0); i <= offset; i++ {
		c, err := db.ClaimGenerationChunk(ctx, store.GenerationResourceCPU, "before")
		mustService(t, err)
		if c == nil || c.Offset != i {
			t.Fatalf("claim %d: %+v", i, c)
		}
		_, err = db.ProcessServiceStateV3Chunk(ctx, *c)
		mustService(t, err)
		if i != offset {
			mustService(t, db.CompleteGenerationChunk(ctx, *c))
			continue
		}
		r.UnitDigest = c.Identity
		check()
		mustService(t, db.Close(ctx))
		db = open()
		check()
		mustService(t, db.ReleaseGenerationChunk(ctx, *c, "interrupted"))
		if _, err = db.ReadServiceStateV3ActivationTransition(ctx, r); !errors.Is(err, store.ErrInvalidServiceStateV3) {
			t.Fatalf("released unit accepted: %v", err)
		}
	}
	for i := offset; i < int64(b.Plan.TotalChunks); i++ {
		c, err := db.ClaimGenerationChunk(ctx, store.GenerationResourceCPU, "after")
		mustService(t, err)
		if c == nil || c.Offset != i {
			t.Fatalf("reclaim %d: %+v", i, c)
		}
		_, err = db.ProcessServiceStateV3Chunk(ctx, *c)
		mustService(t, err)
		mustService(t, db.CompleteGenerationChunk(ctx, *c))
	}
	final, err := db.SelectServiceRuntimeV3(ctx, serviceTargetRequest(t, db, prior, '3'))
	mustService(t, err)
	if _, err = db.ReadServiceStateV3ActivationTransition(ctx, r); !errors.Is(err, store.ErrInvalidServiceStateV3) {
		t.Fatalf("old selector accepted: %v", err)
	}
	r.ExpectedSelector, r.Point = final, store.ServiceStateV3ActivationTransitionRecovered
	check()
	// Settled activation evidence must outlive retirement of the current pointer.
	sched, err := db.GetGenerationSchedule(ctx, serviceRepo, store.ServiceStateV3ActivateStage)
	mustService(t, err)
	mustService(t, db.RetireCurrentGenerationSchedule(ctx, *sched))
	if _, err := db.EnqueueGenerationSchedule(ctx, spec); !errors.Is(err, store.ErrGenerationStale) {
		t.Fatalf("retired plan dispatch: %v", err)
	}
	check()
	read, ledger, err := readaccounting.Start(ctx, readaccounting.Counts{StoreReadAttempts: 3})
	mustService(t, err)
	authority, err := db.ReadServiceStateV3ActivationAuthority(read, final)
	mustService(t, err)
	counts, err := ledger.Finish()
	mustService(t, err)
	if counts.StoreReadAttempts != 3 || authority.UnitDigest != r.UnitDigest || authority.PlanDigest != r.PlanDigest || authority.ScheduleDigest != r.ScheduleDigest {
		t.Fatalf("authority %+v reads %+v", authority, counts)
	}
	r.UnitDigest = candidateDigest('f')
	if _, err = db.ReadServiceStateV3ActivationTransition(ctx, r); !errors.Is(err, store.ErrInvalidServiceStateV3) {
		t.Fatalf("wrong unit accepted: %v", err)
	}
}

func TestPostgresJobProjectionPoint(t *testing.T) {
	ctx := t.Context()
	db := postgresFixture(t, "phebs_projection_point")()
	if state, p, err := db.GetCallerJobProjection(ctx, serviceRepo); !errors.Is(err, store.ErrNotFound) || state != store.JobProjectionUnavailable || p != nil {
		t.Fatal(state, p, err)
	}
	mustService(t, db.UpsertRepo(ctx, store.Repo{Name: serviceRepo, CloneURL: "https://" + serviceRepo + ".git"}))
	if state, p, err := db.GetResolverJobProjection(ctx, serviceRepo); err != nil || state != store.JobProjectionUnavailable || p != nil {
		t.Fatal(state, p, err)
	}
	for _, kind := range []store.JobKind{store.JobCallerLeaf, store.JobResolverCatalog} {
		_, err := db.EnqueuePending(ctx, kind, serviceRepo, false)
		mustService(t, err)
	}
	c, err := db.ClaimJob(ctx, store.JobCallerLeaf, "worker")
	mustService(t, err)
	if c == nil {
		t.Fatal("missing caller job")
	}
	mustService(t, db.SetJobStatus(ctx, *c, store.StatusRunning, ""))
	mustService(t, db.SetJobStatus(ctx, *c, store.StatusDone, ""))
	if state, p, err := db.GetCallerJobProjection(ctx, serviceRepo); err != nil || state != store.JobProjectionExact || p == nil || p.Status != store.StatusDone || p.Attempts != c.Attempts {
		t.Fatal(state, p, err)
	}
	if state, p, err := db.GetResolverJobProjection(ctx, serviceRepo); err != nil || state != store.JobProjectionExact || p == nil || p.Status != store.StatusPending {
		t.Fatal(state, p, err)
	}
	n, err := db.DeleteOldestTerminalJobs(ctx, store.JobCallerLeaf, nil, 1)
	mustService(t, err)
	if state, p, err := db.GetCallerJobProjection(ctx, serviceRepo); err != nil || state != store.JobProjectionUnavailable || p != nil || n != 1 {
		t.Fatal(state, p, n, err)
	}
}

func serviceScheduleSpec(g *store.GenerationSchedule) store.GenerationScheduleSpec {
	return store.GenerationScheduleSpec{
		Repository: g.Repository, Stage: g.Stage, Generation: g.Generation, ResourceClass: g.ResourceClass,
		TotalItems: g.TotalItems, ChunkItems: g.ChunkItems, MaxAttempts: g.MaxAttempts, RepositoryTokens: g.RepositoryTokens,
	}
}

func TestPostgresServiceStageAdmission(t *testing.T) {
	ctx := t.Context()
	db := postgresFixture(t, "phebs_service_admission")()
	seedServices(t, db)
	// Generic dispatch cannot create the first plan for either phase.
	for _, stage := range []string{store.ServiceStateV3ReconcileStage, store.ServiceStateV3ActivateStage} {
		spec := store.GenerationScheduleSpec{Repository: serviceRepo, Stage: stage, Generation: candidateDigest('a'),
			ResourceClass: store.GenerationResourceCPU, TotalItems: 2, ChunkItems: 1, MaxAttempts: store.MaxGenerationAttempts, RepositoryTokens: 1}
		if got, err := db.EnqueueGenerationSchedule(ctx, spec); got != nil || !errors.Is(err, store.ErrGenerationUnsupportedStage) || errors.Is(err, store.ErrGenerationStale) {
			t.Fatalf("%s without plan: %v, %v", stage, got, err)
		}
		if _, err := db.GetGenerationSchedule(ctx, serviceRepo, stage); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("%s created work: %v", stage, err)
		}
	}
	// A new catalog replaces both plans. Replaying either old request
	// must leave the live plan and its schedule untouched.
	prior := map[string]store.GenerationScheduleSpec{}
	for _, version := range []string{"old", "current"} {
		mustService(t, db.PublishServiceCatalogV3Candidate(ctx, servicesFixture(t, 1, version, version)))
		for _, search := range []string{"", candidateDigest('b')} {
			active := startServices(t, db, search).Schedule
			if active == nil {
				t.Fatal("missing active plan")
			}
			spec := serviceScheduleSpec(active)
			if old, ok := prior[spec.Stage]; ok {
				if got, err := db.EnqueueGenerationSchedule(ctx, old); got != nil || !errors.Is(err, store.ErrGenerationStale) || errors.Is(err, store.ErrGenerationUnsupportedStage) {
					t.Fatalf("%s replaced request: %v, %v", spec.Stage, got, err)
				}
			}
			got, err := db.EnqueueGenerationSchedule(ctx, spec)
			mustService(t, err)
			if got == nil || got.Digest != active.Digest {
				t.Fatalf("%s replay changed the schedule", spec.Stage)
			}
			prior[spec.Stage] = spec
			runServices(t, db, search)
		}
	}
}
