package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	surrealdb "github.com/surrealdb/surrealdb.go"

	"github.com/bmeddeb/phebs/internal/servicecatalog"
	"github.com/bmeddeb/phebs/internal/servicecatalogv3"
)

// serviceStateV3CommitGeneration builds one catalog at an explicit source
// commit and census, as a new commit of the same repository would.
func serviceStateV3CommitGeneration(
	t *testing.T,
	repository, commit, census, version string,
	services []servicecatalog.Service,
) servicecatalogv3.Generation {
	t.Helper()
	generation := serviceStateV3Generation(t, repository, commit, version, services)
	catalog, err := generation.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	binding := generation.Root.Binding
	binding.Source.CensusDigest = "sha256:" + strings.Repeat(census, 64)
	generation, err = servicecatalogv3.Build(binding, catalog)
	if err != nil {
		t.Fatal(err)
	}
	return generation
}

type serviceStateV3RowMark struct {
	digest   string
	revision uint64
	changed  time.Time
}

func serviceStateV3RowMarks(
	t *testing.T,
	s *Surreal,
	repository string,
	keys []string,
) map[string]serviceStateV3RowMark {
	t.Helper()
	marks := make(map[string]serviceStateV3RowMark, len(keys))
	for _, key := range keys {
		row := serviceStateV3Row(t, s, repository, key)
		marks[key] = serviceStateV3RowMark{
			digest: row.StateDigest, revision: row.ControlRevision, changed: row.ChangedAt,
		}
	}
	return marks
}

func movedServiceStateV3Rows(
	before, after map[string]serviceStateV3RowMark,
) []string {
	moved := []string{}
	for key, mark := range before {
		if after[key] != mark {
			moved = append(moved, key)
		}
	}
	slices.Sort(moved)
	return moved
}

