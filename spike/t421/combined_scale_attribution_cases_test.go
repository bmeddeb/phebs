package t421

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/candidate"
	"github.com/bmeddeb/phebs/internal/extractionpublication"
	"github.com/bmeddeb/phebs/internal/generationscheduler"
	"github.com/bmeddeb/phebs/internal/store"
)

func combinedTimingFixture() (combinedReadiness, combinedReadinessSample) {
	ready := combinedReadiness{start: time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC), commit: strings.Repeat("a", 40), version: "fixture-v1"}
	sample := combinedReadinessSample{IndexedCommit: ready.commit, CatalogCommit: ready.commit, CatalogVersion: ready.version,
		Source: SHA256([]byte("source")), ObservationSource: SHA256([]byte("source")), Observation: SHA256([]byte("observation")),
		Extraction: SHA256([]byte("extraction")), IndexedReady: true, SearchReady: true, EvidenceReady: true, CatalogReady: true}
	return ready, sample
}

func combinedTimingLog(at time.Time, marker string, value any) string {
	raw, _ := json.Marshal(value)
	return at.UTC().Format("2006/01/02 15:04:05") + " " + marker + string(raw) + "\n"
}

func combinedTimingReports(ready combinedReadiness, reused int) string {
	var log strings.Builder
	for ordinal := range 3 {
		report := extractionpublication.PartitionTimingReport{Schema: extractionpublication.PartitionTimingSchema,
			Identity: SHA256([]byte(fmt.Sprint(ordinal))), Generation: ready.ExtractionGeneration, Domain: "proto-contract",
			Outcome: "completed", Reused: ordinal < reused, SourceAcquireMS: 10, ExecutorMS: 20, ResultMS: 5, AssemblyMS: 15, TotalMS: 50}
		log.WriteString(combinedTimingLog(ready.start.Add(12*time.Second), "extraction partition timing: ", report))
	}
	return log.String()
}

func combinedTimingJobs(ready combinedReadiness) string {
	var log strings.Builder
	for _, job := range []struct {
		kind          string
		end, duration int64
	}{
		{"connection_sync_job", 2, 2}, {"indexing_job", 11, 10}, {"resolver_catalog_job", 15, 10}, {"relationship_publication_job", 15, 10},
	} {
		target := "example.invalid/timing"
		if job.kind == "connection_sync_job" {
			target = "t422-local"
		}
		report := store.JobLifecycleReport{Schema: store.JobLifecycleSchema, JobID: job.kind + ":fixture", Kind: store.JobKind(job.kind),
			Target: target, Attempt: 1, Event: "done", Outcome: "success", HandleMS: job.duration * 1000}
		log.WriteString(combinedTimingLog(ready.start.Add(time.Duration(job.end)*time.Second), "job lifecycle: ", report))
	}
	return log.String()
}

