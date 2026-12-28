//go:build linux && phebs_combined_scale_native

package t421

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/extractionpublication"
	"github.com/bmeddeb/phebs/internal/repositoryindex"
	"github.com/bmeddeb/phebs/internal/search"
	phebssync "github.com/bmeddeb/phebs/internal/sync"
	"golang.org/x/sys/unix"
)

// PHEBS-60: the first combined-scale run of the two-million-owner ×
// 10,000-service program, accepted under the 2026-11-08 rule (this tagged
// native test plus the three gates on the exact head; no ceremony).
//
// One unprivileged process:
//   - streams the frozen T42.1 V4 plan's physical revisions A, B and A-return
//     (2,031,604 regular files; B changes one unowned structural leaf) into a
//     new bare repository through git fast-import, and requires every commit
//     to equal the plan's expected identity;
//   - writes the plan's three 10,000-service catalogs (B renames one service);
//   - runs the operator-supplied release runtime with the plan's frozen
//     ordinary configuration for epochs a, b and a-return, restarting between
//     epochs on one data root by default. Continuous mode keeps the initial
//     server and uses a watched HEAD with a commit-bound catalog projection;
//   - waits for convergence only through product endpoints (repo-status,
//     observation-progress, extraction-progress, services) and samples the
//     server process tree's RSS, host MemAvailable and data-root bytes.
//
// Hard assertions: every epoch converges at its exact commit and catalog
// version with 10,000 catalog services; the renamed service shows its b
// display name in epoch b and its original name in a-return; and at most one
// service row changes in each delta epoch. Wall, RSS, memory and disk figures
// are measured and reported, not thresholds.

const (
	combinedScaleRequestEnv  = "PHEBS60_COMBINED_SCALE_REQUEST"
	combinedScaleServices    = 10_000
	combinedScaleColdWait    = 8 * time.Hour
	combinedScaleDeltaWait   = 3 * time.Hour
	combinedScaleHealthWait  = 5 * time.Minute
	combinedScalePoll        = 5 * time.Second
	combinedScaleReport      = time.Minute
	combinedScaleSample      = 2 * time.Second
	combinedScaleHTTPLimit   = 4 << 20
	combinedScaleServicePage = 100
	combinedScaleLogTail     = 60
)

// combinedScaleRequest is trusted operator input. Work must not exist yet.
type combinedScaleRequest struct {
	Runtime string `json:"runtime"`
	Surreal string `json:"surreal"`
	Git     string `json:"git"`
	Work    string `json:"work"`
	Result  string `json:"result"`
	// PackageDefault "off" keeps the runtime to the plan's frozen extraction
	// domains; empty runs the release's default-on package selection.
	PackageDefault string `json:"package_default,omitempty"`
	// Empty preserves the v2 restart protocol. Both v3 modes trace search.
	Mode string `json:"mode,omitempty"`
}

type combinedScaleEpochResult struct {
	Epoch                int     `json:"epoch"`
	LogicalRevision      string  `json:"logical_revision"`
	Commit               string  `json:"commit"`
	ImportSeconds        float64 `json:"import_seconds"`
	ConvergeSeconds      float64 `json:"converge_seconds"`
	PeakTreeRSSBytes     uint64  `json:"peak_tree_rss_bytes"`
	PeakServerRSSBytes   uint64  `json:"peak_server_rss_bytes"`
	MinMemAvailableBytes uint64  `json:"min_mem_available_bytes"`
	DataRootBytes        uint64  `json:"data_root_bytes"`
	CatalogServiceCount  int     `json:"catalog_service_count"`
	LiveServiceCount     int     `json:"live_service_count"`
	CurrentCount         int     `json:"current_count"`
	StateControlRevision uint64  `json:"state_control_revision"`
	ChangedServices      int     `json:"changed_services"`
	// ChangedAtMoved counts service rows whose changed_at differs from the
	// prior epoch's converged inventory (PHEBS-62); -1 for the cold epoch.
	ChangedAtMoved        int    `json:"changed_at_moved"`
	RenamedDisplayName    string `json:"renamed_display_name"`
	ObservationRecords    int    `json:"observation_records"`
	ObservationPartitions int    `json:"observation_partitions"`
	ObservationAttempts   int    `json:"observation_materialized"`
	ExtractionPartitions  int    `json:"extraction_partitions"`
	ExtractionAttempts    int    `json:"extraction_materialized"`
	ExtractionDomains     int    `json:"extraction_domains"`
	// ExtractionRefused counts settled partitions whose only failure is a
	// field-reference pack refusing a corpus without a SCIP producer.
	ExtractionRefused int `json:"extraction_refused_field_reference"`
	// PHEBS-73 counts reuse from complete current-generation executor reports.
	// -1 means attribution is unavailable. V2 convergence includes startup.
	IndexSeconds         float64              `json:"index_seconds"`
	ReusedPartitions     int                  `json:"reused_partitions"`
	StartupHealthSeconds float64              `json:"startup_health_seconds"`
	Timing               *combinedEpochTiming `json:"timing,omitempty"`
}

type combinedScaleResult struct {
	Mode           string                     `json:"mode,omitempty"`
	Schema         string                     `json:"schema"`
	Runtime        string                     `json:"runtime_version"`
	RuntimeCommit  string                     `json:"runtime_commit"`
	PlanSchema     string                     `json:"plan_schema"`
	PackageDefault string                     `json:"package_default"`
	RegularFiles   uint64                     `json:"regular_files"`
	Services       int                        `json:"services"`
	HostMemBytes   uint64                     `json:"host_mem_total_bytes"`
	HostCPUs       int                        `json:"host_cpus"`
	Epochs         []combinedScaleEpochResult `json:"epochs"`
	Failure        string                     `json:"failure,omitempty"`
	ElapsedSeconds float64                    `json:"elapsed_seconds"`
}

type combinedScaleRun struct {
	t          *testing.T
	request    combinedScaleRequest
	plan       Plan
	source     *corpusAuthorSource
	bare       string
	repository string
	listen     string
	apiKey     string
	dataRoot   string
	home, tmp  string
	catalogs   map[string]string
	renamedKey string
	renamedA   string
	// changedAt is the prior converged epoch's changed_at per service key.
	changedAt map[string]time.Time
	env       []string
	client    *http.Client
	result    combinedScaleResult
	server    *combinedScaleServer
	full      *fullControl
}

