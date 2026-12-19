//go:build postgresintegration

package store_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/lifecycle"
	sc "github.com/bmeddeb/phebs/internal/servicecatalog"
	v3 "github.com/bmeddeb/phebs/internal/servicecatalogv3"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
	"github.com/jackc/pgx/v5"
)

type retentionDB interface {
	GetServiceCatalogGeneration(context.Context, string, string) (*sc.Publication, error)
	serviceDB
	lifecycle.CursorStore
	lifecycle.JobStore
	lifecycle.CatalogStore
	lifecycle.CatalogV3Store
	lifecycle.GenerationScheduleStore
	store.RetentionStatusStore
	store.DerivedRetentionStore
	store.ServiceCatalogV3RelationshipReferenceStore
}

func retentionPair(t *testing.T, name string, run func(*testing.T, retentionDB)) {
	t.Helper()
	t.Run("surreal", func(t *testing.T) { run(t, newTestStore(t)) })
	t.Run("postgres", func(t *testing.T) { run(t, postgresFixture(t, "phebs_ret_"+name)()) })
}
func measureRetention(t *testing.T, owner string) func(int) {
	start, _ := postgres.IntegrationQueries()
	before := postgres.IntegrationRows()
	return func(n int) {
		end, _ := postgres.IntegrationQueries()
		if end > start {
			t.Logf("sweep owner=%s queries=%d returned=%d deleted=%d", owner, end-start, postgres.IntegrationRows()-before, n)
		}
	}
}

func TestPostgresRetentionJobs(t *testing.T) {
	retentionPair(t, "jobs", func(t *testing.T, db retentionDB) {
		ctx := t.Context()
		for i := range 5 {
			_, err := db.CreateJob(ctx, store.JobSync, fmt.Sprintf("target-%d", i))
			mustService(t, err)
			j, err := db.ClaimJob(ctx, store.JobSync, "worker")
			mustService(t, err)
			if i < 4 {
				mustService(t, db.SetJobStatus(ctx, *j, store.StatusRunning, ""))
				j.Status = store.StatusRunning
				mustService(t, db.SetJobStatus(ctx, *j, store.StatusDone, ""))
			}
		}
		page, err := db.ScanJobLifecycle(ctx, store.JobSync, "", 2)
		mustService(t, err)
		if len(page.Rows) != 2 || page.Next == "" {
			t.Fatal(page)
		}
		mustService(t, db.CompareAndSwapLifecycleCursor(ctx, "jobs", 0, page.Next))
		if err := db.CompareAndSwapLifecycleCursor(ctx, "jobs", 0, "bad"); !errors.Is(err, store.ErrLifecycleCursorConflict) {
			t.Fatal(err)
		}
		cutoff := time.Now().Add(-time.Hour)
		if n, e := db.DeleteOldestTerminalJobs(ctx, store.JobSync, &cutoff, 2); e != nil || n != 0 {
			t.Fatal(n, e)
		}
		done := measureRetention(t, "jobs")
		n, err := db.DeleteOldestTerminalJobs(ctx, store.JobSync, nil, 2)
		mustService(t, err)
		done(n)
		if n != 2 {
			t.Fatal(n)
		}
		page, err = db.ScanJobLifecycle(ctx, store.JobSync, "", 64)
		mustService(t, err)
		if len(page.Rows) != 3 {
			t.Fatal(page)
		}
		var live int
		for _, r := range page.Rows {
			if r.Status == store.StatusClaimed || r.Status == store.StatusRunning {
				live++
			}
		}
		if live != 1 {
			t.Fatal(page)
		}
	})
}