func TestCombinedTimingColdDeltaAndReturn(t *testing.T) {
	for _, epoch := range []struct {
		name   string
		reused int
	}{{"cold", 0}, {"delta", 2}, {"a-return", 2}} {
		t.Run(epoch.name, func(t *testing.T) {
			ready, sample := combinedTimingFixture()
			ready.SearchTrace = &combinedSearchTrace{}
			sample.EvidenceReady, sample.CatalogReady = false, false
			ready.observe(ready.start.Add(11*time.Second), sample)
			sample.EvidenceReady = true
			ready.observe(ready.start.Add(15*time.Second), sample)
			sample.CatalogReady = true
			ready.observe(ready.start.Add(30*time.Second), sample)
			log := combinedTimingJobs(ready) + combinedTimingReports(ready, epoch.reused)
			chunk := generationscheduler.ChunkLifecycleReport{Schema: generationscheduler.ChunkLifecycleSchema, Identity: SHA256([]byte("state")),
				Generation: SHA256([]byte("catalog")), Stage: store.ServiceStateV3ReconcileStage, Event: "settled", Outcome: "deferred"}
			log += combinedTimingLog(ready.start.Add(16*time.Second), "generation chunk lifecycle: ", chunk)
			chunk.Event, chunk.Outcome = "started", "running"
			log += combinedTimingLog(ready.start.Add(28*time.Second), "generation chunk lifecycle: ", chunk)
			chunk.Event, chunk.Outcome, chunk.DurationMS = "settled", "completed", 2000
			log += combinedTimingLog(ready.start.Add(30*time.Second), "generation chunk lifecycle: ", chunk)
			timing, err := combinedAnalyzeTiming(strings.NewReader(log), ready, "example.invalid/timing", ready.start.Add(30*time.Second), 3)
			if err != nil || timing.ReusedPartitions != epoch.reused || timing.ReportedPartitions != 3 || timing.BusySeconds != 17 || timing.UnattributedSeconds != 1 || timing.ObservedWaitSeconds != 12 ||
				timing.IndexHandleSeconds != 10 || timing.Readiness.SearchTrace.IndexDoneSeconds != 11 ||
				timing.PartitionAttempts != 3 || timing.ExecutorSeconds != .06 {
				t.Fatalf("timing=%+v err=%v", timing, err)
			}
			if *timing.Readiness.SearchSeconds != 11 || *timing.Readiness.EvidenceSeconds != 15 || *timing.Readiness.CatalogSeconds != 30 {
				t.Fatal("readiness clocks were conflated")
			}
			found := false
			for _, stage := range timing.Stages {
				if stage.Stage == store.ServiceStateV3ReconcileStage {
					found = stage.DeferredWaitSeconds == 12 && stage.BusySeconds == 2
				}
			}
			if !found {
				t.Fatal("catalog deferral wait was lost")
			}
			t.Logf("%s parser executions=%d reused=%d busy=%gs unattributed=%gs", epoch.name, 3-timing.ReusedPartitions, timing.ReusedPartitions, timing.BusySeconds, timing.UnattributedSeconds)
		})
	}
}

func TestCombinedReadinessRequiresMatchingAuthority(t *testing.T) {
	for _, mode := range []string{"commit", "source", "observation", "generation", "evidence_missing", "catalog_commit", "catalog_version", "catalog_missing"} {
		t.Run(mode, func(t *testing.T) {
			ready, sample := combinedTimingFixture()
			switch mode {
			case "commit":
				sample.IndexedCommit = strings.Repeat("b", 40)
			case "source":
				sample.ObservationSource = SHA256([]byte("stale source"))
			case "observation":
				sample.Observation = ""
			case "generation":
				sample.Extraction = ""
			case "evidence_missing":
				sample.EvidenceReady = false
			case "catalog_commit":
				sample.CatalogCommit = strings.Repeat("b", 40)
			case "catalog_version":
				sample.CatalogVersion = "stale"
			case "catalog_missing":
				sample.CatalogReady = false
			}
			ready.observe(ready.start.Add(time.Second), sample)
			if mode == "commit" && ready.SearchSeconds != nil {
				t.Fatal("stale search accepted")
			}
			if (mode == "commit" || mode == "source" || mode == "observation" || mode == "generation" || mode == "evidence_missing") && ready.EvidenceSeconds != nil {
				t.Fatal("stale evidence accepted")
			}
			if (mode == "commit" || strings.HasPrefix(mode, "catalog_")) && ready.CatalogSeconds != nil {
				t.Fatal("stale catalog accepted")
			}
			if _, err := combinedAnalyzeTiming(strings.NewReader(""), ready, "example.invalid/timing", ready.start.Add(30*time.Second), 3); err == nil {
				t.Fatal("missing readiness admitted")
			}
		})
	}
	ready, sample := combinedTimingFixture()
	ready.observe(ready.start.Add(time.Second), sample)
	sample.Extraction = SHA256([]byte("replacement"))
	ready.observe(ready.start.Add(5*time.Second), sample)
	if *ready.EvidenceSeconds != 5 || *ready.SearchSeconds != 1 || *ready.CatalogSeconds != 1 {
		t.Fatal("replacement retained stale evidence milestone")
	}
}