func TestLinuxCombinedScaleRequiredNative(t *testing.T) {
	started := time.Now()
	requestPath := os.Getenv(combinedScaleRequestEnv)
	if requestPath == "" {
		t.Fatal(combinedScaleRequestEnv + " is required; no skip")
	}
	raw, err := os.ReadFile(requestPath)
	if err != nil {
		t.Fatal(err)
	}
	var request combinedScaleRequest
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil || !validCombinedScaleRequest(request) {
		t.Fatal("invalid combined-scale request")
	}
	if os.Getuid() == 0 {
		t.Fatal("run unprivileged")
	}
	run := &combinedScaleRun{t: t, request: request, catalogs: map[string]string{}}
	run.result.Schema = "phebs60-combined-scale-v2"
	if request.Mode != "" {
		run.result.Mode, run.result.Schema = request.Mode, "phebs60-combined-scale-v3"
	}
	defer func() {
		run.result.ElapsedSeconds = time.Since(started).Seconds()
		encoded, err := json.MarshalIndent(run.result, "", "  ")
		if err == nil {
			err = os.WriteFile(request.Result, append(encoded, '\n'), 0o600)
		}
		if err != nil {
			t.Errorf("write result: %v", err)
		}
		t.Logf("PHEBS60 result %s", encoded)
	}()
	run.full, err = newFullControl(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := run.execute(context.Background()); err != nil {
		run.result.Failure = err.Error()
		t.Fatal(err)
	}
}

func validCombinedScaleRequest(request combinedScaleRequest) bool {
	for _, path := range []string{request.Runtime, request.Surreal, request.Git, request.Work, request.Result} {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
			return false
		}
	}
	return (request.Mode == "" || request.Mode == "continuous" || request.Mode == "restart") &&
		(request.PackageDefault == "" || request.PackageDefault == "off") &&
		!inputTreePathsOverlap(request.Work, request.Runtime)
}

func combinedScaleLogf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "PHEBS60 %s "+format+"\n", append([]any{time.Now().UTC().Format(time.RFC3339)}, args...)...)
}

func (run *combinedScaleRun) execute(ctx context.Context) error {
	request := run.request
	if _, err := os.Lstat(request.Work); !errors.Is(err, fs.ErrNotExist) {
		return errors.New("work directory must not exist yet")
	}
	if err := os.MkdirAll(request.Work, 0o700); err != nil {
		return err
	}
	run.bare = filepath.Join(request.Work, "source.git")
	run.dataRoot = filepath.Join(request.Work, "data")
	run.home = filepath.Join(request.Work, "home")
	run.tmp = filepath.Join(request.Work, "tmp")
	for _, dir := range []string{run.home, run.tmp, filepath.Join(request.Work, "catalogs")} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
	}
	if err := run.readRuntime(); err != nil {
		return err
	}
	planBytes, err := os.ReadFile("plan-v4.json")
	if err != nil {
		return err
	}
	run.plan, err = DecodePlan(planBytes)
	if err != nil || run.plan.Schema != PlanV4Schema {
		return fmt.Errorf("decode frozen V4 plan: %v", err)
	}
	run.result.PlanSchema = run.plan.Schema
	run.result.PackageDefault = request.PackageDefault
	run.result.RegularFiles = run.plan.Profile.Physical.CombinedRegularFiles
	run.result.Services = combinedScaleServices
	run.result.HostCPUs = runtimeCPUs()
	run.result.HostMemBytes, _ = combinedScaleMeminfo("MemTotal:")
	run.source, err = newCorpusAuthorSource(ctx, run.plan)
	if err != nil {
		return fmt.Errorf("corpus source: %w", err)
	}
	if err := run.writeCatalogs(ctx); err != nil {
		return err
	}
	if err := run.git(ctx, nil, "init", "--bare", "--quiet", "--initial-branch=main", run.bare); err != nil {
		return err
	}
	run.repository, err = phebssync.RepoName(run.bare)
	if err != nil {
		return err
	}
	if err := run.reserveListen(); err != nil {
		return err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	run.apiKey = hex.EncodeToString(key)
	run.env = []string{"PATH=/usr/bin:/bin", "LANG=C", "TZ=UTC", "HOME=" + run.home, "TMPDIR=" + run.tmp, "GIT_CONFIG_NOSYSTEM=1",
		"PHEBS_ZOEKT_GIT_INDEX=" + filepath.Join(request.Runtime, "bin", "zoekt-git-index"),
		"PHEBS_FOCUSED_INDEX=" + filepath.Join(request.Runtime, "bin", "phebs-focused-index"),
		"PHEBS_BUF=" + filepath.Join(request.Runtime, "bin", "buf"),
		"PHEBS_SURREAL=" + request.Surreal}
	if run.full != nil && run.full.ctags != "" {
		run.env[0] = "PATH=" + run.full.ctags + ":/usr/bin:/bin"
	}
	run.client = &http.Client{Timeout: 60 * time.Second}
	defer func() {
		if run.server != nil {
			_ = run.server.stop()
		}
	}()
	for index, logical := range []string{"a", "b", "a-return"} {
		if err := run.epoch(ctx, index, logical); err != nil {
			return fmt.Errorf("epoch %d (%s): %w", index+1, logical, err)
		}
	}
	return nil
}

func runtimeCPUs() int {
	var set unix.CPUSet
	if unix.SchedGetaffinity(0, &set) != nil {
		return 0
	}
	return set.Count()
}

func (run *combinedScaleRun) readRuntime() error {
	raw, err := os.ReadFile(filepath.Join(run.request.Runtime, "release-manifest.json"))
	if err != nil {
		return err
	}
	var manifest struct {
		Version string `json:"version"`
		Commit  string `json:"commit"`
	}
	if json.Unmarshal(raw, &manifest) != nil || manifest.Version == "" || len(manifest.Commit) != 40 {
		return errors.New("runtime release manifest")
	}
	run.result.Runtime, run.result.RuntimeCommit = manifest.Version, manifest.Commit
	return nil
}

