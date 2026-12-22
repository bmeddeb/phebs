package t421

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bmeddeb/phebs/internal/extractionpublication"
	"github.com/bmeddeb/phebs/internal/generationscheduler"
	"github.com/bmeddeb/phebs/internal/store"
)

const (
	combinedTimingLogBytes  = 128 << 20
	combinedTimingLineBytes = 64 << 10
	combinedTimingEvents    = 100_000
)

type combinedReadinessSample struct {
	IndexedCommit, CatalogCommit, CatalogVersion           string
	Source, ObservationSource, Observation, Extraction     string
	IndexedReady, SearchReady, EvidenceReady, CatalogReady bool
}

// Only the opt-in v3 modes retain probe timings. Never store response text.
type combinedSearchProbe struct {
	StartSeconds    float64 `json:"start_seconds"`
	DurationSeconds float64 `json:"duration_seconds"`
	HTTPStatus      int     `json:"http_status"`
	Outcome         string  `json:"outcome"`
}

type combinedSearchTrace struct {
	IndexDoneSeconds float64               `json:"index_done_seconds,omitempty"`
	IndexedSeconds   float64               `json:"indexed_status_seconds"`
	ControlsSeconds  float64               `json:"matching_controls_seconds,omitempty"`
	Probes           []combinedSearchProbe `json:"probes"`
	Omitted          int                   `json:"omitted"`
}

func (trace *combinedSearchTrace) record(p combinedSearchProbe) {
	const limit = 32
	if len(trace.Probes) < limit {
		trace.Probes = append(trace.Probes, p)
		return
	}
	// Retain the first attempts plus the latest (including eventual success).
	trace.Probes[limit-1] = p
	trace.Omitted++
}

type combinedReadiness struct {
	SearchTrace           *combinedSearchTrace `json:"search_trace,omitempty"`
	SearchSeconds         *float64             `json:"search_ready_seconds"`
	EvidenceSeconds       *float64             `json:"evidence_settled_seconds"`
	CatalogSeconds        *float64             `json:"catalog_ready_seconds"`
	ExtractionGeneration  string               `json:"extraction_generation"`
	ObservationGeneration string               `json:"observation_generation"`
	SourceGeneration      string               `json:"source_generation"`
	start                 time.Time
	commit, version       string
}

func (ready *combinedReadiness) observe(at time.Time, sample combinedReadinessSample) {
	if at.Before(ready.start) {
		return
	}
	seconds := at.Sub(ready.start).Seconds()
	indexed := sample.IndexedReady && sample.IndexedCommit == ready.commit
	if indexed && sample.SearchReady && ready.SearchSeconds == nil {
		ready.SearchSeconds = &seconds
	}
	if indexed && sample.EvidenceReady && combinedTimingDigest(sample.Source) &&
		sample.Source == sample.ObservationSource && combinedTimingDigest(sample.Observation) && combinedTimingDigest(sample.Extraction) {
		if ready.ExtractionGeneration != sample.Extraction || ready.ObservationGeneration != sample.Observation || ready.SourceGeneration != sample.Source {
			ready.EvidenceSeconds = nil
		}
		if ready.EvidenceSeconds == nil {
			ready.EvidenceSeconds = &seconds
		}
		ready.ExtractionGeneration, ready.ObservationGeneration, ready.SourceGeneration = sample.Extraction, sample.Observation, sample.Source
	}
	if indexed && sample.CatalogReady && sample.CatalogCommit == ready.commit && sample.CatalogVersion == ready.version && ready.CatalogSeconds == nil {
		ready.CatalogSeconds = &seconds
	}
}

type combinedStageTiming struct {
	Stage               string  `json:"stage"`
	BusySeconds         float64 `json:"busy_seconds"`
	DeferredWaitSeconds float64 `json:"deferred_wait_seconds"`
}