func TestCombinedTimingRefusesMissingAndMalformedEvents(t *testing.T) {
	ready, sample := combinedTimingFixture()
	ready.observe(ready.start.Add(time.Second), sample)
	jobs, partitions := combinedTimingJobs(ready), combinedTimingReports(ready, 2)
	for _, mode := range []string{"missing_partition", "missing_jobs", "wrong_generation", "failed_latest", "malformed", "timestamp", "truncated", "oversized_line", "duration_overflow"} {
		t.Run(mode, func(t *testing.T) {
			log := jobs + partitions
			switch mode {
			case "missing_partition":
				log = jobs + strings.Join(strings.Split(partitions, "\n")[:2], "\n") + "\n"
			case "missing_jobs":
				log = partitions
			case "wrong_generation":
				log = strings.ReplaceAll(log, ready.ExtractionGeneration, SHA256([]byte("stale")))
			case "failed_latest":
				report := extractionpublication.PartitionTimingReport{Schema: extractionpublication.PartitionTimingSchema, Identity: SHA256([]byte("0")),
					Generation: ready.ExtractionGeneration, Domain: "proto-contract", Attempt: 1, Outcome: "failed", FailureClass: extractionpublication.PartitionFailureOther}
				log += combinedTimingLog(ready.start.Add(20*time.Second), "extraction partition timing: ", report)
			case "malformed":
				log += "2026/12/12 00:00:20 extraction partition timing: {}\n"
			case "timestamp":
				log = strings.Replace(log, "2026/12/12 00:00:02", "no timestamp", 1)
			case "truncated":
				log = strings.TrimSuffix(log, "\n")
			case "oversized_line":
				log += strings.Repeat("x", combinedTimingLineBytes) + "\n"
			case "duration_overflow":
				log = strings.Replace(log, `"executor_ms":20`, `"executor_ms":9223372036854775807`, 1)
			}
			result, err := combinedAnalyzeTiming(strings.NewReader(log), ready, "example.invalid/timing", ready.start.Add(30*time.Second), 3)
			if err == nil || result.ReusedPartitions != -1 {
				t.Fatalf("incomplete trace claimed reuse=%d err=%v", result.ReusedPartitions, err)
			}
		})
	}
	// A stale generation and a lower-attempt duplicate cannot change the count.
	stale := strings.ReplaceAll(partitions, ready.ExtractionGeneration, SHA256([]byte("stale")))
	result, err := combinedAnalyzeTiming(strings.NewReader(jobs+partitions+partitions+stale), ready, "example.invalid/timing", ready.start.Add(30*time.Second), 3)
	if err != nil || result.ReusedPartitions != 2 || result.ReportedPartitions != 3 {
		t.Fatal(result, err)
	}
	selected, err := combinedPartitionReports(strings.NewReader(partitions+stale), ready.ExtractionGeneration)
	if err != nil || len(selected) != 3 {
		t.Fatal("refusal reader lost current-generation identity", selected, err)
	}
	if _, err := combinedPartitionReports(strings.NewReader(strings.TrimSuffix(partitions, "\n")), ready.ExtractionGeneration); err == nil {
		t.Fatal("refusal reader accepted a partial log")
	}
	late := extractionpublication.PartitionTimingReport{Schema: extractionpublication.PartitionTimingSchema, Identity: SHA256([]byte("0")),
		Generation: ready.ExtractionGeneration, Domain: "proto-contract", Outcome: "failed", FailureClass: extractionpublication.PartitionFailureOther}
	result, err = combinedAnalyzeTiming(strings.NewReader(jobs+partitions+combinedTimingLog(ready.start.Add(20*time.Second), "extraction partition timing: ", late)),
		ready, "example.invalid/timing", ready.start.Add(30*time.Second), 3)
	if err != nil || result.ReusedPartitions != 2 {
		t.Fatal("late non-consuming failure obscured a settled result", result, err)
	}
}

func TestCombinedTimingClipsOverlapsAndReportsOpenHandles(t *testing.T) {
	ready, sample := combinedTimingFixture()
	ready.observe(ready.start.Add(time.Second), sample)
	job := store.JobLifecycleReport{Schema: store.JobLifecycleSchema, JobID: "resolver_catalog_job:open", Kind: store.JobKind("resolver_catalog_job"),
		Target: "example.invalid/timing", Event: "started"}
	log := combinedTimingJobs(ready) + combinedTimingReports(ready, 0) + combinedTimingLog(ready.start.Add(10*time.Second), "job lifecycle: ", job)
	result, err := combinedAnalyzeTiming(strings.NewReader(log), ready, "example.invalid/timing", ready.start.Add(20*time.Second), 3)
	if err != nil || result.BusySeconds != 15 || result.UnattributedSeconds != 5 || result.UnfinishedHandles != 1 {
		t.Fatal(result, err)
	}
	spans := []combinedTimingSpan{{ready.start.Add(-time.Second), ready.start.Add(10 * time.Second)}, {ready.start.Add(5 * time.Second), ready.start.Add(20 * time.Second)}}
	if combinedSpanSeconds(spans) != 21 {
		t.Fatal("overlapping work was double-counted")
	}
}