func (run *combinedScaleRun) writeCatalogs(ctx context.Context) error {
	inputs, err := epochCatalogInputs(ctx, run.plan)
	if err != nil || len(inputs) != 3 {
		return fmt.Errorf("catalog inputs: %v", err)
	}
	for index, input := range inputs {
		revision := strings.TrimPrefix(input.name, "catalog-")
		path := filepath.Join(run.request.Work, "catalogs", input.name+".json")
		if err := os.WriteFile(path, input.raw, 0o600); err != nil {
			return err
		}
		run.catalogs[revision] = path
		if index == 0 {
			var catalog struct {
				Services []struct {
					Key         string `json:"key"`
					DisplayName string `json:"display_name"`
				} `json:"services"`
			}
			if json.Unmarshal(input.raw, &catalog) != nil || len(catalog.Services) != combinedScaleServices {
				return errors.New("catalog a service count")
			}
			renamed := catalog.Services[len(catalog.Services)/2]
			run.renamedKey, run.renamedA = renamed.Key, renamed.DisplayName
		}
	}
	return nil
}

func (run *combinedScaleRun) reserveListen() error {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	run.listen = listener.Addr().String()
	return listener.Close()
}

func (run *combinedScaleRun) git(ctx context.Context, stdin io.Reader, args ...string) error {
	command := exec.CommandContext(ctx, run.request.Git, args...)
	command.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "HOME=" + run.home, "GIT_CONFIG_NOSYSTEM=1"}
	command.Stdin = stdin
	output, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git %s: %w: %s", args[0], err, bytes.TrimSpace(output))
	}
	return nil
}

// importRevision streams one frozen revision into the bare repository and
// requires the resulting branch head to equal the plan's expected commit.
func (run *combinedScaleRun) importRevision(ctx context.Context, index int) (string, error) {
	parent := ""
	if index > 0 {
		parent = run.plan.Revisions.Physical[index-1].ExpectedCommit
	}
	reader, writer := io.Pipe()
	streamErr := make(chan error, 1)
	go func() {
		buffered := bufio.NewWriterSize(writer, 1<<20)
		err := run.source.writeRevision(ctx, buffered, index, parent)
		if err == nil {
			err = buffered.Flush()
		}
		_ = writer.CloseWithError(err)
		streamErr <- err
	}()
	importErr := run.git(ctx, reader, "-C", run.bare, "fast-import", "--quiet", "--done")
	_ = reader.Close()
	if err := errors.Join(<-streamErr, importErr); err != nil {
		return "", err
	}
	command := exec.CommandContext(ctx, run.request.Git, "-C", run.bare, "rev-parse", "refs/heads/main")
	command.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "HOME=" + run.home, "GIT_CONFIG_NOSYSTEM=1"}
	output, err := command.Output()
	head := strings.TrimSpace(string(output))
	if err != nil || head != run.plan.Revisions.Physical[index].ExpectedCommit {
		return "", fmt.Errorf("revision %d head %q, want plan commit %s: %v", index, head, run.plan.Revisions.Physical[index].ExpectedCommit, err)
	}
	return head, nil
}