// TestServiceStateV3CommitDeltaRewritesOnlyChangedServices is the PHEBS-62
// acceptance shape at test scale: a source-only commit writes zero service
// rows while the repository epoch advances, and a commit that also renames
// one service's display name moves changed_at on that one row only. Unchanged
// services keep their provenance root yet read from the new root and HEAD.
func TestServiceStateV3CommitDeltaRewritesOnlyChangedServices(t *testing.T) {
	s := newServiceCatalogV3InternalStore(t)
	ctx := t.Context()
	repository := "example.com/acme/service-state-v3-commit-delta"
	const serviceCount = 1_100 // three service members
	services := make([]servicecatalog.Service, serviceCount)
	keys := make([]string, serviceCount)
	for index := range services {
		keys[index] = fmt.Sprintf("service-%04d", index)
		services[index] = servicecatalog.Service{
			Key: keys[index], DisplayName: fmt.Sprintf("Service %04d", index),
			Disposition: servicecatalog.DispositionAccepted, Origin: servicecatalog.OriginBase,
		}
	}
	commitA := strings.Repeat("a", 40)
	seedServiceCatalogV3Repo(t, s, repository, commitA)
	first := serviceStateV3CommitGeneration(t, repository, commitA, "1", "delta", services)
	if len(first.Root.ServiceMembers) < 2 {
		t.Fatalf("fixture needs several service members, got %d", len(first.Root.ServiceMembers))
	}
	if err := s.PublishServiceCatalogV3Candidate(ctx, first); err != nil {
		t.Fatal(err)
	}
	reconcile, err := s.BeginServiceStateV3Reconcile(ctx, repository)
	if err != nil {
		t.Fatal(err)
	}
	runServiceStateV3Plan(t, s, reconcile)
	searchA := "sha256:" + strings.Repeat("1", 64)
	activation, err := s.BeginServiceStateV3Activation(ctx, repository, searchA)
	if err != nil {
		t.Fatal(err)
	}
	runServiceStateV3Plan(t, s, activation)
	assertServiceStateV3PlanBounds(t, s, activation.Plan.Digest, serviceCount, serviceCount)
	activated, err := s.GetServiceStateV3Summary(ctx, repository)
	if err != nil {
		t.Fatal(err)
	}
	if root, _, search, ok := servicecatalogv3.RepositoryEpoch(*activated); !ok ||
		root != first.Root.Digest || search != searchA ||
		activated.CurrentCount != serviceCount {
		t.Fatalf("first activated summary = %+v", activated)
	}
	if row := serviceStateV3Row(t, s, repository, keys[0]); row.Schema !=
		servicecatalogv3.ServiceStateSchema || row.ActiveSearchGeneration != "" {
		t.Fatalf("v2 row carries repository search = %+v", row)
	}
	baseline := serviceStateV3RowMarks(t, s, repository, keys)

	// A source-only commit: new commit and census, the same catalog services.
	commitB := strings.Repeat("b", 40)
	if err := s.SetRepoIndexed(ctx, repository, commitB, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	second := serviceStateV3CommitGeneration(t, repository, commitB, "2", "delta", services)
	if second.Root.Digest == first.Root.Digest {
		t.Fatal("source-only commit did not produce a new catalog root")
	}
	if err := s.PublishServiceCatalogV3Candidate(ctx, second); err != nil {
		t.Fatal(err)
	}
	reconcile, err = s.BeginServiceStateV3Reconcile(ctx, repository)
	if err != nil || reconcile.Noop {
		t.Fatalf("source-only reconcile = %+v, %v", reconcile, err)
	}
	runServiceStateV3Plan(t, s, reconcile)
	assertServiceStateV3PlanBounds(t, s, reconcile.Plan.Digest, serviceCount*2, 0)
	reconciled, err := s.GetServiceStateV3Summary(ctx, repository)
	if err != nil {
		t.Fatal(err)
	}
	if root, _, search, ok := servicecatalogv3.RepositoryEpoch(*reconciled); !ok ||
		root != first.Root.Digest || search != searchA ||
		reconciled.CatalogGeneration != second.Root.Digest ||
		reconciled.ControlRevision != activated.ControlRevision+1 {
		t.Fatalf("source-only reconciled summary = %+v", reconciled)
	}
	// Between reconcile and activation an unchanged service is still served
	// from the epoch root (commit A), which carries the same identity.
	_, pendingReader, _ := newServiceStateV3CountingReader(t, s)
	pending, err := pendingReader.OpenService(ctx, repository, keys[1])
	if err != nil {
		t.Fatal(err)
	}
	if pending.Root.Digest != second.Root.Digest || pending.ActiveRoot.Digest != first.Root.Digest ||
		pending.ActiveProjection == nil || pending.ActiveProjection.CatalogGeneration != first.Root.Digest {
		t.Fatalf("pending unchanged service read = %+v", pending)
	}
	pending.Close()
	searchB := "sha256:" + strings.Repeat("2", 64)
	activation, err = s.BeginServiceStateV3Activation(ctx, repository, searchB)
	if err != nil || activation.Noop {
		t.Fatalf("source-only activation = %+v, %v", activation, err)
	}
	runServiceStateV3Plan(t, s, activation)
	assertServiceStateV3PlanBounds(t, s, activation.Plan.Digest, serviceCount, 0)
	if moved := movedServiceStateV3Rows(
		baseline, serviceStateV3RowMarks(t, s, repository, keys),
	); len(moved) != 0 {
		t.Fatalf("source-only commit rewrote %d service rows: %v", len(moved), moved[:min(5, len(moved))])
	}
	epoch, err := s.GetServiceStateV3Summary(ctx, repository)
	if err != nil {
		t.Fatal(err)
	}
	sourceB, err := servicecatalogv3.SourceGenerationDigest(second.Root)
	if err != nil {
		t.Fatal(err)
	}
	if root, source, search, ok := servicecatalogv3.RepositoryEpoch(*epoch); !ok ||
		root != second.Root.Digest || source != sourceB || search != searchB ||
		epoch.ControlRevision != reconciled.ControlRevision+1 ||
		epoch.CurrentCount != serviceCount || epoch.StaleCount != 0 {
		t.Fatalf("source-only epoch summary = %+v", epoch)
	}
	noop, err := s.BeginServiceStateV3Activation(ctx, repository, searchB)
	if err != nil || !noop.Noop {
		t.Fatalf("epoch activation no-op = %+v, %v", noop, err)
	}

	// An unchanged service keeps its provenance root but reads from the new
	// root and therefore the new HEAD, without opening the older root.
	counter, reader, _ := newServiceStateV3CountingReader(t, s)
	unchanged, err := reader.OpenService(ctx, repository, keys[0])
	if err != nil {
		t.Fatal(err)
	}
	if unchanged.Entry.State.Status != servicecatalog.StatusCurrent ||
		unchanged.Entry.State.ActiveCatalogGeneration != first.Root.Digest ||
		unchanged.Root.Digest != second.Root.Digest ||
		unchanged.ActiveRoot.Digest != second.Root.Digest ||
		unchanged.ActiveRoot.Binding.Source.Commit != commitB ||
		unchanged.ActiveProjection == nil ||
		unchanged.ActiveProjection.CatalogGeneration != second.Root.Digest ||
		counter.roots.Load() != 1 {
		t.Fatalf("unchanged service read = %+v (roots %d)", unchanged, counter.roots.Load())
	}
	if err := reader.Confirm(ctx, unchanged); err != nil {
		t.Fatal(err)
	}
	unchanged.Close()
	if _, err := s.ValidateServiceCatalogV3Precious(ctx); err != nil {
		t.Fatalf("source-only precious validation: %v", err)
	}

	// The acceptance commit: another source change plus one display rename.
	commitC := strings.Repeat("c", 40)
	if err := s.SetRepoIndexed(ctx, repository, commitC, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	renamed := slices.Clone(services)
	renamedIndex := serviceCount / 2
	renamed[renamedIndex].DisplayName += "-b"
	third := serviceStateV3CommitGeneration(t, repository, commitC, "3", "delta-renamed", renamed)
	if err := s.PublishServiceCatalogV3Candidate(ctx, third); err != nil {
		t.Fatal(err)
	}
	reconcile, err = s.BeginServiceStateV3Reconcile(ctx, repository)
	if err != nil {
		t.Fatal(err)
	}
	runServiceStateV3Plan(t, s, reconcile)
	assertServiceStateV3PlanBounds(t, s, reconcile.Plan.Digest, serviceCount*2, 1)
	if row := serviceStateV3Row(t, s, repository, keys[renamedIndex]); row.Status !=
		servicecatalog.StatusStale || row.DesiredCatalogGeneration != third.Root.Digest {
		t.Fatalf("renamed row after reconcile = %+v", row)
	}
	searchC := "sha256:" + strings.Repeat("3", 64)
	activation, err = s.BeginServiceStateV3Activation(ctx, repository, searchC)
	if err != nil {
		t.Fatal(err)
	}
	runServiceStateV3Plan(t, s, activation)
	assertServiceStateV3PlanBounds(t, s, activation.Plan.Digest, serviceCount, 1)
	moved := movedServiceStateV3Rows(baseline, serviceStateV3RowMarks(t, s, repository, keys))
	if !slices.Equal(moved, []string{keys[renamedIndex]}) {
		t.Fatalf("rename moved rows %v, want only %q", moved, keys[renamedIndex])
	}
	renamedRow := serviceStateV3Row(t, s, repository, keys[renamedIndex])
	if renamedRow.Status != servicecatalog.StatusCurrent ||
		renamedRow.DisplayName != renamed[renamedIndex].DisplayName ||
		renamedRow.ActiveCatalogGeneration != third.Root.Digest {
		t.Fatalf("renamed row after activation = %+v", renamedRow)
	}
	final, err := s.GetServiceStateV3Summary(ctx, repository)
	if err != nil {
		t.Fatal(err)
	}
	if root, _, search, ok := servicecatalogv3.RepositoryEpoch(*final); !ok ||
		root != third.Root.Digest || search != searchC || final.CurrentCount != serviceCount {
		t.Fatalf("rename epoch summary = %+v", final)
	}
	for _, key := range []string{keys[0], keys[renamedIndex], keys[serviceCount-1]} {
		read, err := reader.OpenService(ctx, repository, key)
		if err != nil {
			t.Fatal(err)
		}
		if read.ActiveRoot.Digest != third.Root.Digest ||
			read.ActiveRoot.Binding.Source.Commit != commitC {
			t.Fatalf("%s reads active root %q", key, read.ActiveRoot.Digest)
		}
		read.Close()
	}
	if _, err := s.ValidateServiceCatalogV3Precious(ctx); err != nil {
		t.Fatalf("rename precious validation: %v", err)
	}
}

// serviceStateV3SweepUntilIdle runs bounded lifecycle sweeps until a full pass
// neither retires nor deletes anything.
func serviceStateV3SweepUntilIdle(t *testing.T, s *Surreal) {
	t.Helper()
	cursor, idlePasses := "", 0
	for range 512 {
		sweep, err := s.SweepServiceCatalogV3Lifecycle(
			t.Context(), cursor, 64, 16, ServiceCatalogV3Retained,
		)
		if err != nil {
			t.Fatal(err)
		}
		cursor = sweep.Cursor
		if sweep.Deleted != 0 || sweep.RetiredLogicalBytes != 0 {
			idlePasses = 0
		} else if !sweep.More || cursor == "" {
			idlePasses++
		}
		if idlePasses >= 2 {
			return
		}
		if !sweep.More {
			cursor = ""
		}
	}
	t.Fatal("lifecycle sweep did not settle")
}

// TestServiceStateV3ProvenanceRootsDoNotAccumulate proves the PHEBS-62
// retention bound: unchanged current rows keep naming the root where their
// identity last changed, but that provenance is not a retention pin. After
// many commits that each change a different service, retained roots stay at
// the lifecycle constant, and a row that later turns stale is re-homed to a
// retained root so it still serves root-exact.
func TestServiceStateV3ProvenanceRootsDoNotAccumulate(t *testing.T) {
	s := newServiceCatalogV3InternalStore(t)
	ctx := t.Context()
	repository := "example.com/acme/service-state-v3-provenance-bound"
	const serviceCount, commits = 40, 14
	services := make([]servicecatalog.Service, serviceCount)
	for index := range services {
		services[index] = servicecatalog.Service{
			Key: fmt.Sprintf("service-%03d", index), DisplayName: fmt.Sprintf("Service %03d", index),
			Disposition: servicecatalog.DispositionAccepted, Origin: servicecatalog.OriginBase,
		}
	}
	census := []string{"0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "a", "b", "c", "d", "e", "f"}
	apply := func(step int, values []servicecatalog.Service) servicecatalogv3.Generation {
		t.Helper()
		commit := fmt.Sprintf("%040x", step+1)
		if step == 0 {
			seedServiceCatalogV3Repo(t, s, repository, commit)
		} else if err := s.SetRepoIndexed(ctx, repository, commit, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		generation := serviceStateV3CommitGeneration(
			t, repository, commit, census[step%len(census)], fmt.Sprintf("bound-%02d", step), values,
		)
		if err := s.PublishServiceCatalogV3Candidate(ctx, generation); err != nil {
			t.Fatal(err)
		}
		reconcile, err := s.BeginServiceStateV3Reconcile(ctx, repository)
		if err != nil {
			t.Fatal(err)
		}
		runServiceStateV3Plan(t, s, reconcile)
		return generation
	}
	activate := func(step int) {
		t.Helper()
		activation, err := s.BeginServiceStateV3Activation(
			ctx, repository, fmt.Sprintf("sha256:%064x", step+1),
		)
		if err != nil {
			t.Fatal(err)
		}
		runServiceStateV3Plan(t, s, activation)
	}
	first := apply(0, services)
	activate(0)
	for step := 1; step <= commits; step++ {
		services = slices.Clone(services)
		services[step].DisplayName += " changed"
		apply(step, services)
		activate(step)
		serviceStateV3SweepUntilIdle(t, s)
		report, err := s.ValidateServiceCatalogV3Precious(ctx)
		if err != nil {
			t.Fatalf("step %d precious validation: %v", step, err)
		}
		// Candidate, newest priors, and the summary/epoch root: a constant.
		if report.HistoricalRoots > ServiceCatalogV3Retained+1 {
			t.Fatalf("step %d retained %d historical roots", step, report.HistoricalRoots)
		}
	}
	untouched := serviceStateV3Row(t, s, repository, services[serviceCount-1].Key)
	if untouched.DesiredCatalogGeneration != first.Root.Digest ||
		untouched.ActiveCatalogGeneration != first.Root.Digest ||
		untouched.Status != servicecatalog.StatusCurrent {
		t.Fatalf("untouched row provenance = %+v", untouched)
	}
	if _, err := s.ReadServiceCatalogV3Root(ctx, repository, first.Root.Digest); err == nil {
		t.Fatal("provenance-only root was not collected")
	}
	_, reader, _ := newServiceStateV3CountingReader(t, s)
	read, err := reader.OpenService(ctx, repository, untouched.ServiceKey)
	if err != nil {
		t.Fatalf("current row with a collected provenance root: %v", err)
	}
	read.Close()

	// The untouched service now changes: its collected provenance is re-homed
	// to the prior reconciled root, which serves its stale active identity.
	priorRoot, err := s.GetServiceStateV3SummaryPoint(ctx, repository)
	if err != nil {
		t.Fatal(err)
	}
	services = slices.Clone(services)
	services[serviceCount-1].DisplayName += " changed"
	last := apply(commits+1, services)
	stale := serviceStateV3Row(t, s, repository, untouched.ServiceKey)
	if stale.Status != servicecatalog.StatusStale ||
		stale.ActiveDesiredGeneration != untouched.ActiveDesiredGeneration ||
		stale.ActiveCatalogGeneration != priorRoot.CatalogGeneration ||
		stale.DesiredCatalogGeneration != last.Root.Digest {
		t.Fatalf("re-homed stale row = %+v", stale)
	}
	serviceStateV3SweepUntilIdle(t, s)
	staleRead, err := reader.OpenService(ctx, repository, untouched.ServiceKey)
	if err != nil {
		t.Fatalf("stale row after re-home: %v", err)
	}
	if staleRead.ActiveRoot.Digest != priorRoot.CatalogGeneration ||
		staleRead.ActiveProjection.CatalogGeneration != priorRoot.CatalogGeneration {
		t.Fatalf("stale row active root = %q", staleRead.ActiveRoot.Digest)
	}
	staleRead.Close()
	if _, err := s.ValidateServiceCatalogV3Precious(ctx); err != nil {
		t.Fatalf("stale re-home precious validation: %v", err)
	}
	activate(commits + 1)
	serviceStateV3SweepUntilIdle(t, s)

	// Restore round trip of the selected snapshot while current rows name
	// collected provenance roots: select this epoch, advance once more, then
	// run the restore rollback and the restored precious validation.
	selected := serviceStateV3PreimageSelect(
		ctx, t, s, repository, fmt.Sprintf("sha256:%064x", commits+2),
	)
	services = slices.Clone(services)
	services[0].DisplayName += " after selection"
	apply(commits+2, services)
	if err := s.RestoreSelectedServiceStateV3ForRestore(ctx); err != nil {
		t.Fatalf("restore selected snapshot: %v", err)
	}
	restoredSummary, err := s.GetServiceStateV3SummaryPoint(ctx, repository)
	if err != nil || restoredSummary.ControlRevision != selected.StateControlRevision ||
		restoredSummary.SummaryDigest != selected.StateSummaryDigest {
		t.Fatalf("restored summary = %+v, %v", restoredSummary, err)
	}
	if _, err := s.validateServiceCatalogV3Precious(ctx, true); err != nil {
		t.Fatalf("restored precious validation: %v", err)
	}
	for _, service := range services {
		read, err := reader.OpenServiceSelected(ctx, selected, service.Key)
		if err != nil {
			t.Fatalf("restored %s: %v", service.Key, err)
		}
		if read.Entry.State.Status != servicecatalog.StatusCurrent ||
			read.ActiveRoot.Digest != selected.CatalogRootDigest {
			t.Fatalf("restored %s active root %q", service.Key, read.ActiveRoot.Digest)
		}
		read.Close()
	}
}

// TestServiceStateV3EpochWriteFencesAndRestoreAuthority covers the PHEBS-62
// epoch-summary commit: it refuses a missing summary-preimage target, a stale
// selector census, and any pending accepted row. After a restore clears every
// plan, the zero-row activation recreates the repair-0 activation authority
// without a new commit.
func TestServiceStateV3EpochWriteFencesAndRestoreAuthority(t *testing.T) {
	s := newServiceCatalogV3InternalStore(t)
	ctx := t.Context()
	repository := "example.com/acme/service-state-v3-epoch-fences"
	commit := strings.Repeat("e", 40)
	seedServiceCatalogV3Repo(t, s, repository, commit)
	services := serviceStateV3HeadroomServices(4_700)
	generation := serviceStateV3Generation(t, repository, commit, "epoch-fences", services)
	if len(generation.Root.ServiceMembers) <= int(ServiceStateV3ActivationTransitionTargetOffset) {
		t.Fatalf("fixture has %d service members", len(generation.Root.ServiceMembers))
	}
	if err := s.PublishServiceCatalogV3Candidate(ctx, generation); err != nil {
		t.Fatal(err)
	}
	reconcile, err := s.BeginServiceStateV3Reconcile(ctx, repository)
	if err != nil {
		t.Fatal(err)
	}
	runServiceStateV3Plan(t, s, reconcile)
	searchA := "sha256:" + strings.Repeat("a", 64)
	activation, err := s.BeginServiceStateV3Activation(ctx, repository, searchA)
	if err != nil {
		t.Fatal(err)
	}
	runServiceStateV3Plan(t, s, activation)
	selected := serviceStateV3PreimageSelect(ctx, t, s, repository, searchA)
	if _, err := s.ReadServiceStateV3ActivationAuthority(ctx, selected); err != nil {
		t.Fatalf("selected activation authority: %v", err)
	}

	// A search-only activation: member chunks write nothing; the final chunk
	// moves only the epoch summary, preserving the selected summary.
	searchB := "sha256:" + strings.Repeat("b", 64)
	moved, err := s.BeginServiceStateV3Activation(ctx, repository, searchB)
	if err != nil || moved.Noop {
		t.Fatalf("search-only activation = %+v, %v", moved, err)
	}
	expandServiceStateV3Plan(t, s, moved)
	for offset := range int64(moved.Plan.TotalChunks - 1) {
		plan, err := s.getServiceStateV3Plan(ctx, moved.Plan.Digest)
		if err != nil {
			t.Fatal(err)
		}
		chunk := serviceStateV3HeadroomClaimContext(ctx, t, s, *plan, offset)
		if result, err := s.ProcessServiceStateV3Chunk(ctx, chunk); err != nil || result.Applied != 0 {
			t.Fatalf("member chunk %d = %+v, %v", offset, result, err)
		}
		if err := s.CompleteGenerationChunk(ctx, chunk); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := s.getServiceStateV3Plan(ctx, moved.Plan.Digest)
	if err != nil {
		t.Fatal(err)
	}
	final := serviceStateV3HeadroomClaimContext(ctx, t, s, *plan, int64(plan.TotalChunks-1))
	summary, err := s.getRawServiceStateV3Summary(ctx, repository)
	if err != nil {
		t.Fatal(err)
	}
	source, err := servicecatalogv3.SourceGenerationDigest(generation.Root)
	if err != nil {
		t.Fatal(err)
	}
	epoch := *summary
	epoch.ActiveCatalogGeneration, epoch.ActiveSourceGeneration = generation.Root.Digest, source
	epoch.ActiveSearchGeneration = searchB
	epoch.ControlRevision++
	epoch.UpdatedAt = storeTimestamp(time.Now())
	if err := servicecatalogv3.SetRepositoryStateDigest(&epoch); err != nil {
		t.Fatal(err)
	}
	nextPlan := *plan
	nextPlan.NextChunk++
	nextPlan.State = serviceStateV3Activated
	nextPlan.SummaryControlRevision, nextPlan.SummaryDigest = epoch.ControlRevision, epoch.SummaryDigest
	targets, err := s.serviceStateV3WriteTargetCensus(ctx, *plan, nil, true)
	if err != nil || !targets.selectorPresent || !targets.summaryPreimage {
		t.Fatalf("epoch write census = %+v, %v", targets, err)
	}
	assertEpochUnchanged := func() {
		t.Helper()
		current, err := s.getRawServiceStateV3Summary(ctx, repository)
		if err != nil || current.SummaryDigest != summary.SummaryDigest {
			t.Fatalf("refused epoch write changed the summary: %+v, %v", current, err)
		}
		after, err := s.getServiceStateV3Plan(ctx, plan.Digest)
		if err != nil || after.State != serviceStateV3Running {
			t.Fatalf("refused epoch write changed the plan: %+v, %v", after, err)
		}
	}
	commit3 := func(targets serviceStateV3WriteTargets, createSummary bool, payload int) error {
		return s.commitServiceStateV3TargetChunk(ctx, final, *plan, nextPlan, nil,
			summary, &epoch, false, true, targets, nil, createSummary, payload)
	}
	if err := commit3(targets, false, 2); err == nil {
		t.Fatal("epoch write omitted the selected summary preimage")
	}
	assertEpochUnchanged()
	stale := targets
	stale.selectorPresent = false
	if err := commit3(stale, true, 3); err == nil {
		t.Fatal("epoch write admitted a stale selector census")
	}
	assertEpochUnchanged()
	pendingKey := services[len(services)/2].Key
	if _, err := surrealdb.Query[any](ctx, s.db, "UPDATE $rid SET status = 'stale' RETURN NONE",
		map[string]any{"rid": serviceStateV3ID(repository, pendingKey)}); err != nil {
		t.Fatal(err)
	}
	if err := commit3(targets, true, 3); err == nil {
		t.Fatal("epoch write admitted a pending accepted row")
	}
	assertEpochUnchanged()
	if _, err := surrealdb.Query[any](ctx, s.db, "UPDATE $rid SET status = 'current' RETURN NONE",
		map[string]any{"rid": serviceStateV3ID(repository, pendingKey)}); err != nil {
		t.Fatal(err)
	}
	if result, err := s.ProcessServiceStateV3Chunk(ctx, final); err != nil || !result.Settled {
		t.Fatalf("epoch final chunk = %+v, %v", result, err)
	}
	if err := s.CompleteGenerationChunk(ctx, final); err != nil {
		t.Fatal(err)
	}
	written, err := s.GetServiceStateV3SummaryPoint(ctx, repository)
	if err != nil {
		t.Fatal(err)
	}
	if root, _, search, ok := servicecatalogv3.RepositoryEpoch(written); !ok ||
		root != generation.Root.Digest || search != searchB {
		t.Fatalf("epoch summary = %+v", written)
	}

	// Restore: roll back to the selected snapshot and clear every plan. The
	// epoch already names (root, search A), yet activation is not a no-op
	// until it settles a plan that binds this summary.
	if err := s.RestoreSelectedServiceStateV3ForRestore(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearAllGenerationScheduleStateForRestore(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadServiceStateV3ActivationAuthority(ctx, selected); err == nil {
		t.Fatal("activation authority survived the restore plan clear")
	}
	if noop, err := s.BeginServiceStateV3Reconcile(ctx, repository); err != nil || !noop.Noop {
		t.Fatalf("restored reconcile = %+v, %v", noop, err)
	}
	reactivation, err := s.BeginServiceStateV3Activation(ctx, repository, searchA)
	if err != nil || reactivation.Noop || reactivation.Plan.Repair != 0 {
		t.Fatalf("restored activation = %+v, %v", reactivation, err)
	}
	runServiceStateV3Plan(t, s, reactivation)
	assertServiceStateV3PlanBounds(t, s, reactivation.Plan.Digest, int64(len(services)), 0)
	if _, err := s.ReadServiceStateV3ActivationAuthority(ctx, selected); err != nil {
		t.Fatalf("restored activation authority: %v", err)
	}
	if again, err := s.BeginServiceStateV3Activation(ctx, repository, searchA); err != nil || !again.Noop {
		t.Fatalf("restored activation no-op = %+v, %v", again, err)
	}
}