func TestPostgresRetentionSchedules(t *testing.T) {
	generationFixture(t, "phebs_ret_gen", func(t *testing.T, open func() generationDB, _ func() uint64) {
		ctx := t.Context()
		db := open()
		defer func() { mustService(t, db.Close(ctx)) }()
		var lease store.GenerationChunk
		var current string
		for i := range 5 {
			spec := scheduleSpec("retained", i+1)
			g, err := db.EnqueueGenerationSchedule(ctx, spec)
			mustService(t, err)
			current = g.Digest
			_, err = db.ExpandGenerationSchedule(ctx, spec.Repository, spec.Stage, spec.Generation)
			mustService(t, err)
			if i == 0 {
				c, err := db.ClaimGenerationChunk(ctx, spec.ResourceClass, "lease")
				mustService(t, err)
				lease = *c
			}
		}
		cursor := ""
		var total int
		for turn := range 60 {
			done := measureRetention(t, "schedule")
			v, err := db.(lifecycle.GenerationScheduleStore).SweepGenerationScheduleLifecycle(ctx, cursor, 2, 3, 2)
			mustService(t, err)
			if v.Deleted > 3 || v.Scanned > 2 {
				t.Fatal(v)
			}
			if v.Deleted > 0 {
				done(v.Deleted)
			}
			total += v.Deleted
			cursor = v.Cursor
			if turn == 0 {
				mustService(t, db.(lifecycle.CursorStore).CompareAndSwapLifecycleCursor(ctx, "gen", 0, cursor))
				mustService(t, db.Close(ctx))
				db = open()
				got, rev, err := db.(lifecycle.CursorStore).GetLifecycleCursor(ctx, "gen")
				mustService(t, err)
				if got != cursor || rev != 1 {
					t.Fatal(got, rev)
				}
			}
		}
		if total != 6 {
			t.Fatalf("expected one schedule and five chunks, got %d", total)
		}
		g, err := db.GetGenerationSchedule(ctx, lease.Repository, lease.Stage)
		mustService(t, err)
		if g.Digest != current {
			t.Fatal("lost current")
		}
	})
}

func TestPostgresRetentionCatalogs(t *testing.T) {
	retentionPair(t, "cat", func(t *testing.T, db retentionDB) {
		ctx := t.Context()
		seedServices(t, db)
		var roots []string
		var gens []v3.Generation
		for i := range 6 {
			gens = append(gens, servicesAtCommit(t, 3, "same", "shared", fmt.Sprintf("%040x", i+1)))
		}
		slices.SortFunc(gens, func(a, b v3.Generation) int { return strings.Compare(a.Root.Digest, b.Root.Digest) })
		for _, g := range gens {
			mustService(t, db.SetRepoIndexed(ctx, serviceRepo, g.Root.Binding.Source.Commit, time.Now()))
			mustService(t, db.PublishServiceCatalogV3Candidate(ctx, g))
			roots = append(roots, g.Root.Digest)
		}
		cursor := ""
		total := 0
		for range 50 {
			done := measureRetention(t, "catalog-v3")
			v, err := db.SweepServiceCatalogV3Lifecycle(ctx, cursor, 2, 1, 3)
			mustService(t, err)
			if v.Deleted > 1 || v.Scanned > 2 {
				t.Fatal(v)
			}
			if v.DeletedMemberBytes != 0 {
				t.Fatal("shared member reclaimed")
			}
			if v.DeletedRootBytes > 0 {
				total++
			}
			if v.Deleted > 0 {
				done(v.Deleted)
			}
			cursor = v.Cursor
		}
		if total != 3 {
			t.Fatalf("removed %d generations", total)
		}
		for i, d := range roots {
			_, err := db.ReadServiceCatalogV3Root(ctx, serviceRepo, d)
			if (i >= 3) != (err == nil) {
				t.Fatal(i, err)
			}
		}
		_, err := db.GetServiceCatalogV3Candidate(ctx, serviceRepo)
		mustService(t, err)
	})
	retentionPair(t, "legacy", func(t *testing.T, db retentionDB) {
		ctx := t.Context()
		seedServices(t, db)
		var digests []string
		var pubs []sc.Publication
		for i := range 5 {
			pubs = append(pubs, testCatalogPublication(t, serviceRepo, serviceHead, fmt.Sprint(i), "orders"))
		}
		slices.SortFunc(pubs, func(a, b sc.Publication) int { return strings.Compare(a.GenerationDigest, b.GenerationDigest) })
		for _, p := range pubs {
			mustService(t, db.PublishServiceCatalog(ctx, p))
			digests = append(digests, p.GenerationDigest)
		}
		cursor := ""
		for range 20 {
			done := measureRetention(t, "catalog-v2")
			v, err := db.SweepCatalogLifecycle(ctx, cursor, 2, 1, 3)
			mustService(t, err)
			if v.Deleted > 1 || v.Scanned > 2 {
				t.Fatal(v)
			}
			if v.Deleted > 0 {
				done(v.Deleted)
			}
			cursor = v.Cursor
		}
		for i, d := range digests {
			_, err := db.GetServiceCatalogGeneration(ctx, serviceRepo, d)
			if (i >= 2) != (err == nil) {
				t.Fatal(i, err)
			}
		}
	})
}