func (run *combinedScaleRun) epoch(ctx context.Context, index int, logical string) error {
	result := combinedScaleEpochResult{Epoch: index + 1, LogicalRevision: logical, ReusedPartitions: -1}
	defer func() { run.result.Epochs = append(run.result.Epochs, result) }()
	// Install the complete projection before fast-import can move the watched
	// ref. Charge the entire live import (including the watcher race) to the
	// delta. The first epoch and all restart runs still start at launch.
	live := run.request.Mode == "continuous"
	if live {
		if err := run.installCatalog(logical, run.plan.Revisions.Physical[index].ExpectedCommit); err != nil {
			return err
		}
	}
	if live && index > 0 {
		if err := run.server.nextEpoch(); err != nil {
			return err
		}
	}
	record := run.fullEpoch(index, logical)
	importStarted := time.Now()
	if err := record.publish("import", importStarted, time.Time{}); err != nil {
		return err
	}
	if live && index > 0 {
		if err := record.monitor(ctx, run, importStarted); err != nil {
			return err
		}
		defer record.stop()
	}
	commit, err := run.importRevision(ctx, index)
	if err != nil {
		return err
	}
	result.Commit = commit
	result.ImportSeconds = time.Since(importStarted).Seconds()
	combinedScaleLogf("epoch %d imported %s in %.0fs", index+1, commit, result.ImportSeconds)

	convergeStarted := importStarted
	if !live || index == 0 {
		configPath, err := run.epochConfig(index, logical)
		if err != nil {
			return err
		}
		convergeStarted = time.Now()
		if err := record.publish("launch", importStarted, convergeStarted); err != nil {
			return err
		}
		if err := record.monitor(ctx, run, convergeStarted); err != nil {
			return err
		}
		defer record.stop()
		run.server, err = run.start(ctx, configPath, filepath.Join(run.request.Work, fmt.Sprintf("server-%d.log", index+1)))
		result.StartupHealthSeconds = time.Since(convergeStarted).Seconds()
		if err != nil {
			return err
		}
	} else if err := record.publish("launch", importStarted, convergeStarted); err != nil {
		return err
	}
	server := run.server
	version := map[string]string{"a": combinedAuthorityA, "b": combinedAuthorityB, "a-return": combinedAuthorityAReturn}[logical]
	if live {
		version = commit
	}

	wait := combinedScaleDeltaWait
	if index == 0 {
		wait = combinedScaleColdWait
	}
	ready := combinedReadiness{start: convergeStarted, commit: commit, version: version}
	if run.request.Mode != "" {
		ready.SearchTrace = &combinedSearchTrace{}
	}
	summary, err := run.converge(ctx, server, commit, version, wait, &ready)
	convergedAt := time.Now()
	result.ConvergeSeconds = convergedAt.Sub(convergeStarted).Seconds()
	result.PeakTreeRSSBytes, result.PeakServerRSSBytes, result.MinMemAvailableBytes = server.sampler.peaks()
	if err != nil {
		return fmt.Errorf("%w\n%s", err, server.tail())
	}
	result.CatalogServiceCount = summary.repository.CatalogServiceCount
	result.LiveServiceCount = summary.repository.LiveServiceCount
	result.CurrentCount = summary.repository.CurrentCount
	result.StateControlRevision = summary.repository.StateControlRevision
	result.ObservationRecords = summary.observationRecords
	result.ObservationPartitions, result.ObservationAttempts = summary.observationPartitions, summary.observationAttempts
	result.ExtractionPartitions, result.ExtractionAttempts = summary.extraction.Total, summary.extraction.Materialized
	result.ExtractionDomains = summary.extraction.Domains
	result.ExtractionRefused = summary.refusedFieldReference
	if result.CatalogServiceCount != combinedScaleServices {
		return fmt.Errorf("catalog service count %d", result.CatalogServiceCount)
	}
	var changedAt map[string]time.Time
	result.ChangedServices, result.RenamedDisplayName, changedAt, err = run.serviceChanges(ctx, convergeStarted)
	if err != nil {
		return err
	}
	// PHEBS-62: compare every row's changed_at with the prior converged epoch
	// instead of a wall-clock cut, so a rewrite between server start and the
	// convergence clock cannot escape the count.
	result.ChangedAtMoved = -1
	if run.changedAt != nil {
		result.ChangedAtMoved = 0
		for key, changed := range changedAt {
			if prior, ok := run.changedAt[key]; !ok || !prior.Equal(changed) {
				result.ChangedAtMoved++
			}
		}
	}
	run.changedAt = changedAt
	wantName := run.renamedA
	if logical == "b" {
		wantName += "-b"
	}
	if result.RenamedDisplayName != wantName {
		return fmt.Errorf("service %s display name %q, want %q", run.renamedKey, result.RenamedDisplayName, wantName)
	}
	if record != nil {
		if err := record.references(ctx, run, ready, result); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2500 * time.Millisecond):
		}
		if err := record.stop(); err != nil {
			return err
		}
	}
	if !live || logical == "a-return" {
		run.server = nil
		if err := server.stop(); err != nil {
			return err
		}
	}
	source, err := repositoryindex.ReadSourceManifestContext(ctx, filepath.Join(run.dataRoot, "index"), run.repository)
	if err != nil || len(source.Revisions) == 0 || source.Revisions[0].Commit != commit || source.Digest != ready.SourceGeneration {
		return errors.Join(err, errors.New("epoch timing indexed source changed"))
	}
	if err := combinedValidateExtraction(filepath.Join(run.dataRoot, "extraction-publications"), run.repository, ready, result.ExtractionPartitions); err != nil {
		return err
	}
	logFile, err := server.log.open()
	if err != nil {
		return err
	}
	timing, timingErr := combinedAnalyzeTiming(logFile, ready, run.repository, convergedAt, result.ExtractionPartitions)
	_ = logFile.Close()
	result.Timing = &timing
	if timingErr != nil {
		return timingErr
	}
	if timing.TerminalPartitions != result.ExtractionRefused {
		return errors.New("epoch timing terminal partition mismatch")
	}
	result.ReusedPartitions, result.IndexSeconds = timing.ReusedPartitions, timing.IndexHandleSeconds

	result.DataRootBytes, err = combinedScaleDiskBytes(run.dataRoot)
	if err != nil {
		return err
	}
	combinedScaleLogf("epoch %d converged in %.0fs peak tree RSS %d MiB min MemAvailable %d MiB data %d MiB changed services %d changed_at moved %d",
		index+1, result.ConvergeSeconds, result.PeakTreeRSSBytes>>20, result.MinMemAvailableBytes>>20, result.DataRootBytes>>20, result.ChangedServices, result.ChangedAtMoved)
	if index > 0 && result.ChangedServices > 1 {
		return fmt.Errorf("delta epoch changed %d service rows, want at most 1", result.ChangedServices)
	}
	if index > 0 && (result.ChangedAtMoved < 0 || result.ChangedAtMoved > 1) {
		return fmt.Errorf("delta epoch moved changed_at on %d service rows, want at most 1", result.ChangedAtMoved)
	}
	return record.complete(ctx)
}

type combinedScaleServer struct {
	command *exec.Cmd
	waited  chan error
	log     combinedEpochLog
	sampler *combinedScaleSampler
	cancel  context.CancelFunc
}

func (run *combinedScaleRun) start(ctx context.Context, configPath, logPath string) (*combinedScaleServer, error) {
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	command := exec.Command(filepath.Join(run.request.Runtime, "phebs"), "serve", "-config", configPath)
	command.Dir, command.Env = run.home, run.env
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	command.Stdout, command.Stderr = logFile, logFile
	if err := command.Start(); err != nil {
		_ = logFile.Close()
		return nil, err
	}
	_ = logFile.Close()
	sampleCtx, cancel := context.WithCancel(ctx)
	server := &combinedScaleServer{command: command, waited: make(chan error, 1), log: combinedEpochLog{path: logPath},
		sampler: newCombinedScaleSampler(command.Process.Pid), cancel: cancel}
	go func() { server.waited <- command.Wait() }()
	go server.sampler.run(sampleCtx)
	deadline := time.Now().Add(combinedScaleHealthWait)
	for {
		status, _, err := run.get(ctx, "/api/health")
		if err == nil && status == http.StatusOK {
			return server, nil
		}
		select {
		case waitErr := <-server.waited:
			cancel()
			return nil, fmt.Errorf("server exited before health: %v\n%s", waitErr, server.tail())
		case <-ctx.Done():
			_ = server.stop()
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			_ = server.stop()
			return nil, fmt.Errorf("server health timeout\n%s", server.tail())
		}
	}
}

func (server *combinedScaleServer) stop() error {
	defer server.cancel()
	select {
	case err := <-server.waited:
		return fmt.Errorf("server had already exited: %v", err)
	default:
	}
	if err := server.command.Process.Signal(os.Interrupt); err != nil {
		return err
	}
	select {
	case err := <-server.waited:
		if err != nil {
			return fmt.Errorf("server shutdown: %w\n%s", err, server.tail())
		}
		return nil
	case <-time.After(5 * time.Minute):
		_ = syscall.Kill(-server.command.Process.Pid, syscall.SIGKILL)
		<-server.waited
		return fmt.Errorf("server did not stop within five minutes\n%s", server.tail())
	}
}