type combinedEpochTiming struct {
	Schema               string                `json:"schema"`
	Readiness            combinedReadiness     `json:"readiness"`
	ElapsedSeconds       float64               `json:"elapsed_seconds"`
	BusySeconds          float64               `json:"observed_busy_seconds"`
	ObservedWaitSeconds  float64               `json:"observed_wait_seconds"`
	UnattributedSeconds  float64               `json:"unattributed_seconds"`
	Stages               []combinedStageTiming `json:"stages"`
	ReusedPartitions     int                   `json:"reused_partitions"`
	ReportedPartitions   int                   `json:"reported_partitions"`
	TerminalPartitions   int                   `json:"terminal_partitions"`
	IndexHandleSeconds   float64               `json:"index_handle_seconds"`
	UnfinishedHandles    int                   `json:"unfinished_handles"`
	PartitionAttempts    int                   `json:"partition_attempts"`
	SourceAcquireSeconds float64               `json:"source_acquire_handle_seconds"`
	ExecutorSeconds      float64               `json:"executor_handle_seconds"`
	ResultSeconds        float64               `json:"result_handle_seconds"`
	AssemblySeconds      float64               `json:"assembly_handle_seconds"`
	// Ordinary log timestamps have whole-second resolution. These wall unions
	// are diagnostic estimates. Durations are clipped to the measured window.
	TimestampResolutionSeconds int `json:"timestamp_resolution_seconds"`
}

type combinedTimingSpan struct{ start, end time.Time }
type combinedTimingHandle struct {
	stage string
	start time.Time
}
type combinedTimingTrace struct {
	start, end                                 time.Time
	busy, waits                                map[string][]combinedTimingSpan
	open, deferred                             map[string]combinedTimingHandle
	partitions                                 map[string]extractionpublication.PartitionTimingReport
	generation, repository                     string
	indexDone                                  time.Time
	indexMS                                    int64
	jobs, events                               int
	sourceMS, executorMS, resultMS, assemblyMS int64
	partitionAttempts                          int
}

func combinedTimingDigest(value string) bool {
	if len(value) != 71 || !strings.HasPrefix(value, "sha256:") {
		return false
	}
	_, err := hex.DecodeString(value[7:])
	return err == nil
}