func retentionRequest(k store.RetentionComponent) store.RetentionComponentRequest {
	return store.RetentionComponentRequest{Component: k, ReportedIdentities: 1, ScanIdentities: 2}
}
func TestPostgresRetentionDerived(t *testing.T) {
	retentionPair(t, "derived", func(t *testing.T, db retentionDB) {
		ctx := t.Context()
		for i := range 2 {
			f := newCallerPublicationFixture(t, db.(callerContract), fmt.Sprintf("github.com/acme/retained-%d", i))
			mustService(t, db.(callerContract).PublishCallerGeneration(ctx, *f.job, f.publication))
			mustService(t, db.SetJobStatus(ctx, *f.job, store.StatusDone, ""))
			_, err := db.CancelPendingJobs(ctx, store.JobCallerLeaf, f.repository)
			mustService(t, err)
		}
		req := []store.RetentionComponentRequest{retentionRequest(store.RetentionCandidatePublication), retentionRequest(store.RetentionResolverPublication), retentionRequest(store.RetentionCallerArtifacts), retentionRequest(store.RetentionFocusedRepositoryState)}
		done := measureRetention(t, "derived-inventory")
		v, err := db.CollectDerivedRetention(ctx, req)
		done(0)
		mustService(t, err)
		if len(v.Results) != 3 || len(v.CandidateAuthorities) != 1 || len(v.ResolverAuthorities) != 1 || len(v.CallerAuthorities) != 1 || !v.CallerTruncated || !v.FocusedPartial {
			t.Fatalf("derived results %+v caller %v", v.Results, v.CallerErr)
		}
		kinds := []store.RetentionComponent{store.RetentionExtractionRun, store.RetentionEvidenceChunk, store.RetentionExtractionDomainRoot, store.RetentionSnapshotEvidence, store.RetentionAssertion, store.RetentionEvidenceAtom, store.RetentionExtractionAttempt, store.RetentionExtractionOutcome, store.RetentionProofBundlePin, store.RetentionOtherEvidencePin, store.RetentionProofBundle, store.RetentionCallerPublication, store.RetentionCallerAdmission, store.RetentionCallerLeafOutcome, store.RetentionComponent(store.JobCallerLeaf)}
		req = nil
		for _, k := range kinds {
			req = append(req, retentionRequest(k))
		}
		done = measureRetention(t, "core-inventory")
		results, err := db.CollectCoreRetention(ctx, req)
		done(0)
		mustService(t, err)
		for _, r := range results {
			if r.Err != nil || r.Summary.ScannedIdentities > 2 || r.Summary.ReportedIdentities > 1 {
				t.Fatal(r)
			}
			if r.Component == store.RetentionCallerPublication && (!r.Summary.Truncated || r.Summary.Bytes == nil || *r.Summary.Bytes == 0) {
				t.Fatal(r)
			}
		}
	})
}

