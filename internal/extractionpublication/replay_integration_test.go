package extractionpublication_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/candidate"
	"github.com/bmeddeb/phebs/internal/candidateid"
	"github.com/bmeddeb/phebs/internal/extract"
	"github.com/bmeddeb/phebs/internal/extract/extractors/protodecl"
	"github.com/bmeddeb/phebs/internal/extract/sdk"
	"github.com/bmeddeb/phebs/internal/extractionpublication"
	"github.com/bmeddeb/phebs/internal/store"
	phebssync "github.com/bmeddeb/phebs/internal/sync"
)

type replayCountingExtractor struct {
	sdk.Extractor
	calls int
}

func (*replayCountingExtractor) PartitionReplayable() bool { return true }
func (extractor *replayCountingExtractor) Extract(ctx context.Context, corpus sdk.Corpus, emit sdk.Emit) (sdk.Coverage, error) {
	extractor.calls++
	return extractor.Extractor.Extract(ctx, corpus, emit)
}

type replayCountingStore struct {
	recoveryStore
	reads   int
	missing bool
}

func (state *replayCountingStore) GetPartitionedExtractionReplayRoot(ctx context.Context, repository, domain, runID string) (string, string, error) {
	state.reads++
	if state.missing {
		return "", "", store.ErrNotFound
	}
	return state.recoveryStore.GetPartitionedExtractionReplayRoot(ctx, repository, domain, runID)
}

