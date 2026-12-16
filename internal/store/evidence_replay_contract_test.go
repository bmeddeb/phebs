package store_test

import (
	"context"
	"errors"
	"os/exec"
	"testing"

	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/store"
)

func TestEvidenceReplay(t *testing.T) {
	if _, err := exec.LookPath("surreal"); err != nil {
		t.Skip("surreal binary not installed")
	}
	dir := t.TempDir()
	checkEvidenceReplay(t, func() evidenceContract {
		db, err := store.OpenLocal(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		return db
	})
}

// Both engines run the same staged restart, partial refusal, replacement and
// candidate transition. Assert the public Atlas projection as well as receipts.
func checkEvidenceReplay(t *testing.T, open func() evidenceContract) {
	t.Helper()
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db := open()
	t.Cleanup(func() {
		if err := db.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	reopen := func() { t.Helper(); check(db.Close(ctx)); db = open() }
	repo, head := "github.com/acme/replay", candidateCommit('1')
	seedEvidenceRepo(t, db, repo, head)
	manifest := candidatePublication(repo, head, "")
	check(db.PublishCandidateManifest(ctx, manifest))
	scope := store.ExtractionScope{Repository: repo, Commit: head, Domain: "proto-contract"}
	// A legacy publication with no outcome cannot add a new catalog
	// dependency. Keep an independent catalog and avoid a resolver rebuild.
	check(db.PublishResolverCatalog(ctx, resolverPublication(repo, head, manifest.ManifestDigest)))
	_, err := db.CancelPendingJobs(ctx, store.JobResolverCatalog, repo)
	check(err)
	legacy := store.ExtractionScope{Repository: repo, Commit: head, Domain: "thrift-contract"}
	run, err := db.BeginExtractionRun(ctx, legacy, "1")
	check(err)
	check(db.PublishExtractionRun(ctx, run.ID, candidateCoverage(manifest.ManifestDigest)))
	_, err = db.GetResolverCatalogPublication(ctx, repo)
	check(err)
	pending, err := db.ListJobs(ctx, store.JobResolverCatalog, store.StatusPending)
	check(err)
	if len(pending) != 0 {
		t.Fatal("unrelated publication scheduled a resolver rebuild")
	}

	begin := func(plan, root byte) store.PartitionedExtractionDomain {
		t.Helper()
		r, err := db.BeginPartitionedExtractionRun(ctx, scope, "1", candidateDigest(plan), manifest.ManifestDigest, "", store.PartitionedExtractionRunLimits{Facts: 1, Rows: 2, References: 1})
		check(err)
		return store.PartitionedExtractionDomain{Schema: store.PartitionedExtractionDomainSchema, Repository: repo, Domain: scope.Domain, RunID: r.ID,
			PlanDigest: candidateDigest(plan), RootDigest: candidateDigest(root), CandidateDigest: manifest.ManifestDigest, SourceDigest: candidateDigest('5'), ObservationDigest: candidateDigest('6'),
			Facts: 1, Rows: 2, References: 1, Plan: `{}`, Root: `{"disposition":"success"}`}
	}
	atoms, occ, claims := testEvidenceBatch(repo, head, "demo.Catalog/Get")
	claims[0].Predicate = "DECLARES_OPERATION"
	claims[0].Lineage = "contract_lineage_demo"
	claims[0].Detail = `{"schema":"proto-operation-detail-v1","request":{"raw":"Request","resolution":"unresolved"},"response":{"raw":"Response","resolution":"unresolved"},"client_streaming":false,"server_streaming":false}`
	chunk := candidateDigest('7')
	stage := func(id string) error { return db.AddEvidenceChunk(ctx, id, chunk, 1, atoms, occ, claims) }
	p := begin('3', '4')
	missing := claims[0]
	missing.Supporting = []string{"ea_missing"}
	if err := db.AddEvidenceChunk(ctx, p.RunID, chunk, 1, atoms, occ, []store.Assertion{missing}); err == nil {
		t.Fatal("accepted incomplete provenance")
	}
	if _, err := db.GetEvidenceChunkAccounting(ctx, p.RunID, chunk); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("failed write left a receipt: %v", err)
	}
	errs := make(chan error, 4)
	for range cap(errs) {
		go func() { errs <- stage(p.RunID) }()
	}
	for range cap(errs) {
		check(<-errs)
	}
	receipt, err := db.GetEvidenceChunkAccounting(ctx, p.RunID, chunk)
	check(err)
	if receipt.FactCount != 1 || receipt.RowDelta != 2 || receipt.ReferenceDelta != 1 {
		t.Fatalf("replay receipt %+v", receipt)
	}
	changed := claims[0]
	changed.Object = "demo.Catalog/Other"
	if err := db.AddEvidenceChunk(ctx, p.RunID, chunk, 1, atoms, occ, []store.Assertion{changed}); err == nil {
		t.Fatal("accepted conflicting replay")
	}
	if rows, err := db.ListAssertions(ctx, store.AssertionQuery{Repo: repo, RunID: p.RunID}); err != nil || len(rows) != 0 {
		t.Fatal("staged facts visible", err)
	}
	reopen()
	check(stage(p.RunID))
	after, err := db.GetEvidenceChunkAccounting(ctx, p.RunID, chunk)
	check(err)
	if after != receipt {
		t.Fatal("receipt changed during restart")
	}
	wrong := p
	wrong.References = 0
	if err := db.PublishPartitionedExtractionDomain(ctx, wrong); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("bad total accepted: %v", err)
	}
	p.Root = `{"disposition":"terminal_refusal","reason":"incomplete_source"}`
	p.Facts, p.Rows, p.References = 0, 0, 0
	check(db.PublishPartitionedExtractionDomainRefusal(ctx, p))
	reopen()
	check(db.PublishPartitionedExtractionDomainRefusal(ctx, p))
	stored, err := db.GetPartitionedExtractionDomain(ctx, repo, scope.Domain)
	check(err)
	if !p.SamePublication(*stored) {
		t.Fatalf("refusal lost: %+v", stored)
	}
	atlas := func() *api.ContractCatalogService {
		return api.NewContractCatalogService(api.Options{Version: "test", Store: db, Evidence: db, Principal: func(context.Context) string { return "user:reader" }, AuthorizationProvider: "test"})
	}
	empty := func() {
		t.Helper()
		list, err := atlas().List(ctx, api.ContractCatalogQuery{}, 10, "")
		check(err)
		if len(list.Items) != 0 {
			t.Fatalf("Atlas exposed incomplete or stale facts: %+v", list.Items)
		}
	}
	empty()
	owner := "relationship:" + candidateDigest('1')
	check(db.PinPartitionedExtractionRun(ctx, p.RunID, owner))
	success := begin('8', '9')
	check(stage(success.RunID))
	check(db.PublishPartitionedExtractionDomain(ctx, success))
	reopen()
	check(db.PublishPartitionedExtractionDomain(ctx, success))
	stored, err = db.GetPartitionedExtractionDomain(ctx, repo, scope.Domain)
	check(err)
	if !success.SamePublication(*stored) || stored.PriorRunID != p.RunID {
		t.Fatal("wrong replacement or rollback floor")
	}
	detail, err := atlas().Operation(ctx, repo, claims[0].Lineage, "/"+claims[0].Object)
	check(err)
	d := detail.Declaration
	if d.Object != claims[0].Object || d.Predicate != claims[0].Predicate || d.RunID != success.RunID || len(d.Sources) != 1 {
		t.Fatalf("Atlas declaration %+v", d)
	}
	src := d.Sources[0]
	if src.Commit != head || src.Repository != repo || src.Path != occ[0].Path || src.StartLine != occ[0].StartLine || src.AtomID != atoms[0].ID {
		t.Fatalf("Atlas citation %+v", src)
	}
	next := begin('a', 'b')
	check(stage(next.RunID))
	wrong = next
	wrong.Facts = 0
	if err := db.PublishPartitionedExtractionDomain(ctx, wrong); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("bad replacement total: %v", err)
	}
	stored, err = db.GetPartitionedExtractionDomain(ctx, repo, scope.Domain)
	check(err)
	if stored.RunID != success.RunID {
		t.Fatal("bad replacement displaced the current root")
	}
	check(db.PublishPartitionedExtractionDomain(ctx, next))
	if released, err := db.ReleaseOneUnrootedPartitionRun(ctx); err != nil || released {
		t.Fatalf("released pinned refusal: %v", err)
	}
	check(db.ReconcilePartitionedExtractionOwners(ctx, []string{owner}))
	check(db.UnpinPartitionedExtractionOwner(ctx, owner))
	if released, err := db.ReleaseOneUnrootedPartitionRun(ctx); err != nil || !released {
		t.Fatalf("failed to release unpinned refusal: %v", err)
	}
	stale := begin('c', 'd')
	check(stage(stale.RunID))
	replacement := manifest
	replacement.PolicyDigest, replacement.ManifestDigest, replacement.GenerationDigest = candidateDigest('d'), candidateDigest('e'), candidateDigest('f')
	check(db.PublishCandidateManifest(ctx, replacement))
	// A superseded run must not leave an attempt claiming it is published.
	// Otherwise Atlas exhausts its coverage snapshot retries.
	if a, err := db.LatestExtractionAttempt(ctx, legacy); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("superseded attempt: %+v, %v", a, err)
	}
	for _, old := range []store.PartitionedExtractionDomain{success, stale} {
		if err := db.PublishPartitionedExtractionDomain(ctx, old); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("stale candidate authorized: %v", err)
		}
	}
	empty()
}