// Parse only this epoch's log. Identity/generation matching prevents a stale
// attempt or another repository's jobs from becoming current reuse evidence.
func combinedAnalyzeTiming(reader io.Reader, ready combinedReadiness, repository string, end time.Time, expected int) (combinedEpochTiming, error) {
	result := combinedEpochTiming{Schema: "phebs-epoch-timing-v1", Readiness: ready, ReusedPartitions: -1,
		ElapsedSeconds: end.Sub(ready.start).Seconds(), TimestampResolutionSeconds: 1}
	if ready.SearchSeconds == nil || ready.EvidenceSeconds == nil || ready.CatalogSeconds == nil ||
		!combinedTimingDigest(ready.ExtractionGeneration) || expected <= 0 || !end.After(ready.start) {
		return result, errors.New("epoch timing lacks exact readiness")
	}
	trace := combinedTimingTrace{start: ready.start, end: end, repository: repository, generation: ready.ExtractionGeneration,
		busy: map[string][]combinedTimingSpan{}, waits: map[string][]combinedTimingSpan{}, open: map[string]combinedTimingHandle{},
		deferred: map[string]combinedTimingHandle{}, partitions: map[string]extractionpublication.PartitionTimingReport{}}
	limited := &io.LimitedReader{R: reader, N: combinedTimingLogBytes + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 4096), combinedTimingLineBytes)
	scanner.Split(combinedTimingLine)
	for scanner.Scan() {
		if err := trace.line(scanner.Text()); err != nil {
			return result, err
		}
	}
	if scanner.Err() != nil || limited.N == 0 {
		return result, errors.New("epoch timing log is incomplete or exceeds its bound")
	}
	for _, handle := range trace.open {
		if !handle.start.Before(end) {
			continue
		}
		result.UnfinishedHandles++
	}
	for _, wait := range trace.deferred {
		trace.add(trace.waits, wait.stage, wait.start, end)
	}
	all := []combinedTimingSpan{}
	stages := map[string]bool{}
	for stage, spans := range trace.busy {
		stages[stage] = true
		all = append(all, spans...)
	}
	for stage := range trace.waits {
		stages[stage] = true
	}
	for stage := range stages {
		result.Stages = append(result.Stages, combinedStageTiming{Stage: stage, BusySeconds: combinedSpanSeconds(trace.busy[stage]),
			DeferredWaitSeconds: combinedSpanSeconds(trace.waits[stage])})
	}
	sort.Slice(result.Stages, func(i, j int) bool { return result.Stages[i].Stage < result.Stages[j].Stage })
	result.BusySeconds = combinedSpanSeconds(all)
	for _, spans := range trace.waits {
		all = append(all, spans...)
	}
	result.ObservedWaitSeconds = max(0, combinedSpanSeconds(all)-result.BusySeconds)
	result.UnattributedSeconds = max(0, result.ElapsedSeconds-result.BusySeconds-result.ObservedWaitSeconds)
	if ready.SearchTrace != nil && !trace.indexDone.IsZero() {
		ready.SearchTrace.IndexDoneSeconds = trace.indexDone.Sub(ready.start).Seconds()
	}
	result.IndexHandleSeconds = float64(trace.indexMS) / 1000
	result.PartitionAttempts = trace.partitionAttempts
	result.SourceAcquireSeconds, result.ExecutorSeconds = float64(trace.sourceMS)/1000, float64(trace.executorMS)/1000
	result.ResultSeconds, result.AssemblySeconds = float64(trace.resultMS)/1000, float64(trace.assemblyMS)/1000
	reused := 0
	for _, report := range trace.partitions {
		if report.Outcome == "failed" {
			continue
		}
		result.ReportedPartitions++
		if report.Outcome == "terminal_refusal" {
			result.TerminalPartitions++
		}
		if report.Outcome == "completed" && report.Reused {
			reused++
		}
	}
	if result.ReportedPartitions != expected || trace.jobs == 0 {
		return result, errors.New("epoch timing lacks complete current-generation reports")
	}
	result.ReusedPartitions = reused
	return result, nil
}

func (trace *combinedTimingTrace) line(line string) error {
	for _, marker := range []string{"job lifecycle: ", "generation chunk lifecycle: ", "extraction partition timing: "} {
		prefix, payload, found := strings.Cut(line, marker)
		if !found {
			continue
		}
		trace.events++
		if trace.events > combinedTimingEvents {
			return errors.New("epoch timing event bound exceeded")
		}
		at, err := time.ParseInLocation("2006/01/02 15:04:05", strings.TrimSpace(prefix), time.UTC)
		if err != nil {
			return fmt.Errorf("epoch timing timestamp: %w", err)
		}
		switch marker {
		case "job lifecycle: ":
			return trace.job(at, []byte(payload))
		case "generation chunk lifecycle: ":
			return trace.chunk(at, []byte(payload))
		default:
			var report extractionpublication.PartitionTimingReport
			if json.Unmarshal([]byte(payload), &report) != nil || extractionpublication.ValidatePartitionTimingReport(report) != nil || report.TotalMS > int64((24*time.Hour)/time.Millisecond) ||
				report.SourceAcquireMS > report.TotalMS || report.ExecutorMS > report.TotalMS || report.ResultMS > report.TotalMS || report.AssemblyMS > report.TotalMS {
				return errors.New("invalid extraction timing report")
			}
			if report.Generation == trace.generation && !at.Before(trace.start.Truncate(time.Second)) && at.Before(trace.end.Add(time.Second)) {
				trace.partitionAttempts++
				trace.sourceMS += report.SourceAcquireMS
				trace.executorMS += report.ExecutorMS
				trace.resultMS += report.ResultMS
				trace.assemblyMS += report.AssemblyMS
				prior, present := trace.partitions[report.Identity]
				// A non-consuming deferral can log after a successful same-attempt
				// retry. Keep the settled result at that attempt ordinal.
				if !present || report.Attempt > prior.Attempt || report.Attempt == prior.Attempt &&
					(prior.Outcome == "failed" || report.Outcome != "failed") {
					trace.partitions[report.Identity] = report
				}
			}
			return nil
		}
	}
	return nil
}