// Force the cleaner to wait on a real publisher. The next statement must
// observe the winner, including pins created after candidate discovery.
func TestPostgresRetentionPinRace(t *testing.T) {
	const name = "phebs_ret_pins"
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	open := postgresFixture(t, name)
	db := open()
	const repo, commit = "github.com/proof/retention", "12345678"
	seedEvidenceRepo(t, db, repo, commit)
	publish := func(version string) string {
		r, err := beginExtractionRun(db, ctx, repo, commit, "grpc-consumer", version)
		mustService(t, err)
		mustService(t, db.PublishExtractionRun(ctx, r.ID, testCoverage(0, 0)))
		return r.ID
	}
	old := publish("grpc-consumer@1")
	publish("grpc-consumer@2")
	admin := serviceAdmin(t, name)
	tx, err := admin.Begin(ctx)
	mustService(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	_, err = tx.Exec(ctx, "SELECT id FROM phebs.evidence_run WHERE id=$1 FOR UPDATE", old)
	mustService(t, err)
	pin := make(chan error, 1)
	go func() { pin <- db.PinRun(ctx, old, "pinned") }()
	waitRetentionLocks(t, ctx, tx, 1)
	sweep := make(chan error, 1)
	go func() { _, err := db.SweepEvidence(ctx, time.Now(), 0); sweep <- err }()
	waitRetentionLocks(t, ctx, tx, 2)
	mustService(t, tx.Commit(ctx))
	mustService(t, <-pin)
	mustService(t, <-sweep)
	mustService(t, db.Close(ctx))
	db = open()
	if n, e := sweepEvidenceRun(ctx, db, time.Now(), 0); n != 0 || e != nil {
		t.Fatal(n, e)
	}
	var count int
	mustService(t, admin.QueryRow(ctx, "SELECT count(*) FROM phebs.evidence_run WHERE status IN ('published','superseded')").Scan(&count))
	if count != 2 {
		t.Fatal("pin or current lost")
	}
}

func TestPostgresRetentionTrimRestart(t *testing.T) {
	ctx := t.Context()
	const name = "phebs_ret_trim"
	open := postgresFixture(t, name)
	db := open()
	admin := serviceAdmin(t, name)
	_, err := admin.Exec(ctx, `INSERT INTO phebs.job(kind,target,status,created_at,finished_at)
 SELECT 'connection_sync_job',n::text,'done',ARRAY[n,0],ARRAY[n,0] FROM generate_series(1,32)n`)
	mustService(t, err)
	key := "owner:" + lifecycle.JobOwner
	cursor := `{"kind":0,"phase":"trim","count":100016,"remaining":16}`
	mustService(t, db.CompareAndSwapLifecycleCursor(ctx, key, 0, cursor))
	for range 2 {
		owner := lifecycle.JobOwnerImpl{Store: db, Acquire: func(context.Context) (func(), error) { return func() {}, nil }}
		done := measureRetention(t, "trim")
		v := owner.Sweep(ctx, time.Now(), cursor, lifecycle.Limits{Deletes: 16, Candidates: 64})
		mustService(t, v.Err)
		if v.Deleted != 16 {
			t.Fatal(v)
		}
		done(v.Deleted)
		mustService(t, db.Close(ctx))
		db = open()
	}
	page, err := db.ScanJobLifecycle(ctx, store.JobSync, "", 64)
	mustService(t, err)
	if len(page.Rows) != 16 {
		t.Fatalf("replayed count trim removed %d rows", 32-len(page.Rows))
	}
	mustService(t, db.CompareAndSwapLifecycleCursor(ctx, key, 1, ""))
	if _, err = db.TrimTerminalJobs(ctx, store.JobSync, 16, key, cursor); !errors.Is(err, store.ErrLifecycleCursorConflict) {
		t.Fatal(err)
	}
}

func TestPostgresRetentionRootOrder(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	const name = "phebs_ret_rootorder"
	db := postgresFixture(t, name)()
	admin := serviceAdmin(t, name)
	repo, head := "example.com/partition", candidateCommit('1')
	seedEvidenceRepo(t, db, repo, head)
	manifest := candidatePublication(repo, head, "")
	mustService(t, db.PublishCandidateManifest(ctx, manifest))
	scope := store.ExtractionScope{Repository: repo, Commit: head, Domain: "proto-contract"}
	// Both a current run and a sealed rollback run may have relationship
	// pins. Replay the larger ID so a trigger-driven lock order would invert.
	publish := func(plan byte) store.PartitionedExtractionDomain {
		t.Helper()
		run, err := db.BeginPartitionedExtractionRun(ctx, scope, "1", candidateDigest(plan), manifest.ManifestDigest, "", store.PartitionedExtractionRunLimits{Facts: 1, Rows: 2, References: 1})
		mustService(t, err)
		root := store.PartitionedExtractionDomain{Schema: store.PartitionedExtractionDomainSchema, Repository: repo, Domain: scope.Domain, RunID: run.ID,
			PlanDigest: candidateDigest(plan), RootDigest: candidateDigest(plan), CandidateDigest: manifest.ManifestDigest,
			SourceDigest: candidateDigest('5'), ObservationDigest: candidateDigest('6'), Plan: `{}`, Root: `{"disposition":"success"}`}
		mustService(t, db.PublishPartitionedExtractionDomain(ctx, root))
		mustService(t, db.PinPartitionedExtractionRun(ctx, run.ID, "relationship:"+candidateDigest(plan)))
		return root
	}
	low, high := publish('7'), publish('8')
	if low.RunID > high.RunID {
		low, high = high, low
	}
	mustService(t, db.PublishPartitionedExtractionDomain(ctx, low))
	tx, err := admin.Begin(ctx)
	mustService(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	_, err = tx.Exec(ctx, "SELECT id FROM phebs.evidence_run WHERE id=$1 FOR UPDATE", low.RunID)
	mustService(t, err)
	replay := make(chan error, 1)
	go func() { replay <- db.PublishPartitionedExtractionDomain(ctx, high) }()
	waitRetentionLocks(t, ctx, tx, 1)
	_, err = tx.Exec(ctx, "SELECT id FROM phebs.evidence_run WHERE id=$1 FOR UPDATE NOWAIT", high.RunID)
	mustService(t, err)
	cleanup := make(chan error, 1)
	go func() { cleanup <- db.ReconcilePartitionedExtractionOwners(ctx, nil) }()
	waitRetentionLocks(t, ctx, tx, 2)
	mustService(t, tx.Commit(ctx))
	mustService(t, <-replay)
	mustService(t, <-cleanup)
	got, err := db.GetPartitionedExtractionDomain(ctx, repo, scope.Domain)
	mustService(t, err)
	if got.RunID != high.RunID || got.PriorRunID != low.RunID {
		t.Fatal("lost rollback root")
	}
	var ok bool
	mustService(t, admin.QueryRow(ctx, "SELECT count(*)=2 AND bool_and(roots=1 AND pins=0) FROM phebs.evidence_run").Scan(&ok))
	if !ok {
		t.Fatal("incorrect root or pin counts after replay")
	}
}

func TestPostgresRetentionPinOrder(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	const name = "phebs_proof_order"
	open := postgresFixture(t, name)
	db := open()
	admin := serviceAdmin(t, name)
	const repo = "example.invalid/old"
	_, err := admin.Exec(ctx, `INSERT INTO phebs.evidence_run(id,repo,scope,head,unit,domain,started,metadata,status,candidate,plan,active)
 SELECT n,$1,n,'','','test',now(),'{}','superseded','','',false FROM unnest(ARRAY['a','b']) n`, repo)
	mustService(t, err)
	cutoff := time.Now().UTC()
	proof := func(content string, at time.Time) store.ProofBundleRecord {
		return store.ProofBundleRecord{ID: store.ComputeProofBundleID(content), Content: content, Repositories: []string{repo}, RunIDs: []string{"a", "b"}, RetainedAt: at}
	}
	old := proof(`"old"`, cutoff)
	fresh := proof(`"fresh"`, cutoff.Add(time.Second))
	mustService(t, db.PutProofBundle(ctx, old))
	// Put the old rows on disk in reverse order to the incoming proof.
	// The delete trigger must never choose the order of the run locks.
	_, err = admin.Exec(ctx, `WITH moved AS (DELETE FROM phebs.evidence_pin WHERE proof_id=$1 RETURNING *)
 INSERT INTO phebs.evidence_pin SELECT * FROM moved ORDER BY run_id DESC`, old.ID)
	mustService(t, err)
	owner := "relationship:" + candidateDigest('c')
	key := sha256.Sum256([]byte(owner))
	_, err = admin.Exec(ctx, `INSERT INTO phebs.evidence_pin(run_id,owner,owner_key,partitioned)
 SELECT id,$1,$2,true FROM phebs.evidence_run ORDER BY id DESC`, owner, key[:])
	mustService(t, err)
	checkCounts := func(want int) {
		t.Helper()
		var ok bool
		mustService(t, admin.QueryRow(ctx, `SELECT count(*)=2 AND bool_and(pins=$1 AND pins=(
   SELECT count(*) FROM phebs.evidence_pin p WHERE p.run_id=r.id)) FROM phebs.evidence_run r`, want).Scan(&ok))
		if !ok {
			t.Fatalf("expected two runs with %d live pins each", want)
		}
	}
	checkCounts(2)
	tx, err := admin.Begin(ctx)
	mustService(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	_, err = tx.Exec(ctx, "SELECT id FROM phebs.evidence_run WHERE id='a' FOR UPDATE")
	mustService(t, err)
	child, stop := context.WithCancel(ctx)
	defer stop()
	canceled := make(chan error, 1)
	go func() { canceled <- db.UnpinPartitionedExtractionOwner(child, owner) }()
	waitRetentionLocks(t, ctx, tx, 1)
	stop()
	if err := <-canceled; !errors.Is(err, context.Canceled) {
		t.Fatalf("cleanup cancellation: %v", err)
	}

	done := make(chan error, 3)
	go func() { done <- db.ReconcilePartitionedExtractionOwners(ctx, nil) }()
	go func() {
		n, e := db.SweepProofBundles(ctx, cutoff)
		if e == nil && n != 1 {
			e = fmt.Errorf("expired %d bundles", n)
		}
		done <- e
	}()
	go func() { done <- db.PutProofBundle(ctx, fresh) }()
	waitRetentionLocks(t, ctx, tx, 3)
	// All three transactions must wait on a before they touch b or any
	// existing pin. NOWAIT catches even a plan that happens to delete a first.
	_, err = tx.Exec(ctx, "SELECT id FROM phebs.evidence_run WHERE id='b' FOR UPDATE NOWAIT")
	mustService(t, err)
	_, err = tx.Exec(ctx, "SELECT run_id FROM phebs.evidence_pin FOR UPDATE NOWAIT")
	mustService(t, err)
	progress, err := db.SweepEvidence(ctx, time.Now(), 0)
	mustService(t, err)
	if progress.RunsMarkedDeleting != 0 || progress.RunsDeleted != 0 {
		t.Fatal(progress)
	}
	mustService(t, tx.Commit(ctx))
	for range 3 {
		mustService(t, <-done)
	}
	checkCounts(1)
	broken := proof(`"broken"`, cutoff)
	broken.RunIDs = append(broken.RunIDs, "z-missing")
	if err := db.PutProofBundle(ctx, broken); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("partial put: %v", err)
	}
	checkCounts(1)
	mustService(t, db.Close(ctx))
	db = open()
	for _, id := range []string{old.ID, broken.ID} {
		if _, err := db.GetProofBundle(ctx, id, nil); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("unexpected bundle %s: %v", id, err)
		}
	}
	got, err := db.GetProofBundle(ctx, fresh.ID, &cutoff)
	mustService(t, err)
	if got.Content != fresh.Content || !slices.Equal(got.RunIDs, fresh.RunIDs) {
		t.Fatal("lost proof")
	}
	if n, err := sweepEvidenceRun(ctx, db, time.Now(), 0); err != nil || n != 0 {
		t.Fatal("protected run swept", n, err)
	}
	checkCounts(1)
}

func TestPostgresRetentionPublicationRace(t *testing.T) {
	t.Run("private", func(t *testing.T) { checkCatalogRepublication(t, "phebs_ret_publish", false) })
	t.Run("shared", func(t *testing.T) { checkCatalogRepublication(t, "phebs_ret_shared", true) })
}

func checkCatalogRepublication(t *testing.T, name string, sharedMembers bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	open := postgresFixture(t, name)
	db := open()
	seedServices(t, db)
	admin := serviceAdmin(t, name)
	// Different authority versions bind different member bytes. Changing
	// only the source path keeps the entire logical catalog shared.
	old := servicesFixture(t, 4096, "one", "old")
	next := servicesFixture(t, 4096, "two", "next")
	if sharedMembers {
		next = servicesAtPath(t, 4096, "one", "old", serviceHead, "/other.json")
	}
	if old.Root.Digest > next.Root.Digest {
		old, next = next, old
	}
	publish := func() error { return db.PublishServiceCatalogV3Candidate(ctx, old) }
	advance := func() { mustService(t, db.PublishServiceCatalogV3Candidate(ctx, next)) }
	mustService(t, publish())
	advance()
	sweep := func() (store.ServiceCatalogV3LifecycleSweep, error) {
		return db.SweepServiceCatalogV3Lifecycle(ctx, "", 1, 1, 1)
	}
	race := func(write func() error) {
		tx, err := admin.Begin(ctx)
		mustService(t, err)
		defer func() { _ = tx.Rollback(context.Background()) }()
		_, err = tx.Exec(ctx, "SELECT name FROM phebs.repo WHERE name=$1 FOR NO KEY UPDATE", serviceRepo)
		mustService(t, err)
		writer := make(chan error, 1)
		go func() { writer <- write() }()
		waitRetentionLocks(t, ctx, tx, 1)
		cleaned := make(chan error, 1)
		go func() {
			v, e := sweep()
			if e == nil && (v.RetiredLogicalBytes != 0 || v.Deleted != 0) {
				e = errors.New("retired a newly protected root")
			}
			cleaned <- e
		}()
		waitRetentionLocks(t, ctx, tx, 2)
		mustService(t, tx.Commit(ctx))
		mustService(t, <-writer)
		mustService(t, <-cleaned)
		_, err = db.ReadServiceCatalogV3Root(ctx, serviceRepo, old.Root.Digest)
		mustService(t, err)
	}
	race(publish)
	advance()
	ref := store.ServiceCatalogV3RelationshipReference{Repository: serviceRepo, RelationshipGenerationDigest: candidateDigest('a'), RelationshipRootDigest: candidateDigest('b'), CatalogRootDigest: old.Root.Digest, CatalogControlRevision: 1, StateControlRevision: 1, StateSummaryDigest: candidateDigest('c')}
	recoverPin := func() error { return db.RecoverServiceCatalogV3RelationshipReference(ctx, ref) }
	race(recoverPin)
	mustService(t, db.Close(ctx))
	db = open()
	v, err := sweep()
	mustService(t, err)
	if v.RetiredLogicalBytes != 0 {
		t.Fatal("lost recovery pin")
	}
	mustService(t, db.UnpinServiceCatalogV3RelationshipReference(ctx, ref))
	v, err = sweep()
	mustService(t, err)
	if v.RetiredLogicalBytes == 0 || v.Cursor != "" {
		t.Fatal(v)
	}
	hidden := func() {
		t.Helper()
		if _, err := db.ReadServiceCatalogV3Root(ctx, serviceRepo, old.Root.Digest); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("incomplete root visible: %v", err)
		}
		if err := recoverPin(); err == nil {
			t.Fatal("pinned a collecting root")
		}
	}
	edges := func(root string) int {
		t.Helper()
		var n int
		mustService(t, admin.QueryRow(ctx, "SELECT count(*) FROM phebs.catalog_edge WHERE root=$1", root).Scan(&n))
		return n
	}
	total := edges(old.Root.Digest)
	var shared int
	mustService(t, admin.QueryRow(ctx, "SELECT count(*) FROM phebs.catalog_edge a JOIN phebs.catalog_edge b USING(member) WHERE a.root=$1 AND b.root=$2", old.Root.Digest, next.Root.Digest).Scan(&shared))
	if total < 6 || (sharedMembers && shared != total) || (!sharedMembers && shared != 0) {
		t.Fatalf("fixture has %d edges, %d shared", total, shared)
	}
	hidden()
	race(publish) // Re-admit before the first edge is removed.
	advance()
	v, err = sweep()
	mustService(t, err)
	if v.RetiredLogicalBytes == 0 {
		t.Fatal("expected a second retirement")
	}
	// Stop halfway. Private objects must disappear, shared ones must survive.
	removed := total / 2
	for visit := 1; visit <= removed; visit++ {
		v, err = sweep()
		mustService(t, err)
		if v.Scanned != 1 || v.Cursor != "" || edges(old.Root.Digest) != total-visit || (v.DeletedMemberBytes == 0) != sharedMembers {
			t.Fatalf("visit %d failed: %+v", visit, v)
		}
	}
	if edges(next.Root.Digest) != total {
		t.Fatal("damaged current candidate")
	}
	if _, err = db.GetServiceCatalogV3Candidate(ctx, serviceRepo); err != nil {
		t.Fatal(err)
	}
	mustService(t, db.Close(ctx))
	db = open()
	hidden()
	_, err = admin.Exec(ctx, `CREATE FUNCTION phebs.reject_edge() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'interrupt edge restoration'; END $$;
 CREATE TRIGGER reject_edge BEFORE INSERT ON phebs.catalog_edge FOR EACH ROW EXECUTE FUNCTION phebs.reject_edge()`)
	mustService(t, err)
	if publish() == nil || edges(old.Root.Digest) != total-removed {
		t.Fatal("interrupted edge restoration escaped rollback")
	}
	hidden()
	_, err = admin.Exec(ctx, "DROP TRIGGER reject_edge ON phebs.catalog_edge; DROP FUNCTION phebs.reject_edge()")
	mustService(t, err)
	race(publish) // A queued sweep must recheck the restored candidate.
	restored, err := db.GetServiceCatalogV3Candidate(ctx, serviceRepo)
	mustService(t, err)
	if restored.Generation.Root.Digest != old.Root.Digest || edges(old.Root.Digest) != total {
		t.Fatal("incomplete republished generation")
	}
	t.Logf("catalog members=%d shared=%d drained=%d one edge per visit, republished before drain and after restart", total, shared, removed)
	advance()
	for range total + 2 {
		v, err = sweep()
		mustService(t, err)
		if v.DeletedRootBytes > 0 {
			break
		}
	}
	if v.DeletedRootBytes == 0 || v.Cursor != old.Root.Digest {
		t.Fatalf("lost drain progress %+v", v)
	}
	current, err := db.GetServiceCatalogV3Candidate(ctx, serviceRepo)
	mustService(t, err)
	if current.Generation.Root.Digest != next.Root.Digest {
		t.Fatal("lost new candidate")
	}
}

func waitRetentionLocks(t *testing.T, ctx context.Context, tx pgx.Tx, n int) {
	t.Helper()
	for {
		_, err := tx.Exec(ctx, "SELECT pg_stat_clear_snapshot()")
		mustService(t, err)
		var blocked int
		mustService(t, tx.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND cardinality(pg_blocking_pids(pid))>0").Scan(&blocked))
		if blocked >= n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}