// tail returns the last log lines without any credential-bearing line.
func (server *combinedScaleServer) tail() string {
	raw, err := os.ReadFile(server.log.path)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if len(lines) > combinedScaleLogTail {
		lines = lines[len(lines)-combinedScaleLogTail:]
	}
	kept := lines[:0]
	for _, line := range lines {
		lower := strings.ToLower(line)
		if strings.Contains(lower, "api_key") || strings.Contains(lower, "password") ||
			strings.Contains(lower, "secret") || strings.Contains(lower, "token") {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

func (run *combinedScaleRun) get(ctx context.Context, path string) (int, []byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+run.listen+path, nil)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Authorization", "Bearer "+run.apiKey)
	response, err := run.client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(response.Body, combinedScaleHTTPLimit+1))
	if err != nil || len(data) > combinedScaleHTTPLimit {
		return 0, nil, errors.New("bounded response")
	}
	return response.StatusCode, data, nil
}

func (run *combinedScaleRun) getJSON(ctx context.Context, path string, value any) (int, error) {
	status, body, err := run.get(ctx, path)
	if err != nil {
		return status, err
	}
	if status != http.StatusOK {
		return status, fmt.Errorf("%s: HTTP %d: %s", path, status, bytes.TrimSpace(body))
	}
	return status, json.Unmarshal(body, value)
}

type combinedScaleRepoRow struct {
	Name          string `json:"name"`
	IndexedCommit string `json:"indexed_commit_hash"`
	LatestStatus  string `json:"latest_indexing_job_status"`
	LastIndexJob  *struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	} `json:"last_index_job"`
}

type combinedScaleServiceRepository struct {
	SourceCommit         string `json:"source_commit"`
	CatalogServiceCount  int    `json:"catalog_service_count"`
	LiveServiceCount     int    `json:"live_service_count"`
	CurrentCount         int    `json:"current_count"`
	StaleCount           int    `json:"stale_count"`
	UnavailableCount     int    `json:"unavailable_count"`
	ConflictCount        int    `json:"conflict_count"`
	StateControlRevision uint64 `json:"state_control_revision"`
	Authority            struct {
		Version string `json:"version"`
	} `json:"authority"`
}

type combinedScaleServiceRow struct {
	Key         string    `json:"key"`
	DisplayName string    `json:"display_name"`
	Status      string    `json:"status"`
	ChangedAt   time.Time `json:"changed_at"`
}

type combinedScaleInventory struct {
	Repository combinedScaleServiceRepository `json:"repository"`
	Services   []combinedScaleServiceRow      `json:"services"`
	Pagination struct {
		Returned   int    `json:"returned"`
		NextCursor string `json:"next_cursor"`
	} `json:"pagination"`
}

type combinedScaleObservation struct {
	SourceGeneration string `json:"source_generation_digest"`
	State            string `json:"state"`
	Publication      *struct {
		Generation       string `json:"generation_digest"`
		SourceGeneration string `json:"source_generation_digest"`
		State            string `json:"state"`
		RecordCount      int    `json:"record_count"`
	} `json:"publication"`
	Planning *struct {
		State   string `json:"state"`
		Failed  int    `json:"failed"`
		Refusal any    `json:"refusal"`
	} `json:"planning"`
	Schedule *struct {
		State           string `json:"state"`
		TotalPartitions int    `json:"total_partitions"`
		Materialized    int    `json:"materialized"`
		Pending         int    `json:"pending"`
		Running         int    `json:"running"`
		Succeeded       int    `json:"succeeded"`
		Failed          int    `json:"failed"`
	} `json:"schedule"`
}

type combinedScaleExtraction struct {
	Generation     string `json:"generation,omitempty"`
	State          string `json:"state"`
	Total          int    `json:"total_partitions"`
	Materialized   int    `json:"materialized"`
	Pending        int    `json:"pending"`
	Running        int    `json:"running"`
	Succeeded      int    `json:"succeeded"`
	Failed         int    `json:"failed"`
	Domains        int    `json:"domains"`
	CurrentDomains int    `json:"current_domains"`
}

type combinedScaleSummary struct {
	repository            combinedScaleServiceRepository
	extraction            combinedScaleExtraction
	refusedFieldReference int
	observationRecords    int
	observationPartitions int
	observationAttempts   int
}

// During startup the endpoints can still describe the preceding revision.
// Its terminal outcomes belong to the old process log. Check both identities
// before using the new log to accept or reject any failures.
func (e combinedScaleExtraction) settledFor(authority extractionpublication.PlanningAuthority, source, observation string, log combinedEpochLog) (bool, int, error) {
	if source == "" || observation == "" || authority.SourceGenerationDigest != source ||
		authority.ObservationGenerationDigest != observation {
		return false, 0, nil
	}
	if e.State != "settled" || e.Failed == 0 {
		return e.State == "current", 0, nil
	}
	// Only the synthetic corpus's missing-SCIP refusals are admissible.
	refused := combinedScaleRefusedFieldReference(log, e.Generation)
	if refused != e.Failed {
		return false, refused, fmt.Errorf("extraction settled with failures (generation=%s failed=%d refused_field_reference=%d)", e.Generation, e.Failed, refused)
	}
	return true, refused, nil
}