func combinedTimingLine(data []byte, atEOF bool) (int, []byte, error) {
	if end := bytes.IndexByte(data, '\n'); end >= 0 {
		return end + 1, data[:end], nil
	}
	if atEOF && len(data) > 0 {
		return 0, nil, io.ErrUnexpectedEOF
	}
	return 0, nil, nil
}

func combinedPartitionReports(reader io.Reader, generation string) (map[string]extractionpublication.PartitionTimingReport, error) {
	trace := combinedTimingTrace{start: time.Unix(0, 0), end: time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC), generation: generation,
		partitions: map[string]extractionpublication.PartitionTimingReport{}}
	limited := &io.LimitedReader{R: reader, N: combinedTimingLogBytes + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 4096), combinedTimingLineBytes)
	scanner.Split(combinedTimingLine)
	for scanner.Scan() {
		if !strings.Contains(scanner.Text(), "extraction partition timing: ") {
			continue
		}
		if err := trace.line(scanner.Text()); err != nil {
			return nil, err
		}
	}
	if scanner.Err() != nil || limited.N == 0 {
		return nil, errors.New("incomplete partition timing log")
	}
	return trace.partitions, nil
}

func (trace *combinedTimingTrace) job(at time.Time, raw []byte) error {
	var report store.JobLifecycleReport
	if json.Unmarshal(raw, &report) != nil || report.Schema != store.JobLifecycleSchema || report.JobID == "" || report.Kind == "" || len(report.JobID) > 256 || len(report.Kind) > 128 ||
		report.Attempt < 0 || report.HandleMS < 0 || report.HandleMS > int64((24*time.Hour)/time.Millisecond) {
		return errors.New("invalid job timing report")
	}
	selectedSync := report.Kind == store.JobKind("connection_sync_job") && report.Target == "t422-local"
	if report.Target != trace.repository && !selectedSync {
		return nil
	}
	if !at.Before(trace.start.Truncate(time.Second)) && at.Before(trace.end.Add(time.Second)) {
		trace.jobs++
	}
	key := fmt.Sprintf("job/%s/%d", report.JobID, report.Attempt)
	waitKey := "job/" + report.JobID
	stage := string(report.Kind)
	if report.Event == "claimed" {
		return nil
	}
	if report.Event == "started" {
		if wait, present := trace.deferred[waitKey]; present {
			trace.add(trace.waits, wait.stage, wait.start, at)
			delete(trace.deferred, waitKey)
		}
		trace.open[key] = combinedTimingHandle{stage, at}
		return nil
	}
	if report.Event != "done" && report.Event != "released" && report.Event != "failed" && report.Event != "deferred" &&
		report.Event != "yielded" && report.Event != "requeued" {
		return errors.New("invalid job timing event")
	}
	if wait, present := trace.deferred[waitKey]; present {
		trace.add(trace.waits, wait.stage, wait.start, at.Add(-time.Duration(report.HandleMS)*time.Millisecond))
		delete(trace.deferred, waitKey)
	}
	trace.add(trace.busy, stage, at.Add(-time.Duration(report.HandleMS)*time.Millisecond), at)
	delete(trace.open, key)
	if report.Event == "deferred" || report.Event == "requeued" || report.Event == "yielded" {
		trace.deferred[waitKey] = combinedTimingHandle{stage, at}
	}
	if report.Kind == store.JobKind("indexing_job") && report.Event == "done" && report.Outcome == "success" {
		start, end := maxTime(at.Add(-time.Duration(report.HandleMS)*time.Millisecond), trace.start), minTime(at, trace.end)
		if end.After(start) {
			trace.indexMS += end.Sub(start).Milliseconds()
			trace.indexDone = at
		}
	}
	return nil
}