func TestPartitionReplayNativeDeltaReturnAndRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	checkPartitionReplay(t, ctx, newRecoveryPreparationFixtureOptions(t, ctx, 3, false))
}
func checkPartitionReplay(t *testing.T, ctx context.Context, fixture *recoveryPreparationFixture) {
	t.Helper()
	repositoryDir, err := phebssync.SafeRepoDir(fixture.dataDir, fixture.repository)
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(filepath.Join(repositoryDir, "orders0.proto"))
	if err != nil {
		t.Fatal(err)
	}
	extractor := &replayCountingExtractor{Extractor: protodecl.New()}
	fixture.runtime.Executor = &extract.EvidencePartitionExecutor{Evidence: fixture.evidence, Extractors: []extract.Extractor{extractor}}
	fixture.source.Source = extractionpublication.GitSparseSource{
		DataDir: fixture.dataDir, OpenDomain: fixture.reconciler.OpenDomain, PartitionReplay: true,
	}
	sealStore := &replayCountingStore{recoveryStore: fixture.state}
	var reports []extractionpublication.PartitionTimingReport
	fixture.runtime.TimingReports = func(raw []byte) error {
		var report extractionpublication.PartitionTimingReport
		if err := json.Unmarshal(raw, &report); err != nil {
			return err
		}
		reports = append(reports, report)
		return nil
	}
	policies := []candidate.Policy{{
		Domain: extractor.Domain(), Version: extractor.Version(), Plane: candidate.PlaneLocal,
		EnumerationPolicy: "proto-contract-paths-v1", Enumerate: extractor.Candidate, Required: extractor.Candidate,
		ExecutionPartitionPolicy: candidate.WholeRepositoryExecutionSubrangePolicy, ExecutionMaxRecords: 1,
	}}
	fixture.reconciler.OpenCandidate = func(ctx context.Context, _ string) (*candidate.Publication, error) {
		identities, err := candidate.PolicyIdentities(policies)
		if err != nil {
			return nil, err
		}
		return candidate.OpenContext(ctx, fixture.reconciler.CandidateRoot, candidate.Expected{
			Repository: fixture.repository, Commit: fixture.commit, Policies: identities,
			PolicyDigest:     fixture.authority.CandidatePolicyDigest,
			GenerationDigest: fixture.authority.CandidateGenerationDigest, ManifestDigest: fixture.authority.CandidateManifestDigest,
		})
	}
	fence := fixture.runtime.Fence.(extractionpublication.AuthorityFence)
	fence.Current = func(_ context.Context, plan candidate.DomainResultPlan) error {
		if plan.CandidateGenerationDigest != fixture.authority.CandidateGenerationDigest ||
			plan.SourceGenerationDigest != fixture.authority.SourceGenerationDigest ||
			plan.ObservationGenerationDigest != fixture.authority.ObservationGenerationDigest {
			return extractionpublication.ErrStale
		}
		return nil
	}
	fixture.runtime.Fence = fence
	advance := func(epoch string, content []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repositoryDir, "orders0.proto"), content, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repositoryDir, "README.md"), []byte(epoch), 0o600); err != nil {
			t.Fatal(err)
		}
		recoveryPreparationGit(t, ctx, repositoryDir, "add", "--", "orders0.proto", "README.md")
		recoveryPreparationGit(t, ctx, repositoryDir, "-c", "user.name=Neutral", "-c", "user.email=neutral@example.invalid", "commit", "-q", "-m", epoch)
		fixture.commit = strings.TrimSpace(recoveryPreparationGit(t, ctx, repositoryDir, "rev-parse", "HEAD"))
		stage := t.TempDir()
		manifest, err := candidate.Build(ctx, candidate.Request{
			RepoDir: repositoryDir, OutputDir: stage, Repository: fixture.repository, Commit: fixture.commit, Policies: policies,
		})
		if err != nil {
			t.Fatal(err)
		}
		identities, err := candidate.PolicyIdentities(policies)
		if err != nil {
			t.Fatal(err)
		}
		selected, err := candidate.PublishContext(ctx, fixture.reconciler.CandidateRoot, stage, candidate.Expected{
			Repository: fixture.repository, Commit: fixture.commit, Policies: identities, PolicyDigest: manifest.PolicyDigest,
			GenerationDigest: manifest.GenerationDigest, ManifestDigest: manifest.Digest,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := candidate.FinishPublication(fixture.reconciler.CandidateRoot, fixture.repository); err != nil {
			t.Fatal(err)
		}
		if err := fixture.state.SetRepoIndexed(ctx, fixture.repository, fixture.commit, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		if err := fixture.state.PublishCandidateManifest(ctx, store.CandidateManifestPublication{
			Repository: fixture.repository, HeadCommit: fixture.commit, ManifestPath: candidateid.ManifestName(fixture.repository),
			PolicyDigest: selected.PolicyDigest, ManifestDigest: selected.ManifestDigest, GenerationDigest: selected.GenerationDigest,
		}); err != nil {
			t.Fatal(err)
		}
		fixture.authority.CandidatePolicyDigest = selected.PolicyDigest
		fixture.authority.CandidateManifestDigest = selected.ManifestDigest
		fixture.authority.CandidateGenerationDigest = selected.GenerationDigest
		fixture.authority.SourceGenerationDigest = recoveryPreparationDigest("source " + fixture.commit)
		fixture.authority.ObservationGenerationDigest = recoveryPreparationDigest("observation " + fixture.commit)
	}
	var coldSemantics []string
	blockCacheWrite := false
	cacheDirectory := func(generation string) string {
		return filepath.Join(fixture.runtime.Root, strings.TrimPrefix(recoveryPreparationDigest(fixture.repository), "sha256:"),
			strings.TrimPrefix(generation, "sha256:"), strings.TrimPrefix(recoveryPreparationDigest(extractor.Domain()), "sha256:"))
	}
	run := func(epoch string, wantCalls, wantReused int) string {
		t.Helper()
		// A fresh index simulates a process restart between epochs.
		fixture.runtime.Replay = &extractionpublication.PartitionReplay{Store: sealStore}
		reports, sealStore.reads = nil, 0
		started := time.Now()
		prior, priorErr := fixture.state.GetPartitionedExtractionDomainReference(ctx, fixture.repository, extractor.Domain())
		if priorErr != nil && !errors.Is(priorErr, store.ErrNotFound) {
			t.Fatal(priorErr)
		}
		generation, err := fixture.reconciler.Reconcile(ctx, fixture.repository)
		if err != nil {
			t.Fatal(err)
		}
		if blockCacheWrite {
			if err := os.Mkdir(filepath.Join(cacheDirectory(generation), "replay-00000.jsonl"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		schedule := fixture.schedule(t, ctx)
		for schedule.NextOffset < schedule.TotalItems {
			value, err := fixture.state.ExpandGenerationSchedule(ctx, fixture.repository, schedule.Stage, schedule.Generation)
			if err != nil {
				t.Fatal(err)
			}
			schedule = *value
		}
		for ordinal := range 3 {
			chunk, err := fixture.state.ClaimGenerationChunk(ctx, store.GenerationResourceExtraction, "partition-replay")
			if err != nil {
				t.Fatal(err)
			}
			if err := fixture.runtime.Handle(ctx, *chunk); err != nil {
				t.Fatal(err)
			}
			if ordinal < 2 {
				current, currentErr := fixture.state.GetPartitionedExtractionDomainReference(ctx, fixture.repository, extractor.Domain())
				if priorErr == nil && (currentErr != nil || current != prior) ||
					priorErr != nil && !errors.Is(currentErr, store.ErrNotFound) {
					t.Fatal("partial replay generation became visible", currentErr)
				}
			}
			if err := fixture.state.CompleteGenerationChunk(ctx, *chunk); err != nil {
				t.Fatal(err)
			}
		}
		reused := 0
		for _, report := range reports {
			if report.Reused {
				reused++
			}
		}
		if len(reports) != 3 || reused != wantReused || extractor.calls != wantCalls || sealStore.reads > 1 {
			t.Fatalf("%s calls=%d reused=%d reports=%d root reads=%d", epoch, extractor.calls, reused, len(reports), sealStore.reads)
		}
		published := fixture.publication(t, ctx)
		progress, err := fixture.runtime.Progress(ctx, fixture.repository)
		if err != nil || progress.Generation != schedule.Generation || progress.State != "current" {
			t.Fatalf("current progress lost the selected execution generation: %+v, %v", progress, err)
		}
		semantics := make([]string, 0, len(published.assertions))
		for _, assertion := range published.assertions {
			semantics = append(semantics, strings.Join([]string{assertion.Predicate, assertion.Subject, assertion.Object,
				assertion.Lineage, assertion.Tier, assertion.CodeRole, assertion.Detail}, "\x00"))
		}
		sort.Strings(semantics)
		if epoch == "cold A" {
			coldSemantics = semantics
		} else if epoch == "one-file B" && reflect.DeepEqual(semantics, coldSemantics) ||
			epoch == "A-return" && !reflect.DeepEqual(semantics, coldSemantics) {
			t.Fatal("delta/return semantics do not match their inputs")
		}
		for _, atom := range published.atoms {
			for _, occurrence := range atom.Occurrences {
				if occurrence.Commit != fixture.commit {
					t.Fatalf("%s reused an old citation commit %s", epoch, occurrence.Commit)
				}
			}
		}
		for _, result := range published.root.Results {
			if blockCacheWrite && result.PartitionOrdinal == 0 {
				if result.Schema != candidate.PartitionResultSchema || result.ReplayContentDigest != "" {
					t.Fatal("failed optional cache acquired authoritative binding")
				}
				continue
			}
			if result.Schema != candidate.PartitionResultSchemaV2 || result.ReplayInputDigest == "" || result.ReplayContentDigest == "" {
				t.Fatal("published root lacks its authenticated replay binding")
			}
		}
		t.Logf("%s wall=%s extractor_calls=%d reused=%d/3 seal_reads=%d facts=%d", epoch, time.Since(started), wantCalls, reused, sealStore.reads, published.root.Totals.Facts)
		return generation
	}
	run("cold A", 3, 0)
	changed := []byte(strings.ReplaceAll(string(original), "Get(", "Fetch("))
	advance("B", changed)
	run("one-file B", 4, 2)
	advance("A-return", original)
	generation := run("A-return", 5, 2)
	paths, err := filepath.Glob(filepath.Join(fixture.runtime.Root, "*", strings.TrimPrefix(generation, "sha256:"), "*", "replay-00001.jsonl"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("replay file inventory %v, %v", paths, err)
	}
	if err := os.WriteFile(paths[0], []byte("corrupt optional cache"), 0o600); err != nil {
		t.Fatal(err)
	}
	advance("corrupt cache", original)
	generation = run("corrupt cache rejected", 6, 2)
	paths, err = filepath.Glob(filepath.Join(fixture.runtime.Root, "*", strings.TrimPrefix(generation, "sha256:"), "*", "replay-00001.jsonl"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("replay file inventory %v, %v", paths, err)
	}
	if err := os.Remove(paths[0]); err != nil {
		t.Fatal(err)
	}
	advance("missing cache", original)
	run("missing cache rebuilt", 7, 2)
	policies[0].EnumerationPolicy = "proto-contract-paths-v2"
	advance("policy change", original)
	run("policy change", 10, 0)
	implementation := recoveryPreparationDigest("implementation revision")
	fixture.reconciler.ImplementationRevisions = implementation
	fixture.runtime.Executor.(*extract.EvidencePartitionExecutor).ImplementationRevisions = implementation
	run("implementation revision at unchanged HEAD", 13, 0)
	sealStore.missing = true
	advance("missing seal", original)
	run("missing seal refused", 16, 0)
	sealStore.missing = false
	blockCacheWrite = true
	advance("optional write failure", original)
	generation = run("optional write failure", 16, 3)
	blockCacheWrite = false
	for ordinal := range 3 {
		if err := os.Remove(filepath.Join(cacheDirectory(generation), fmt.Sprintf("replay-%05d.jsonl", ordinal))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fixture.runtime.Current(ctx, fixture.repository, extractor.Domain()); err != nil {
		t.Fatal("auxiliary cache cleanup invalidated published evidence", err)
	}
	advance("cache cleanup rebuild", original)
	generation = run("cache cleanup rebuild", 19, 0)
	beforeRestore := fixture.publication(t, ctx)
	// Backup excludes this reconstructible tree. Preserve its exact store
	// root and run while recreating the same filesystem controls after restore.
	if err := os.RemoveAll(fixture.runtime.Root); err != nil {
		t.Fatal(err)
	}
	acquisitions := fixture.source.acquisitions
	restored, err := fixture.reconciler.Reconcile(ctx, fixture.repository)
	if err != nil || restored != generation || fixture.source.acquisitions != acquisitions || extractor.calls != 19 {
		t.Fatalf("v2 result restore = %s %v", restored, err)
	}
	afterRestore := fixture.publication(t, ctx)
	if afterRestore.stored != beforeRestore.stored || !reflect.DeepEqual(afterRestore.root, beforeRestore.root) {
		t.Fatal("v2 result restore changed authoritative bytes")
	}
	advance("after restore", original)
	run("cold cache after restore", 22, 0)
	current := fixture.publication(t, ctx)
	for _, scope := range [][2]string{{"example.invalid/foreign", extractor.Domain()}, {fixture.repository, "foreign-domain"}} {
		if plan, root, err := fixture.state.GetPartitionedExtractionReplayRoot(ctx, scope[0], scope[1], current.stored.RunID); err == nil || plan != "" || root != "" {
			t.Fatalf("foreign replay seal = %s %s %v", plan, root, err)
		}
	}
	if released, err := fixture.state.ReleaseOneUnrootedPartitionRun(ctx); err != nil || !released {
		t.Fatalf("replay retained an otherwise collectable run: %t %v", released, err)
	}
}