// converge polls product endpoints until the exact commit and catalog version
// are current everywhere, or a terminal failure or the deadline is reached.
func (run *combinedScaleRun) converge(ctx context.Context, server *combinedScaleServer, commit, version string, wait time.Duration, ready *combinedReadiness) (combinedScaleSummary, error) {
	deadline := time.Now().Add(wait)
	nextReport := time.Now().Add(combinedScaleReport)
	repo := url.QueryEscape(run.repository)
	var summary combinedScaleSummary
	state := "starting"
	var sourceGeneration string
	searchable := false
	inspectedExtraction := ""
	var inspectedAuthority extractionpublication.PlanningAuthority
	for {
		select {
		case err := <-server.waited:
			server.waited <- err
			return summary, fmt.Errorf("server exited during convergence (%s): %v", state, err)
		default:
		}
		var rows []combinedScaleRepoRow
		var observation combinedScaleObservation
		var extraction combinedScaleExtraction
		var inventory combinedScaleInventory
		row := combinedScaleRepoRow{}
		if _, err := run.getJSON(ctx, "/api/repo-status", &rows); err == nil {
			for _, candidate := range rows {
				if candidate.Name == run.repository {
					row = candidate
				}
			}
		}
		indexed := row.IndexedCommit == commit && row.LatestStatus == "done"
		if indexed && ready.SearchTrace != nil && ready.SearchTrace.IndexedSeconds == 0 {
			ready.SearchTrace.IndexedSeconds = time.Since(ready.start).Seconds()
		}
		observationStatus, observationErr := run.getJSON(ctx, "/api/observation-progress?repository="+repo, &observation)
		extractionStatus, extractionErr := run.getJSON(ctx, "/api/extraction-progress?repository="+repo, &extraction)
		if extractionErr == nil && extractionStatus == http.StatusOK && extraction.State != "unavailable" && !combinedTimingDigest(extraction.Generation) {
			return summary, errors.New("combined-scale v2 requires a runtime exposing extraction progress generation")
		}
		inventoryStatus, inventoryErr := run.getJSON(ctx, "/api/services?page_size=1&repository="+repo, &inventory)
		if indexed && sourceGeneration == "" {
			source, err := repositoryindex.ReadSourceManifestContext(ctx, filepath.Join(run.dataRoot, "index"), run.repository)
			if err == nil && len(source.Revisions) > 0 && source.Revisions[0].Commit == commit {
				sourceGeneration = source.Digest
			}
		}
		if indexed && !searchable {
			trace := ready.SearchTrace
			if trace != nil && trace.ControlsSeconds == 0 && sourceGeneration != "" {
				manifest, err := repositoryindex.ReadSearchManifestContext(ctx, filepath.Join(run.dataRoot, "index"), run.repository)
				if err == nil && manifest.SourceGenerationDigest == sourceGeneration && len(manifest.Revisions) > 0 && manifest.Revisions[0].Commit == commit {
					trace.ControlsSeconds = time.Since(ready.start).Seconds()
				}
			}
			attempt := run.searchProbe(ctx, commit, ready.start)
			searchable = attempt.Outcome == "current"
			if trace != nil {
				trace.record(attempt)
				combinedScaleLogf("search at %.2fs took %.2fs HTTP %d %s", attempt.StartSeconds, attempt.DurationSeconds, attempt.HTTPStatus, attempt.Outcome)
			}
		}
		observed := indexed && observationErr == nil && observationStatus == http.StatusOK && observation.State == "current" &&
			sourceGeneration != "" && observation.SourceGeneration == sourceGeneration && observation.Publication != nil &&
			observation.Publication.SourceGeneration == sourceGeneration
		extracted, refused := false, 0
		if observed && extractionErr == nil && extractionStatus == http.StatusOK &&
			(extraction.State == "current" || extraction.State == "settled" && extraction.Failed > 0) {
			if extraction.Generation != inspectedExtraction {
				runtime := extractionpublication.Runtime{Root: filepath.Join(run.dataRoot, "extraction-publications")}
				authority, err := runtime.SchedulePlanningAuthority(run.repository, extraction.Generation)
				if err == nil {
					inspectedExtraction, inspectedAuthority = extraction.Generation, authority
				}
			}
			if inspectedExtraction == extraction.Generation {
				var err error
				extracted, refused, err = extraction.settledFor(inspectedAuthority, sourceGeneration, observation.Publication.Generation, server.log)
				if err != nil {
					return summary, err
				}
			}
		}
		catalogued := inventoryErr == nil && inventoryStatus == http.StatusOK && inventory.Repository.SourceCommit == commit &&
			inventory.Repository.Authority.Version == version &&
			inventory.Repository.CatalogServiceCount == combinedScaleServices &&
			inventory.Repository.CurrentCount == inventory.Repository.LiveServiceCount &&
			inventory.Repository.LiveServiceCount > 0 && inventory.Repository.StaleCount == 0 && inventory.Repository.UnavailableCount == 0 && inventory.Repository.ConflictCount == 0
		sample := combinedReadinessSample{IndexedCommit: row.IndexedCommit, CatalogCommit: inventory.Repository.SourceCommit,
			CatalogVersion: inventory.Repository.Authority.Version, Source: sourceGeneration, ObservationSource: observation.SourceGeneration,
			Extraction: extraction.Generation, IndexedReady: indexed, SearchReady: searchable, EvidenceReady: observed && extracted, CatalogReady: catalogued}
		if observation.Publication != nil {
			sample.Observation = observation.Publication.Generation
		}
		ready.observe(time.Now(), sample)
		state = fmt.Sprintf("indexed=%t(%s/%s) observation=%s/%d extraction=%s/%d %d/%d failed=%d services=%s/%d live=%d current=%d stale=%d unavailable=%d conflict=%d",
			indexed, combinedScaleShort(row.IndexedCommit), row.LatestStatus, combinedScaleObservationState(observation, observationStatus), observationStatus,
			extraction.State, extractionStatus, extraction.Succeeded, extraction.Total, extraction.Failed,
			inventory.Repository.Authority.Version, inventoryStatus, inventory.Repository.LiveServiceCount,
			inventory.Repository.CurrentCount, inventory.Repository.StaleCount, inventory.Repository.UnavailableCount, inventory.Repository.ConflictCount)
		if indexed && searchable && observed && extracted && catalogued {
			summary.repository = inventory.Repository
			summary.extraction = extraction
			summary.refusedFieldReference = refused
			if observation.Publication != nil {
				summary.observationRecords = observation.Publication.RecordCount
			}
			if observation.Schedule != nil {
				summary.observationPartitions, summary.observationAttempts = observation.Schedule.TotalPartitions, observation.Schedule.Materialized
			}
			combinedScaleLogf("converged: %s", state)
			return summary, nil
		}
		if row.IndexedCommit != commit && row.LastIndexJob != nil && row.LastIndexJob.Status == "failed" {
			return summary, fmt.Errorf("index job failed: %s (%s)", row.LastIndexJob.Error, state)
		}
		if observation.Planning != nil && observation.Planning.State == "failed" {
			return summary, fmt.Errorf("observation planning failed: %+v (%s)", observation.Planning.Refusal, state)
		}
		if observation.Schedule != nil && observation.Schedule.State == "failed" {
			return summary, fmt.Errorf("observation schedule failed (%s)", state)
		}
		if time.Now().After(deadline) {
			return summary, fmt.Errorf("not converged within %s: %s", wait, state)
		}
		if time.Now().After(nextReport) {
			tree, serverRSS, available := server.sampler.peaks()
			combinedScaleLogf("waiting: %s peakTreeRSS=%dMiB peakServerRSS=%dMiB minAvail=%dMiB", state, tree>>20, serverRSS>>20, available>>20)
			nextReport = time.Now().Add(combinedScaleReport)
		}
		select {
		case <-ctx.Done():
			return summary, ctx.Err()
		case <-time.After(combinedScalePoll):
		}
	}
}

