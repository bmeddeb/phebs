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
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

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
//     epochs on one data root;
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
	// PHEBS-63: summed handle time of this epoch's successful index jobs
	// (job lifecycle log; 0 when job diagnostics are off) and the extraction
	// partitions this epoch did not materialize.
	IndexSeconds     float64 `json:"index_seconds"`
	ReusedPartitions int     `json:"reused_partitions"`
}

type combinedScaleResult struct {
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
	run.result.Schema = "phebs60-combined-scale-v1"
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
	return (request.PackageDefault == "" || request.PackageDefault == "off") &&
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
	run.env = []string{"PATH=/usr/bin:/bin", "LANG=C", "HOME=" + run.home, "TMPDIR=" + run.tmp, "GIT_CONFIG_NOSYSTEM=1",
		"PHEBS_ZOEKT_GIT_INDEX=" + filepath.Join(request.Runtime, "bin", "zoekt-git-index"),
		"PHEBS_FOCUSED_INDEX=" + filepath.Join(request.Runtime, "bin", "phebs-focused-index"),
		"PHEBS_BUF=" + filepath.Join(request.Runtime, "bin", "buf"),
		"PHEBS_SURREAL=" + request.Surreal}
	run.client = &http.Client{Timeout: 60 * time.Second}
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
	result := combinedScaleEpochResult{Epoch: index + 1, LogicalRevision: logical}
	importStarted := time.Now()
	commit, err := run.importRevision(ctx, index)
	if err != nil {
		return err
	}
	result.Commit = commit
	result.ImportSeconds = time.Since(importStarted).Seconds()
	combinedScaleLogf("epoch %d imported %s in %.0fs", index+1, commit, result.ImportSeconds)

	raw, _, err := epochConfigBytesParsed(run.plan, ExecutionEpochConfig{
		Epoch: uint64(index + 1), LogicalRevision: logical, CatalogPath: run.catalogs[logical],
		Repository: run.repository, Listen: run.listen, APIKey: run.apiKey, DataRoot: run.dataRoot,
	}, run.bare)
	if err != nil {
		return fmt.Errorf("frozen epoch config: %w", err)
	}
	if run.request.PackageDefault == "off" {
		// The frozen config has no release_selection key; adding the
		// operator's off switch keeps exactly the plan's extraction domains.
		raw = append(raw, []byte("release_selection:\n  package_default: \"off\"\n")...)
	}
	configPath := filepath.Join(run.request.Work, fmt.Sprintf("config-%d.yaml", index+1))
	if err := os.WriteFile(configPath, raw, 0o600); err != nil {
		return err
	}
	server, err := run.start(ctx, configPath, filepath.Join(run.request.Work, fmt.Sprintf("server-%d.log", index+1)))
	if err != nil {
		return err
	}
	defer func() {
		if server != nil {
			_ = server.stop()
		}
	}()
	versions := map[string]string{"a": combinedAuthorityA, "b": combinedAuthorityB, "a-return": combinedAuthorityAReturn}
	wait := combinedScaleDeltaWait
	if index == 0 {
		wait = combinedScaleColdWait
	}
	convergeStarted := time.Now()
	summary, err := run.converge(ctx, server, commit, versions[logical], wait)
	result.ConvergeSeconds = time.Since(convergeStarted).Seconds()
	result.PeakTreeRSSBytes, result.PeakServerRSSBytes, result.MinMemAvailableBytes = server.sampler.peaks()
	if err != nil {
		run.result.Epochs = append(run.result.Epochs, result)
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
	if err := server.stop(); err != nil {
		return err
	}
	serverLog := server.logPath
	server = nil
	result.ReusedPartitions = result.ExtractionPartitions - result.ExtractionAttempts
	if result.IndexSeconds, err = combinedScaleIndexSeconds(serverLog); err != nil {
		return err
	}
	result.DataRootBytes, err = combinedScaleDiskBytes(run.dataRoot)
	if err != nil {
		return err
	}
	run.result.Epochs = append(run.result.Epochs, result)
	combinedScaleLogf("epoch %d converged in %.0fs peak tree RSS %d MiB min MemAvailable %d MiB data %d MiB changed services %d changed_at moved %d",
		index+1, result.ConvergeSeconds, result.PeakTreeRSSBytes>>20, result.MinMemAvailableBytes>>20, result.DataRootBytes>>20, result.ChangedServices, result.ChangedAtMoved)
	if index > 0 && result.ChangedServices > 1 {
		return fmt.Errorf("delta epoch changed %d service rows, want at most 1", result.ChangedServices)
	}
	if index > 0 && (result.ChangedAtMoved < 0 || result.ChangedAtMoved > 1) {
		return fmt.Errorf("delta epoch moved changed_at on %d service rows, want at most 1", result.ChangedAtMoved)
	}
	return nil
}

type combinedScaleServer struct {
	command *exec.Cmd
	waited  chan error
	logPath string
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
	server := &combinedScaleServer{command: command, waited: make(chan error, 1), logPath: logPath,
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
	raw, err := os.ReadFile(server.logPath)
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
	State       string `json:"state"`
	Publication *struct {
		State       string `json:"state"`
		RecordCount int    `json:"record_count"`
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

// converge polls product endpoints until the exact commit and catalog version
// are current everywhere, or a terminal failure or the deadline is reached.
func (run *combinedScaleRun) converge(ctx context.Context, server *combinedScaleServer, commit, version string, wait time.Duration) (combinedScaleSummary, error) {
	deadline := time.Now().Add(wait)
	nextReport := time.Now().Add(combinedScaleReport)
	repo := url.QueryEscape(run.repository)
	var summary combinedScaleSummary
	state := "starting"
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
		observationStatus, observationErr := run.getJSON(ctx, "/api/observation-progress?repository="+repo, &observation)
		extractionStatus, extractionErr := run.getJSON(ctx, "/api/extraction-progress?repository="+repo, &extraction)
		inventoryStatus, inventoryErr := run.getJSON(ctx, "/api/services?page_size=1&repository="+repo, &inventory)
		indexed := row.IndexedCommit == commit && row.LatestStatus == "done"
		observed := observationErr == nil && observation.State == "current"
		extracted := extractionErr == nil && extraction.State == "current"
		refused := 0
		if extractionErr == nil && extraction.State == "settled" && extraction.Failed > 0 {
			// PHEBS-61: the default-on field-reference packs refuse this
			// synthetic corpus (no SCIP producer). Those refusals, and only
			// those, are tolerated; every failure must be accounted for.
			refused = combinedScaleRefusedFieldReference(filepath.Dir(server.logPath))
			extracted = refused == extraction.Failed
		}
		catalogued := inventoryErr == nil && inventory.Repository.SourceCommit == commit &&
			inventory.Repository.Authority.Version == version &&
			inventory.Repository.CatalogServiceCount == combinedScaleServices &&
			inventory.Repository.CurrentCount == inventory.Repository.LiveServiceCount &&
			inventory.Repository.LiveServiceCount > 0
		state = fmt.Sprintf("indexed=%t(%s/%s) observation=%s/%d extraction=%s/%d %d/%d failed=%d services=%s/%d live=%d current=%d stale=%d unavailable=%d conflict=%d",
			indexed, combinedScaleShort(row.IndexedCommit), row.LatestStatus, combinedScaleObservationState(observation, observationStatus), observationStatus,
			extraction.State, extractionStatus, extraction.Succeeded, extraction.Total, extraction.Failed,
			inventory.Repository.Authority.Version, inventoryStatus, inventory.Repository.LiveServiceCount,
			inventory.Repository.CurrentCount, inventory.Repository.StaleCount, inventory.Repository.UnavailableCount, inventory.Repository.ConflictCount)
		if indexed && observed && extracted && catalogued {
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
		if extractionErr == nil && extraction.State == "settled" && extraction.Failed > refused {
			return summary, fmt.Errorf("extraction settled with failures (%s refused_field_reference=%d)", state, refused)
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

// combinedScaleRefusedFieldReference counts distinct extraction partitions of
// the most recently logged extraction generation whose latest outcome is a
// field-reference pack's terminal refusal for a missing SCIP producer. Logs
// are read in epoch order because a settled generation may have been logged
// by an earlier epoch's server. Any other terminal outcome is not counted, so
// it still fails convergence.
func combinedScaleRefusedFieldReference(work string) int {
	latest := map[string]bool{}
	generations := map[string]string{}
	newest := ""
	for epoch := 1; ; epoch++ {
		raw, err := os.ReadFile(filepath.Join(work, fmt.Sprintf("server-%d.log", epoch)))
		if err != nil {
			break
		}
		combinedScaleScanRefusals(raw, latest, generations, &newest)
	}
	count := 0
	for identity, refused := range latest {
		if refused && generations[identity] == newest {
			count++
		}
	}
	return count
}

func combinedScaleScanRefusals(raw []byte, latest map[string]bool, generations map[string]string, newest *string) {
	const marker = "extraction partition timing: "
	for _, line := range strings.Split(string(raw), "\n") {
		index := strings.Index(line, marker)
		if index < 0 {
			continue
		}
		var timing struct {
			Identity       string `json:"identity"`
			Generation     string `json:"generation"`
			Domain         string `json:"domain"`
			Outcome        string `json:"outcome"`
			Classification string `json:"refusal_classification"`
			Dimension      string `json:"refusal_dimension"`
		}
		if json.Unmarshal([]byte(line[index+len(marker):]), &timing) != nil || timing.Identity == "" {
			continue
		}
		generations[timing.Identity] = timing.Generation
		*newest = timing.Generation
		latest[timing.Identity] = timing.Outcome == "terminal_refusal" &&
			(timing.Domain == "scip-proto-field" || timing.Domain == "scip-thrift-field") &&
			timing.Classification == "unsupported_input" && timing.Dimension == "scip_producer"
	}
}

// combinedScaleIndexSeconds sums handle_ms over successful index-job
// lifecycle reports in one epoch's server log (PHEBS-63).
func combinedScaleIndexSeconds(logPath string) (float64, error) {
	raw, err := os.ReadFile(logPath)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, line := range strings.Split(string(raw), "\n") {
		_, report, found := strings.Cut(line, "job lifecycle: ")
		if !found {
			continue
		}
		var event struct {
			Schema   string `json:"schema"`
			Event    string `json:"event"`
			Kind     string `json:"kind"`
			HandleMS int64  `json:"handle_ms"`
		}
		if json.Unmarshal([]byte(report), &event) != nil || event.Schema != "phebs-job-lifecycle-v1" {
			continue
		}
		if event.Kind == "indexing_job" && event.Event == "done" {
			total += event.HandleMS
		}
	}
	return float64(total) / 1000, nil
}