func TestEvidenceReversePages(t *testing.T) {
	checkEvidenceReversePages(t, newTestStore(t))
}

func checkEvidenceReversePages(t *testing.T, db evidenceContract) {
	t.Helper()
	ctx := t.Context()
	repo, head := "github.com/acme/reverse", candidateCommit('3')
	seedEvidenceRepo(t, db, repo, head)
	scope := store.ExtractionScope{Repository: repo, Commit: head, Domain: "grpc-consumer"}
	r, err := db.BeginExtractionRun(ctx, scope, "1")
	if err != nil {
		t.Fatal(err)
	}
	atoms, occ, claims := testEvidenceBatch(repo, head, "demo.Catalog/Get")
	b := claims[0]
	b.Lineage = "b.proto"
	claims[0].Lineage = "a.proto"
	if err := db.AddEvidence(ctx, r.ID, atoms, occ, []store.Assertion{b, claims[0]}); err != nil {
		t.Fatal(err)
	}
	if err := db.PublishExtractionRun(ctx, r.ID, testCoverage(2, 1)); err != nil {
		t.Fatal(err)
	}
	rows, err := db.ListAssertions(ctx, store.AssertionQuery{Repo: repo, Scope: &scope, ObjectPrefix: "demo.Catalog/", Lineage: b.Lineage})
	if err != nil || len(rows) != 1 || rows[0].Lineage != b.Lineage {
		t.Fatalf("scoped prefix: %+v %v", rows, err)
	}
	q := store.ReverseAssertionQuery{Repo: repo, RunID: r.ID, Predicate: b.Predicate, Object: b.Object, Limit: 1}
	first, err := db.ListReverseAssertions(ctx, q)
	if err != nil || len(first.Assertions) != 1 || first.Assertions[0].Lineage != "a.proto" || first.Next == nil {
		t.Fatalf("first: %+v %v", first, err)
	}
	q.After = first.Next
	last, err := db.ListReverseAssertions(ctx, q)
	if err != nil || len(last.Assertions) != 1 || last.Assertions[0].Lineage != "b.proto" || last.Next != nil {
		t.Fatalf("last: %+v %v", last, err)
	}
	q.Lineage = b.Lineage
	if page, err := db.ListReverseAssertions(ctx, q); err == nil || page != nil {
		t.Fatal("continuation crossed lineage")
	}
}