func combinedScaleShort(commit string) string {
	if len(commit) > 12 {
		return commit[:12]
	}
	return commit
}

func combinedScaleObservationState(value combinedScaleObservation, status int) string {
	if status != http.StatusOK {
		return "http" + strconv.Itoa(status)
	}
	text := value.State
	if value.Planning != nil {
		text += "/plan:" + value.Planning.State
	}
	if value.Schedule != nil {
		text += fmt.Sprintf("/sched:%s %d/%d", value.Schedule.State, value.Schedule.Succeeded, value.Schedule.TotalPartitions)
	}
	return text
}

// serviceChanges pages every service once (at most 100 bounded reads),
// counts the rows whose state changed after since, and returns every row's
// changed_at for the next epoch's comparison.
func (run *combinedScaleRun) serviceChanges(ctx context.Context, since time.Time) (int, string, map[string]time.Time, error) {
	changed, seen, renamed := 0, 0, ""
	changedAt := make(map[string]time.Time, combinedScaleServices)
	cursor := ""
	for page := 0; page <= combinedScaleServices/combinedScaleServicePage; page++ {
		path := fmt.Sprintf("/api/services?page_size=%d&repository=%s", combinedScaleServicePage, url.QueryEscape(run.repository))
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		var inventory combinedScaleInventory
		if _, err := run.getJSON(ctx, path, &inventory); err != nil {
			return 0, "", nil, err
		}
		for _, service := range inventory.Services {
			seen++
			changedAt[service.Key] = service.ChangedAt
			if service.ChangedAt.After(since) {
				changed++
			}
			if service.Key == run.renamedKey {
				renamed = service.DisplayName
			}
		}
		cursor = inventory.Pagination.NextCursor
		if cursor == "" {
			break
		}
	}
	if seen != combinedScaleServices || cursor != "" || len(changedAt) != seen {
		return 0, "", nil, fmt.Errorf("service inventory paged %d rows (cursor left %t)", seen, cursor != "")
	}
	return changed, renamed, changedAt, nil
}

// combinedScaleSampler records the sampled peak RSS of the server process
// tree, of the server alone, and the host's minimum MemAvailable.
type combinedScaleSampler struct {
	root                    int
	mu                      sync.Mutex
	tree, server, available uint64
}

func newCombinedScaleSampler(root int) *combinedScaleSampler {
	return &combinedScaleSampler{root: root, available: ^uint64(0)}
}

func (sampler *combinedScaleSampler) peaks() (uint64, uint64, uint64) {
	sampler.mu.Lock()
	defer sampler.mu.Unlock()
	available := sampler.available
	if available == ^uint64(0) {
		available = 0
	}
	return sampler.tree, sampler.server, available
}

func (sampler *combinedScaleSampler) run(ctx context.Context) {
	for {
		sampler.sample()
		select {
		case <-ctx.Done():
			return
		case <-time.After(combinedScaleSample):
		}
	}
}

func (sampler *combinedScaleSampler) sample() {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	parents := map[int]int{}
	rss := map[int]uint64{}
	page := uint64(os.Getpagesize())
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
		if err != nil {
			continue
		}
		end := bytes.LastIndexByte(stat, ')')
		if end < 0 {
			continue
		}
		fields := strings.Fields(string(stat[end+1:]))
		if len(fields) < 22 {
			continue
		}
		parent, _ := strconv.Atoi(fields[1])
		pages, _ := strconv.ParseUint(fields[21], 10, 64)
		parents[pid] = parent
		rss[pid] = pages * page
	}
	var tree uint64
	for pid, size := range rss {
		for current, depth := pid, 0; current > 1 && depth < 64; current, depth = parents[current], depth+1 {
			if current == sampler.root {
				tree += size
				break
			}
		}
	}
	available, _ := combinedScaleMeminfo("MemAvailable:")
	sampler.mu.Lock()
	defer sampler.mu.Unlock()
	sampler.tree = max(sampler.tree, tree)
	sampler.server = max(sampler.server, rss[sampler.root])
	if available > 0 {
		sampler.available = min(sampler.available, available)
	}
}

func combinedScaleMeminfo(field string) (uint64, error) {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, field) {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kib, err := strconv.ParseUint(fields[1], 10, 64)
				return kib << 10, err
			}
		}
	}
	return 0, errors.New("meminfo field " + field)
}

// combinedScaleDiskBytes sums allocated blocks, counting hard links once.
func combinedScaleDiskBytes(root string) (uint64, error) {
	var total uint64
	seen := map[[2]uint64]bool{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		var stat unix.Stat_t
		if err := unix.Lstat(path, &stat); err != nil {
			return err
		}
		key := [2]uint64{stat.Dev, stat.Ino}
		if !seen[key] {
			seen[key] = true
			total += uint64(stat.Blocks) * 512
		}
		return nil
	})
	return total, err
}