func (trace *combinedTimingTrace) chunk(at time.Time, raw []byte) error {
	var report generationscheduler.ChunkLifecycleReport
	if json.Unmarshal(raw, &report) != nil || report.Schema != generationscheduler.ChunkLifecycleSchema ||
		!combinedTimingDigest(report.Identity) || !combinedTimingDigest(report.Generation) || report.Stage == "" || len(report.Stage) > 128 ||
		report.Attempt < 0 || report.DurationMS < 0 || report.DurationMS > int64((24*time.Hour)/time.Millisecond) {
		return errors.New("invalid chunk timing report")
	}
	if report.Stage == extractionpublication.ScheduleStage && report.Generation != trace.generation {
		return nil
	}
	key := "chunk/" + report.Identity
	if report.Event == "started" {
		if prior, present := trace.deferred[key]; present {
			trace.add(trace.waits, prior.stage, prior.start, at)
			delete(trace.deferred, key)
		}
		trace.open[key] = combinedTimingHandle{report.Stage, at}
		return nil
	}
	if report.Event != "settled" {
		return errors.New("invalid chunk timing event")
	}
	if wait, present := trace.deferred[key]; present {
		trace.add(trace.waits, wait.stage, wait.start, at.Add(-time.Duration(report.DurationMS)*time.Millisecond))
		delete(trace.deferred, key)
	}
	trace.add(trace.busy, report.Stage, at.Add(-time.Duration(report.DurationMS)*time.Millisecond), at)
	delete(trace.open, key)
	if report.Outcome == "deferred" {
		trace.deferred[key] = combinedTimingHandle{report.Stage, at}
	}
	return nil
}

func (trace *combinedTimingTrace) add(target map[string][]combinedTimingSpan, stage string, start, end time.Time) {
	start, end = maxTime(start, trace.start), minTime(end, trace.end)
	if end.After(start) {
		target[stage] = append(target[stage], combinedTimingSpan{start, end})
	}
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func combinedSpanSeconds(spans []combinedTimingSpan) float64 {
	sort.Slice(spans, func(i, j int) bool { return spans[i].start.Before(spans[j].start) })
	var total time.Duration
	var end time.Time
	for _, span := range spans {
		start := maxTime(span.start, end)
		if span.end.After(start) {
			total += span.end.Sub(start)
			end = span.end
		}
	}
	return total.Seconds()
}

func combinedReadControl(path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errors.New("invalid epoch timing control")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(raw)) > limit {
		return nil, errors.Join(err, errors.New("epoch timing control exceeds bound"))
	}
	return raw, nil
}

// Re-open the selected bounded controls after server join using the production
// readers. No source member or historical-generation inventory is traversed.
func combinedValidateExtraction(root, repository string, ready combinedReadiness, expected int) error {
	runtime := &extractionpublication.Runtime{Root: root}
	authority, err := runtime.SchedulePlanningAuthority(repository, ready.ExtractionGeneration)
	if err != nil {
		return err
	}
	if authority.SourceGenerationDigest != ready.SourceGeneration || authority.ObservationGenerationDigest != ready.ObservationGeneration {
		return errors.New("epoch timing source/observation authority mismatch")
	}
	key := sha256.Sum256([]byte(repository))
	directory := filepath.Join(root, hex.EncodeToString(key[:]))
	target := ready.ExtractionGeneration
	raw, err := combinedReadControl(filepath.Join(directory, "schedule-"+strings.TrimPrefix(target, "sha256:")+".json"), extractionpublication.MaxPointerBytes)
	if err == nil {
		var binding struct {
			Target string `json:"target_generation"`
		}
		if json.Unmarshal(raw, &binding) != nil || !combinedTimingDigest(binding.Target) {
			return errors.New("epoch timing schedule mismatch")
		}
		target = binding.Target
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	status, err := runtime.Status(context.Background(), repository, target)
	if err != nil {
		return err
	}
	count := 0
	for _, domain := range status.Domains {
		if domain.Settled != domain.Expected || domain.RootDigest == "" {
			return errors.New("epoch timing incomplete selected generation")
		}
		count += domain.Expected
	}
	if count != expected {
		return errors.New("epoch timing partition inventory mismatch")
	}
	return nil
}