func TestCombinedTimingTerminalReportClosesDeferredWait(t *testing.T) {
	ready, sample := combinedTimingFixture()
	ready.observe(ready.start.Add(time.Second), sample)
	chunk := generationscheduler.ChunkLifecycleReport{Schema: generationscheduler.ChunkLifecycleSchema, Identity: SHA256([]byte("state")),
		Generation: SHA256([]byte("catalog")), Stage: store.ServiceStateV3ReconcileStage, Event: "settled", Outcome: "deferred"}
	log := combinedTimingJobs(ready) + combinedTimingReports(ready, 0) + combinedTimingLog(ready.start.Add(16*time.Second), "generation chunk lifecycle: ", chunk)
	chunk.Outcome, chunk.DurationMS = "completed", 2000
	log += combinedTimingLog(ready.start.Add(20*time.Second), "generation chunk lifecycle: ", chunk)
	result, err := combinedAnalyzeTiming(strings.NewReader(log), ready, "example.invalid/timing", ready.start.Add(30*time.Second), 3)
	if err != nil || result.BusySeconds != 17 || result.ObservedWaitSeconds != 2 || result.UnattributedSeconds != 11 {
		t.Fatal(result, err)
	}
}

// Build tiny genuine candidate/plan/root controls to exercise the report's
// stopped-server reader independently of the retained large workloads.
func TestCombinedTimingSelectedControls(t *testing.T) {
	ready, sample := combinedTimingFixture()
	ready.observe(ready.start.Add(time.Second), sample)
	repository := "example.invalid/timing"
	repo := t.TempDir()
	authorFixtureGit(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "schema.proto"), []byte("syntax = \"proto3\";\nmessage A {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	authorFixtureGit(t, repo, "add", "schema.proto")
	authorFixtureGit(t, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "fixture")
	commit := strings.TrimSpace(authorFixtureGit(t, repo, "rev-parse", "HEAD"))
	policy := candidate.Policy{Domain: "proto-contract", Version: "1", Plane: candidate.PlaneRepository, EnumerationPolicy: "fixture-v1",
		Enumerate: func(path string) bool { return strings.HasSuffix(path, ".proto") }}
	identities, err := candidate.PolicyIdentities([]candidate.Policy{policy})
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	manifest, err := candidate.Build(t.Context(), candidate.Request{RepoDir: repo, OutputDir: directory, Repository: repository, Commit: commit, Policies: []candidate.Policy{policy}})
	if err != nil {
		t.Fatal(err)
	}
	publication, err := candidate.Open(directory, candidate.Expected{Repository: repository, Commit: commit, Policies: identities,
		PolicyDigest: manifest.PolicyDigest, GenerationDigest: manifest.GenerationDigest, ManifestDigest: manifest.Digest})
	if err != nil {
		t.Fatal(err)
	}
	sparseDir := t.TempDir()
	sparseRoot, err := candidate.BuildSparseRoot(t.Context(), sparseDir, publication, nil)
	if err != nil {
		t.Fatal(err)
	}
	sparse, err := candidate.OpenSparse(t.Context(), sparseDir, directory, manifest.State(), sparseRoot.Digest, nil)
	if err != nil {
		t.Fatal(err)
	}
	domain, err := sparse.OpenDomain(t.Context(), policy.Domain, policy.Version)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := extractionpublication.BuildReservedPlan(domain, candidate.DomainResultAuthority{SourceGenerationDigest: ready.SourceGeneration,
		ObservationGenerationDigest: ready.ObservationGeneration, ExtractorVersion: policy.Version, ExtractionPolicyDigest: manifest.PolicyDigest}, false)
	if err != nil {
		t.Fatal(err)
	}
	results := []candidate.PartitionResult{}
	for ordinal := range plan.Expected {
		result, err := candidate.BuildPartitionResult(plan, ordinal, candidate.PartitionResultSpec{Disposition: candidate.PartitionResultEmpty})
		if err != nil {
			t.Fatal(err)
		}
		results = append(results, result)
	}
	resultRoot, err := candidate.BuildDomainResultRoot(plan, results)
	if err != nil {
		t.Fatal(err)
	}
	generation, err := extractionpublication.GenerationDigest(repository, []string{plan.Digest})
	if err != nil {
		t.Fatal(err)
	}
	ready.ExtractionGeneration = generation
	root := t.TempDir()
	repoKey, domainKey := sha256.Sum256([]byte(repository)), sha256.Sum256([]byte(policy.Domain))
	controls := filepath.Join(root, hex.EncodeToString(repoKey[:]), strings.TrimPrefix(generation, "sha256:"))
	write := func(path string, value any) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(controls, "generation.json"), extractionpublication.Generation{Schema: extractionpublication.GenerationSchema, Repository: repository,
		Digest: generation, WorkItems: len(results), Domains: []extractionpublication.DomainDescriptor{{Domain: policy.Domain, Version: policy.Version,
			PlanDigest: plan.Digest, PlanName: "plan-000.json", RunID: "fixture-run", EndOrdinal: len(results)}}})
	write(filepath.Join(controls, "plan-000.json"), extractionpublication.DomainPlan{Schema: extractionpublication.DomainSchema, RunID: "fixture-run", Plan: plan})
	rootPath := filepath.Join(controls, hex.EncodeToString(domainKey[:]), "root.json")
	write(rootPath, resultRoot)
	for ordinal, result := range results {
		write(filepath.Join(filepath.Dir(rootPath), fmt.Sprintf("result-%05d.json", ordinal)), result)
	}
	if err := combinedValidateExtraction(root, repository, ready, len(results)); err != nil {
		t.Fatal(err)
	}
	alias := ready
	prior := SHA256([]byte("prior schedule"))
	alias.ExtractionGeneration = SHA256([]byte("phebs-extraction-recovery-schedule-v1\x00" + generation + "\x00" + prior))
	binding := struct {
		Schema     string `json:"schema"`
		Repository string `json:"repository"`
		Schedule   string `json:"schedule_generation"`
		Target     string `json:"target_generation"`
		Prior      string `json:"prior_schedule,omitempty"`
	}{extractionpublication.BindingSchema, repository, alias.ExtractionGeneration, generation, prior}
	write(filepath.Join(filepath.Dir(controls), "schedule-"+strings.TrimPrefix(alias.ExtractionGeneration, "sha256:")+".json"), binding)
	if err := combinedValidateExtraction(root, repository, alias, len(results)); err != nil {
		t.Fatal("recovery binding lost its exact target", err)
	}
	for _, mode := range []string{"source", "observation", "schedule", "count"} {
		t.Run(mode, func(t *testing.T) {
			changed, count := ready, len(results)
			switch mode {
			case "source":
				changed.SourceGeneration = SHA256([]byte("stale"))
			case "observation":
				changed.ObservationGeneration = SHA256([]byte("stale"))
			case "schedule":
				changed.ExtractionGeneration = SHA256([]byte("stale"))
			case "count":
				count++
			}
			if err := combinedValidateExtraction(root, repository, changed, count); err == nil {
				t.Fatal("mismatched authority admitted")
			}
		})
	}
	if err := os.Remove(rootPath); err != nil {
		t.Fatal(err)
	}
	if err := combinedValidateExtraction(root, repository, ready, len(results)); err == nil {
		t.Fatal("missing complete root admitted")
	}
}

func TestCombinedTimingControlBounds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "control")
	if err := os.WriteFile(path, bytes.Repeat([]byte{'x'}, 9), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := combinedReadControl(path, 8); err == nil {
		t.Fatal("oversized control admitted")
	}
	link := path + "-link"
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := combinedReadControl(link, 10); err == nil {
		t.Fatal("symlink control admitted")
	}
}

func TestCombinedScaleSearchTrace(t *testing.T) {
	var trace combinedSearchTrace
	for i := range 60 {
		trace.record(combinedSearchProbe{StartSeconds: float64(i), Outcome: "warming"})
	}
	trace.record(combinedSearchProbe{Outcome: "current"})
	if len(trace.Probes) != 32 || trace.Omitted != 29 || trace.Probes[30].StartSeconds != 30 || trace.Probes[31].Outcome != "current" {
		t.Fatal("unbounded or missing samples")
	}
}