// combinedScaleRefusedFieldReference counts only the selected schedule's
// current-epoch missing-SCIP refusals. An unavailable trace cannot admit failures.
func combinedScaleRefusedFieldReference(log combinedEpochLog, generation string) int {
	file, err := log.open()
	if err != nil {
		return 0
	}
	defer func() { _ = file.Close() }()
	latest, err := combinedPartitionReports(file, generation)
	if err != nil {
		return 0
	}
	count := 0
	for _, timing := range latest {
		if timing.Outcome == "terminal_refusal" &&
			(timing.Domain == "scip-proto-field" || timing.Domain == "scip-thrift-field") &&
			timing.RefusalClassification == "unsupported_input" && timing.RefusalDimension == "scip_producer" {
			count++
		}
	}
	return count
}

// The frozen corpus includes root go.mod. One exact-file, one-match request
// verifies that search serves this epoch's immutable commit before recording
// usable search. It stops probing after the first successful observation.
func (run *combinedScaleRun) searchProbe(ctx context.Context, commit string, start time.Time) combinedSearchProbe {
	query := url.Values{"q": {"repo:^" + regexp.QuoteMeta(run.repository) + "$ file:^go\\.mod$ module"}, "max_matches": {"1"}, "context_lines": {"0"}}
	var response struct {
		Files []struct {
			Repository string `json:"repo"`
			Path       string `json:"path"`
			Commit     string `json:"ref"`
		} `json:"files"`
	}
	before := time.Now()
	status, body, err := run.get(ctx, "/api/search?"+query.Encode())
	p := combinedSearchProbe{StartSeconds: before.Sub(start).Seconds(), DurationSeconds: time.Since(before).Seconds(), HTTPStatus: status}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		p.Outcome = "timeout"
	case err != nil:
		p.Outcome = "request_error"
	case status != http.StatusOK:
		p.Outcome = "http_error"
		var problem struct {
			Detail string `json:"detail"`
		}
		if status == http.StatusConflict && json.Unmarshal(body, &problem) == nil && problem.Detail == search.GenerationRetryDetail {
			p.Outcome = "warming"
		}
	case json.Unmarshal(body, &response) != nil:
		p.Outcome = "decode_error"
	case len(response.Files) == 0:
		p.Outcome = "empty"
	case len(response.Files) != 1 || response.Files[0].Repository != run.repository || response.Files[0].Path != "go.mod":
		p.Outcome = "wrong_file"
	case response.Files[0].Commit != commit:
		p.Outcome = "stale"
	default:
		p.Outcome = "current"
	}
	return p
}

func TestCombinedScaleSearchReadiness(t *testing.T) {
	for mode, want := range map[string]string{"current": "current", "stale": "stale", "wrong_repository": "wrong_file", "missing": "empty", "failed": "http_error", "warming": "warming", "conflict": "http_error"} {
		t.Run(mode, func(t *testing.T) {
			commit := strings.Repeat("a", 40)
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				if request.URL.Path != "/api/search" || request.URL.Query().Get("max_matches") != "1" || request.URL.Query().Get("context_lines") != "0" {
					t.Error("unbounded search probe")
				}
				file := map[string]string{"repo": "example.invalid/timing", "path": "go.mod", "ref": commit}
				if mode == "stale" {
					file["ref"] = strings.Repeat("b", 40)
				}
				if mode == "wrong_repository" {
					file["repo"] = "example.invalid/other"
				}
				files := []map[string]string{file}
				if mode == "missing" {
					files = nil
				}
				if mode == "warming" || mode == "conflict" {
					writer.WriteHeader(http.StatusConflict)
					detail := "search scope unavailable"
					if mode == "warming" {
						detail = search.GenerationRetryDetail
					}
					_ = json.NewEncoder(writer).Encode(map[string]string{"detail": detail})
					return
				}
				if mode == "failed" {
					writer.WriteHeader(http.StatusServiceUnavailable)
				}
				_ = json.NewEncoder(writer).Encode(map[string]any{"files": files})
			}))
			defer server.Close()
			run := combinedScaleRun{repository: "example.invalid/timing", listen: strings.TrimPrefix(server.URL, "http://"), client: server.Client()}
			if got := run.searchProbe(t.Context(), commit, time.Now()); got.Outcome != want {
				t.Fatalf("probe = %+v, want %s", got, want)
			}
		})
	}
}

func TestCombinedScaleExtractionAcrossRestart(t *testing.T) {
	ready, sample := combinedTimingFixture()
	selection := extractionpublication.PlanningAuthority{SourceGenerationDigest: sample.Source, ObservationGenerationDigest: sample.Observation}
	progress := combinedScaleExtraction{State: "settled", Generation: sample.Extraction, Failed: 2}
	logPath := filepath.Join(t.TempDir(), "new.log")
	if err := os.WriteFile(logPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	// The previous server reported two refusals. The replacement server
	// has no timing events yet. Neither stale case can settle the new epoch.
	for _, pair := range [][2]string{{SHA256([]byte("new source")), sample.Observation}, {sample.Source, SHA256([]byte("new observation"))}} {
		if ok, n, err := progress.settledFor(selection, pair[0], pair[1], combinedEpochLog{path: logPath}); ok || n != 0 || err != nil {
			t.Fatalf("stale extraction: ready=%t refused=%d err=%v", ok, n, err)
		}
	}
	check := func(want int, wantErr bool) {
		t.Helper()
		ok, n, err := progress.settledFor(selection, sample.Source, sample.Observation, combinedEpochLog{path: logPath})
		if ok == wantErr || n != want || (err != nil) != wantErr {
			t.Fatalf("selected extraction: ready=%t refused=%d err=%v", ok, n, err)
		}
	}
	check(0, true)
	var log string
	for i, domain := range []string{"scip-proto-field", "scip-thrift-field"} {
		report := extractionpublication.PartitionTimingReport{Schema: extractionpublication.PartitionTimingSchema, Identity: SHA256([]byte(domain)),
			Generation: progress.Generation, Domain: domain, Outcome: "terminal_refusal", RefusalStage: "extractor_execution",
			RefusalGenerationKind: "extraction_domain", RefusalClassification: "unsupported_input", RefusalDimension: "scip_producer"}
		log += combinedTimingLog(ready.start, "extraction partition timing: ", report)
		if err := os.WriteFile(logPath, []byte(log), 0600); err != nil {
			t.Fatal(err)
		}
		check(i+1, i == 0)
	}
	progress.Generation = SHA256([]byte("new schedule"))
	check(0, true)
}
