//go:build linux && phebs_combined_scale_native

package t421

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/servicecatalog"
	"github.com/bmeddeb/phebs/internal/servicecatalogv3"
	"github.com/bmeddeb/phebs/internal/servicequery"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"gopkg.in/yaml.v3"
)

// PHEBS-127 runs the existing V4 native control unmodified unless explicitly
// given a release_selection for the disposable package. A partition companion
// can follow the exact fast-import clock and block the next ref advance.
type fullControl struct {
	selection      []byte
	syncDir, ctags string
}

func newFullControl(req combinedScaleRequest) (*fullControl, error) {
	path := os.Getenv("PHEBS127_SELECTION")
	dir := os.Getenv("PHEBS127_SYNC")
	if path == "" && dir == "" {
		return nil, nil
	}
	if !filepath.IsAbs(path) || req.Mode == "" || req.PackageDefault != "" {
		return nil, errors.New("PHEBS127_SELECTION needs an absolute selection file and an explicit mode with default packages")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var keys map[string]any
	if yaml.Unmarshal(raw, &keys) != nil || len(keys) != 1 || keys["release_selection"] == nil {
		return nil, errors.New("expected only release_selection")
	}
	if dir != "" {
		fi, err := os.Lstat(dir)
		if err != nil || !filepath.IsAbs(dir) || !fi.IsDir() || fi.Mode().Perm()&0077 != 0 {
			return nil, errors.New("PHEBS127_SYNC must name a private absolute directory")
		}
		for n := 1; n <= 3; n++ {
			for _, pattern := range []string{"import-%d.json", "launch-%d.json", "ready-%d.json", "proceed-%d"} {
				if _, err := os.Lstat(filepath.Join(dir, fmt.Sprintf(pattern, n))); !errors.Is(err, os.ErrNotExist) {
					return nil, errors.New("PHEBS127_SYNC contains an existing marker")
				}
			}
		}
	}
	ctags := os.Getenv("PHEBS127_CTAGS")
	if ctags != "" {
		fi, err := os.Stat(filepath.Join(ctags, "universal-ctags"))
		if !filepath.IsAbs(ctags) || strings.Contains(ctags, ":") || err != nil || !fi.Mode().IsRegular() || fi.Mode()&0111 == 0 {
			return nil, errors.New("PHEBS127_CTAGS must name an absolute directory containing executable universal-ctags")
		}
	}
	return &fullControl{selection: raw, syncDir: dir, ctags: ctags}, nil
}

type fullEpoch struct {
	Epoch           int                 `json:"epoch"`
	Logical         string              `json:"logical"`
	Mode            string              `json:"mode"`
	Commit          string              `json:"commit"`
	Repo            string              `json:"repo"`
	Work            string              `json:"work"`
	Bare            string              `json:"bare"`
	Version         string              `json:"version"`
	ServiceKey      string              `json:"service_key"`
	Catalog         string              `json:"catalog"`
	ImportNS        int64               `json:"import_ns"`
	StartNS         int64               `json:"start_ns"`
	AtNS            int64               `json:"at_ns"`
	Renamed         string              `json:"renamed,omitempty"`
	ServicePaths    map[string][]string `json:"service_paths,omitempty"`
	Paths           []string            `json:"paths,omitempty"`
	ServiceCount    int                 `json:"service_count,omitempty"`
	CurrentCount    int                 `json:"current_count,omitempty"`
	SearchSeconds   *float64            `json:"search_seconds,omitempty"`
	EvidenceSeconds *float64            `json:"evidence_seconds,omitempty"`
	CatalogSeconds  *float64            `json:"catalog_seconds,omitempty"`
	Source          string              `json:"source_generation,omitempty"`
	Observation     string              `json:"observation_generation,omitempty"`
	Extraction      string              `json:"extraction_generation,omitempty"`
	Cases           []fullCase          `json:"cases,omitempty"`
	syncDir         string
	finish          func() error
}

func (run *combinedScaleRun) fullEpoch(index int, logical string) *fullEpoch {
	if run.full == nil {
		return nil
	}
	r := &fullEpoch{Epoch: index + 1, Logical: logical, Mode: run.request.Mode, Commit: run.plan.Revisions.Physical[index].ExpectedCommit,
		Repo: run.repository, Work: run.request.Work, Bare: run.bare, ServiceKey: run.renamedKey,
		Catalog: run.catalogs[logical], Version: []string{combinedAuthorityA, combinedAuthorityB, combinedAuthorityAReturn}[index], syncDir: run.full.syncDir}
	if r.Mode == "continuous" {
		r.Catalog = run.catalogPath()
		r.Version = r.Commit
	}
	return r
}

func (r *fullEpoch) publish(phase string, imported, start time.Time) error {
	if r == nil {
		return nil
	}
	if !imported.IsZero() {
		r.ImportNS = imported.UnixNano()
	}
	if !start.IsZero() {
		r.StartNS = start.UnixNano()
	}
	r.AtNS = time.Now().UnixNano()
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	for _, dir := range []string{r.Work, r.syncDir} {
		if dir == "" {
			continue
		}
		path := filepath.Join(dir, fmt.Sprintf("%s-%d.json", phase, r.Epoch))
		if err := os.WriteFile(path+".next", append(data, '\n'), 0600); err != nil {
			return err
		}
		if err := os.Rename(path+".next", path); err != nil {
			return err
		}
	}
	return nil
}

func (r *fullEpoch) complete(ctx context.Context) error {
	if r == nil {
		return nil
	}
	if err := r.publish("ready", time.Time{}, time.Time{}); err != nil {
		return err
	}
	if r.syncDir == "" {
		return nil
	}
	name := filepath.Join(r.syncDir, fmt.Sprintf("proceed-%d", r.Epoch))
	combinedScaleLogf("waiting for %s", name)
	ctx, cancel := context.WithTimeout(ctx, 90*time.Minute)
	defer cancel()
	for {
		fi, err := os.Lstat(name)
		if err == nil && fi.Mode().IsRegular() {
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("invalid proceed marker: %s", name)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

type fullCase struct {
	Name    string        `json:"name"`
	Query   string        `json:"query"`
	Limit   int           `json:"limit"`
	Service string        `json:"service"`
	HTTP    search.Result `json:"http"`
	MCP     search.Result `json:"mcp"`
	SSE     search.Result `json:"sse"`
}

const (
	changedPath   = "structural/cells/b000/c00000/f000.go"
	unchangedPath = "services/service-05000/main.go"
	sharedPath    = "shared/group-0250/library.go"
)

func fullCases() []fullCase {
	const unchanged = `file:^services/service-05000/main\.go$ callRelationships`
	const shared = `file:^shared/group-0250/library\.go$ FixturePath`
	return []fullCase{
		{Name: "root", Query: `file:^go\.mod$ module`, Limit: 1},
		{Name: "changed", Query: `file:^structural/cells/b000/c00000/f000\.go$ T401Fixture`, Limit: 1},
		{Name: "unchanged", Query: unchanged, Limit: 1},
		{Name: "service", Query: unchanged, Service: serviceKey(5000), Limit: 1},
		{Name: "revision", Query: unchanged + " rev:HEAD", Limit: 1},
		{Name: "symbol", Query: `file:^services/service-05000/main\.go$ sym:callRelationships`, Limit: 10},
		{Name: "ties", Query: `file:^structural/cells/(b000/c00000|b025/c02560|b051/c05120|b076/c07680)/f001\.txt$ T401Fixture`, Limit: 3},
		{Name: "shared", Query: shared, Service: serviceKey(5000), Limit: 5},
		{Name: "overlap", Query: shared, Service: serviceKey(5001), Limit: 5},
	}
}

func (q fullCase) args(repo string) (string, map[string]any) {
	v := url.Values{"q": {q.Query}, "max_matches": {strconv.Itoa(q.Limit)}}
	args := map[string]any{"query": q.Query, "max_matches": q.Limit}
	if q.Service != "" {
		for k, x := range map[string]string{"scope": search.ScopeService, "repository": repo, "service_key": q.Service} {
			v.Set(k, x)
			args[k] = x
		}
	}
	return v.Encode(), args
}

var fullTiePath = regexp.MustCompile(`^structural/cells/(b000/c00000|b025/c02560|b051/c05120|b076/c07680)/f001\.txt$`)

// First document on each of four adjacent structural shards. In addition
// to matching content, these have identical Zoekt document-order bonuses.
var fullEqualPath = regexp.MustCompile(`^structural/cells/(b003/c00319/f103|b004/c00432/f078|b005/c00545/f053|b006/c00658/f028)\.txt$`)

func (q *fullCase) validate(result *search.Result, repo, commit string, b bool) error {
	want := 1
	if q.Name == "ties" || q.Name == "equal" {
		want = 3
	}
	if len(result.Files) != want || result.Stats.FileCount != want || result.Stats.MatchCount != want || result.Scope == nil {
		return fmt.Errorf("expected %d citations with receipts, got %d files, stats=%+v", want, len(result.Files), result.Stats)
	}
	seen := map[string]bool{}
	for _, f := range result.Files {
		if f.Repo != repo || f.Ref != commit || seen[f.Path] || len(f.Chunks) != 1 || len(f.Chunks[0].Ranges) != 1 {
			return fmt.Errorf("invalid citation %s %s %s", f.Repo, f.Ref, f.Path)
		}
		seen[f.Path] = true
		path, needle := unchangedPath, "callRelationships"
		switch q.Name {
		case "root":
			path, needle = "go.mod", "module"
		case "changed":
			path, needle = changedPath, "T401:structural:metadata_reused_go:000000000:a"
			if b {
				needle = "T401:structural:metadata_reused_go:000000000:b"
			}
		case "shared", "overlap":
			path, needle = sharedPath, "FixturePath"
		case "ties", "equal":
			if q.Name == "ties" && !fullTiePath.MatchString(f.Path) || q.Name == "equal" && !fullEqualPath.MatchString(f.Path) {
				return errors.New("tie outside bounded pool")
			}
			path, needle = f.Path, "T401Fixture"
		}
		if f.Path != path || !strings.Contains(f.Chunks[0].Content, needle) {
			return fmt.Errorf("unexpected path or bytes in %s", f.Path)
		}
	}
	if q.Service != "" {
		s := search.ScopeSelector{Kind: search.ScopeService, Repository: repo, ServiceKey: q.Service}
		a := result.Scope.Authority
		if !search.ValidServiceReceipt(s, q.Query, result) || servicequery.ValidateAuthority(*a) != nil ||
			a.Repository != repo || a.RevisionCommit != commit || a.ServiceKey != q.Service || a.PathCount != 5 ||
			a.CurrentCatalogGeneration != a.ActiveCatalogGeneration || a.Status != "current" {
			return errors.New("invalid direct service authority")
		}
	} else if receipt, err := search.AllCodeReceipt(q.Query, result); err != nil || !reflect.DeepEqual(*result.Scope, receipt) {
		return errors.New("invalid all-code receipt")
	}
	return nil
}

type fullSample struct {
	Name     string  `json:"name"`
	Start    float64 `json:"start_seconds"`
	Duration float64 `json:"duration_seconds"`
	Status   int     `json:"http_status"`
	Outcome  string  `json:"outcome"`
	Commit   string  `json:"returned_commit,omitempty"`
}

func (run *combinedScaleRun) sample(ctx context.Context, q fullCase, epoch int, start time.Time) fullSample {
	query, _ := q.args(run.repository)
	before := time.Now()
	status, body, err := run.get(ctx, "/api/search?"+query)
	p := fullSample{Name: q.Name, Start: before.Sub(start).Seconds(), Duration: time.Since(before).Seconds(), Status: status}
	var resp search.Result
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
	case json.Unmarshal(body, &resp) != nil:
		p.Outcome = "decode_error"
	case len(resp.Files) == 0:
		p.Outcome = "empty"
	default:
		p.Commit = resp.Files[0].Ref
		cited := epoch
		p.Outcome = "current"
		if p.Commit != run.plan.Revisions.Physical[epoch-1].ExpectedCommit {
			if epoch == 1 || p.Commit != run.plan.Revisions.Physical[epoch-2].ExpectedCommit {
				p.Outcome = "unexpected_commit"
				return p
			}
			cited--
			p.Outcome = "previous"
		}
		if q.validate(&resp, run.repository, p.Commit, cited == 2) != nil {
			p.Outcome = "invalid"
		}
	}
	return p
}

// Sample all four paths independently of the convergence poll. Do not stop
// after the first exact citation. Count each gap through evidence settlement.
func (r *fullEpoch) monitor(ctx context.Context, run *combinedScaleRun, start time.Time) error {
	if r == nil {
		return nil
	}
	file, err := os.OpenFile(filepath.Join(r.Work, fmt.Sprintf("monitor-%d.jsonl", r.Epoch)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	stop := make(chan struct{})
	epoch := r.Epoch
	probes := fullCases()[:4]
	enc := json.NewEncoder(file)
	// Independent lanes keep a ten-second service wait out of all-code timing.
	var wg sync.WaitGroup
	var mu sync.Mutex
	failures := make([]error, len(probes))
	for i, q := range probes {
		wg.Go(func() {
			for {
				s := run.sample(ctx, q, epoch, start)
				if s.Outcome == "unexpected_commit" || s.Outcome == "invalid" {
					failures[i] = fmt.Errorf("invalid direct probe %+v", s)
					return
				}

				mu.Lock()
				failures[i] = enc.Encode(s)
				mu.Unlock()
				if failures[i] != nil {
					return
				}
				select {
				case <-ctx.Done():
					return
				case <-stop:
					return
				case <-time.After(2 * time.Second):
				}
			}
		})
	}
	r.finish = func() error { close(stop); wg.Wait(); return errors.Join(errors.Join(failures...), file.Close()) }
	return nil
}

func (r *fullEpoch) stop() error {
	if r == nil || r.finish == nil {
		return nil
	}
	finish := r.finish
	r.finish = nil
	return finish()
}

func (r *fullEpoch) catalogCheck() error {
	data, err := os.ReadFile(r.Catalog)
	if err != nil {
		return err
	}
	var catalog servicecatalog.Catalog
	if err := json.Unmarshal(data, &catalog); err != nil {
		return err
	}
	if err := servicecatalogv3.ValidateCatalog(catalog); err != nil {
		return err
	}
	if catalog.Authority.Version != r.Version || len(catalog.Services) != combinedScaleServices ||
		len(catalog.Memberships) != 6*combinedScaleServices || r.ServiceCount != combinedScaleServices || r.CurrentCount != r.ServiceCount ||
		catalog.Services[5000].Key != r.ServiceKey || catalog.Services[5000].DisplayName != r.Renamed {
		return errors.New("incomplete catalog or unexpected renamed service")
	}
	r.ServicePaths = make(map[string][]string)
	for _, index := range []int{5000, 5001} {
		for _, p := range independentServiceQuery(index).Paths {
			r.ServicePaths[serviceKey(index)] = append(r.ServicePaths[serviceKey(index)], p.Path)
		}
		var memberships []servicecatalog.Membership
		for _, m := range catalog.Memberships {
			if m.ServiceKey == serviceKey(index) {
				memberships = append(memberships, m)
			}
		}
		if !slices.Equal(memberships, independentMemberships(index)) {
			return fmt.Errorf("unexpected memberships for service %d", index)
		}
	}
	r.Paths = r.ServicePaths[r.ServiceKey]
	return nil
}

type fullBearer string

func (b fullBearer) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(req)
}

func (r *fullEpoch) references(ctx context.Context, run *combinedScaleRun, ready combinedReadiness, result combinedScaleEpochResult) error {
	r.Renamed = result.RenamedDisplayName
	r.ServiceCount, r.CurrentCount = result.CatalogServiceCount, result.CurrentCount
	r.SearchSeconds, r.EvidenceSeconds, r.CatalogSeconds = ready.SearchSeconds, ready.EvidenceSeconds, ready.CatalogSeconds
	r.Source, r.Observation, r.Extraction = ready.SourceGeneration, ready.ObservationGeneration, ready.ExtractionGeneration
	if r.SearchSeconds == nil || r.EvidenceSeconds == nil || r.CatalogSeconds == nil || result.LiveServiceCount != combinedScaleServices ||
		r.Source == "" || r.Observation == "" || r.Extraction == "" {
		return errors.New("incomplete evidence or service inventory")
	}
	if err := r.catalogCheck(); err != nil {
		return err
	}
	client := sdk.NewClient(&sdk.Implementation{Name: "phebs127", Version: "1"}, nil)
	sess, err := client.Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint:   "http://" + run.listen + "/api/mcp",
		HTTPClient: &http.Client{Transport: fullBearer(run.apiKey), Timeout: time.Minute},
		MaxRetries: -1, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		return err
	}
	defer sess.Close()
	r.Cases = fullCases()
	if r.syncDir != "" {
		r.Cases = append(r.Cases, fullCase{Name: "equal", Query: "file:" + fullEqualPath.String() + " T401Fixture", Limit: 3})
	}
	for i := range r.Cases {
		q := &r.Cases[i]
		if err := q.read(ctx, run, sess, r.Commit, r.Epoch == 2); err != nil {
			return errors.Join(fmt.Errorf("reference %s: %w", q.Name, err), r.publish("failed", time.Time{}, time.Time{}))
		}
	}
	return nil
}

func (q *fullCase) read(ctx context.Context, run *combinedScaleRun, sess *sdk.ClientSession, commit string, b bool) error {
	query, args := q.args(run.repository)
	// A current catalog can precede the independent selected-reader fill.
	// Retry only its explicit warming response, on the same live server.
	warm, cancel := context.WithTimeout(ctx, search.WholeGenerationWarmingTimeout+time.Minute)
	defer cancel()
	for {
		status, data, err := run.get(warm, "/api/search?"+query)
		if err != nil {
			return err
		}
		if status == http.StatusOK {
			if err := json.Unmarshal(data, &q.HTTP); err != nil {
				return err
			}
			break
		}
		var problem struct{ Detail string }
		if q.Service == "" || status != http.StatusConflict || json.Unmarshal(data, &problem) != nil || problem.Detail != search.GenerationRetryDetail {
			return fmt.Errorf("HTTP %d %s", status, problem.Detail)
		}
		combinedScaleLogf("reference %s HTTP 409 selected reader warming", q.Name)
		select {
		case <-warm.Done():
			return warm.Err()
		case <-time.After(2 * time.Second):
		}
	}
	status, data, err := run.get(ctx, "/api/stream_search?"+query)
	if err != nil || status != http.StatusOK {
		return fmt.Errorf("stream HTTP %d: %v", status, err)
	}
	if err := fullStream(data, &q.SSE); err != nil {
		return err
	}
	reply, err := sess.CallTool(ctx, &sdk.CallToolParams{Name: "search_code", Arguments: args})
	if err != nil {
		return err
	}
	if reply.IsError || reply.StructuredContent == nil {
		return fmt.Errorf("search_code failed: %v", reply.Content)
	}
	raw, err := json.Marshal(reply.StructuredContent)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &q.MCP); err != nil {
		return err
	}
	for transport, res := range map[string]*search.Result{"http": &q.HTTP, "mcp": &q.MCP, "sse": &q.SSE} {
		if err := q.validate(res, run.repository, commit, b); err != nil {
			return fmt.Errorf("%s: %w", transport, err)
		}
	}
	// Ranked results must agree exactly. A capped progressive stream can
	// emit a different valid subset of the four equal-content candidates.
	h, m, s := q.HTTP, q.MCP, q.SSE
	h.Stats.DurationMS, m.Stats.DurationMS, s.Stats.DurationMS = 0, 0, 0
	if !reflect.DeepEqual(h, m) || q.Name != "ties" && q.Name != "equal" && !reflect.DeepEqual(h, s) {
		return errors.New("direct transport parity mismatch")
	}
	return nil
}

func fullStream(data []byte, result *search.Result) error {
	done := false
	for frame := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n\n") {
		event, payload, ok := strings.Cut(frame, "\ndata: ")
		if !ok || done {
			return errors.New("malformed SSE frame")
		}
		switch event {
		case "event: results":
			var batch search.Result
			if result.Scope != nil || json.Unmarshal([]byte(payload), &batch) != nil || len(batch.Files) == 0 {
				return errors.New("empty or late SSE batch")
			}
			result.Files = append(result.Files, batch.Files...)
		case "event: scope":
			if result.Scope != nil || json.Unmarshal([]byte(payload), &result.Scope) != nil || result.Scope == nil {
				return errors.New("duplicate or invalid SSE scope")
			}
		case "event: done":
			if result.Scope == nil || json.Unmarshal([]byte(payload), &result.Stats) != nil {
				return errors.New("missing SSE scope or invalid stats")
			}
			done = true
		default:
			return fmt.Errorf("unexpected SSE frame %q", event)
		}
	}
	if !done {
		return errors.New("truncated SSE response")
	}
	return nil
}
