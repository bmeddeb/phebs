//go:build linux && phebs_p6_full

package p6a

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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/servicequery"
)

type fullGeneration struct {
	cp       *fullCheckpoint
	root     string
	bindings map[[2]string]servicequery.Authority
	paths    map[string][]string
}

type comparisonEpoch struct {
	Epoch                                      int
	Mode, Commit, Bare, Repo, Version, Renamed string
	Start                                      int64               `json:"start_ns"`
	Import                                     int64               `json:"import_ns"`
	ServicePaths                               map[string][]string `json:"service_paths"`
	ServiceCount                               int                 `json:"service_count"`
	CurrentCount                               int                 `json:"current_count"`
	Source                                     string              `json:"source_generation"`
	Observation                                string              `json:"observation_generation"`
	Extraction                                 string              `json:"extraction_generation"`
	Cases                                      []comparisonCase
}
type comparisonCase struct {
	Name, Query, Service string
	Limit                int
	HTTP, MCP, SSE       search.Result
}

const fullMain = "services/service-05000/main.go"

var comparisonProbes = []comparisonCase{
	{Name: "root", Query: `file:^go\.mod$ module`, Limit: 1},
	{Name: "changed", Query: `file:^structural/cells/b000/c00000/f000\.go$ T401Fixture`, Limit: 1},
	{Name: "unchanged", Query: `file:^services/service-05000/main\.go$ callRelationships`, Limit: 1},
	{Name: "service", Query: `file:^services/service-05000/main\.go$ callRelationships`, Service: "svc.load-05000", Limit: 1},
}

type comparisonSample struct {
	Name     string  `json:"name"`
	Start    float64 `json:"start_seconds"`
	Duration float64 `json:"duration_seconds"`
	Status   int     `json:"http_status"`
	Outcome  string  `json:"outcome"`
	Commit   string  `json:"returned_commit,omitempty"`
}

func (q comparisonCase) valid(repo, commit string, r *search.Result) bool {
	if r == nil || r.Scope == nil || len(r.Files) == 0 || len(r.Files) > q.Limit || r.Stats.FileCount != len(r.Files) || r.Stats.MatchCount != len(r.Files) {
		return false
	}
	for _, f := range r.Files {
		if f.Repo != repo || f.Ref != commit || len(f.Chunks) != 1 || len(f.Chunks[0].Ranges) != 1 {
			return false
		}
		path, text := fullMain, "callRelationships"
		switch q.Name {
		case "root":
			path, text = "go.mod", "module"
		case "changed":
			path, text = fullChangedPath, "000000000:a"
			if commit == fullHistory[1].commit {
				text = "000000000:b"
			}
		case "shared", "overlap":
			path, text = "shared/group-0250/library.go", "FixturePath"
		case "ties", "equal":
			path, text = f.Path, "T401Fixture"
		}
		if f.Path != path || !strings.Contains(f.Chunks[0].Content, text) {
			return false
		}
	}
	if q.Service == "" {
		a, err := search.AllCodeReceipt(q.Query, r)
		return err == nil && reflect.DeepEqual(a, *r.Scope)
	}
	selector := search.ScopeSelector{Kind: search.ScopeService, Repository: repo, ServiceKey: q.Service}
	a := r.Scope.Authority
	return search.ValidServiceReceipt(selector, q.Query, r) && servicequery.ValidatePartitionAuthority(*a) == nil &&
		a.RevisionCommit == commit && a.ServiceKey == q.Service && a.Repository == repo && a.PathCount == 5 && a.Status == "current"
}
func (q comparisonCase) probe(ctx context.Context, p parityClient, m comparisonEpoch, origin time.Time) (s comparisonSample) {
	before := time.Now()
	s = comparisonSample{Name: q.Name, Start: before.Sub(origin).Seconds(), Outcome: "request_error"}
	defer func() { s.Duration = time.Since(before).Seconds() }()
	u := url.Values{"q": {q.Query}, "max_matches": {"1"}}
	if q.Service != "" {
		u.Set("scope", search.ScopeService)
		u.Set("repository", m.Repo)
		u.Set("service_key", q.Service)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", p.web.URL+"/api/search?"+u.Encode(), nil)
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer test-key")
	resp, err := p.web.Client().Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			s.Outcome = "timeout"
		}
		return
	}
	defer func() { _ = resp.Body.Close() }()
	s.Status = resp.StatusCode
	dec := json.NewDecoder(resp.Body)
	if s.Status != 200 {
		s.Outcome = "http_error"
		var problem struct{ Detail string }
		if s.Status == 409 && dec.Decode(&problem) == nil && problem.Detail == search.GenerationRetryDetail {
			s.Outcome = "warming"
		}
		return
	}
	var r search.Result
	if dec.Decode(&r) != nil {
		s.Outcome = "decode_error"
		return
	}
	if len(r.Files) == 0 {
		s.Outcome = "empty"
		return
	}
	s.Commit = r.Files[0].Ref
	switch {
	case s.Commit == m.Commit:
		s.Outcome = "current"
	case m.Mode == "continuous" && m.Epoch > 1 && s.Commit == fullHistory[m.Epoch-2].commit:
		s.Outcome = "previous"
	default:
		s.Outcome = "unexpected_commit"
		return
	}
	if !q.valid(m.Repo, s.Commit, &r) {
		s.Outcome = "invalid"
	}
	return
}

// Keep probing the published view while its successor builds, including
// the interval where only the preceding service binding is available.
func startComparisonMonitor(ctx context.Context, t *testing.T, p parityClient, m comparisonEpoch, dir string, origin time.Time, cancel context.CancelFunc) func() error {
	f, err := os.OpenFile(filepath.Join(dir, fmt.Sprintf("monitor-%d.jsonl", m.Epoch)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	must(t, err)
	stop := make(chan struct{})
	probes := comparisonProbes
	enc := json.NewEncoder(f)
	// Independent lanes keep a ten-second service wait out of all-code timing.
	var wg sync.WaitGroup
	var mu sync.Mutex
	failures := make([]error, len(probes))
	for i, q := range probes {
		wg.Go(func() {
			for {
				s := q.probe(ctx, p, m, origin)
				if s.Status == 200 && s.Outcome != "current" && s.Outcome != "previous" {
					failures[i] = fmt.Errorf("bad successful probe %+v", s)
					cancel()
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
	return func() error { close(stop); wg.Wait(); return errors.Join(errors.Join(failures...), f.Close()) }
}
func (g *fullGeneration) bind(m comparisonEpoch) (*fullGeneration, error) {
	if m.ServiceCount != 10000 || m.CurrentCount != 10000 || m.Renamed != []string{"svc.load-05000", "svc.load-05000-b", "svc.load-05000"}[m.Epoch-1] ||
		m.Source == "" || m.Observation == "" || m.Extraction == "" || len(m.Cases) != 10 || m.Commit != g.cp.Plan.Commit || m.Repo != g.cp.Repo {
		return nil, errors.New("incomplete evidence or catalog")
	}
	next := &fullGeneration{cp: g.cp, root: g.root, paths: m.ServicePaths, bindings: map[[2]string]servicequery.Authority{}}
	for i, q := range m.Cases {
		if i < 4 {
			w := comparisonProbes[i]
			if q.Name != w.Name || q.Query != w.Query || q.Service != w.Service || q.Limit != w.Limit {
				return nil, errors.New("probe mismatch")
			}
		}
		if q.Service == "" {
			continue
		}
		if q.HTTP.Scope == nil || q.HTTP.Scope.Authority == nil {
			return nil, errors.New("missing authority")
		}
		a, err := servicequery.FullPartition(*q.HTTP.Scope.Authority, m.Repo, q.Service, m.Commit, m.Source, q.Query, g.root, m.ServicePaths[q.Service])
		if err != nil {
			return nil, err
		}
		next.bindings[[2]string{q.Service, q.Query}] = a
	}
	if len(next.bindings) != 3 {
		return nil, errors.New("missing service case")
	}
	return next, nil
}
func compareFullResults(t *testing.T, p parityClient, m comparisonEpoch, path string) {
	t.Helper()
	var out []comparisonCase
	for _, q := range m.Cases {
		ask := parityCase{expr: q.Query, limit: q.Limit}
		p.serviceKey = q.Service
		if q.Service != "" {
			ask.service = m.Repo
		}
		got := comparisonCase{Name: q.Name, Service: q.Service, Query: q.Query, Limit: q.Limit}
		got.HTTP = p.query(t, ask, "HTTP")
		got.MCP = p.query(t, ask, "MCP")
		got.SSE = p.query(t, ask, "SSE")
		out = append(out, got)
		must(t, fullWrite(path, out))
		for method, r := range map[string]search.Result{"HTTP": got.HTTP, "MCP": got.MCP, "SSE": got.SSE} {
			if !q.valid(m.Repo, m.Commit, &r) || !reflect.DeepEqual(q.HTTP.Files, r.Files) || !reflect.DeepEqual(got.HTTP.Scope, r.Scope) {
				t.Fatalf("epoch %d %s %s citation, rank or scope mismatch (see %s)", m.Epoch, q.Name, method, path)
			}
		}
	}
}
func checkFullDenial(t *testing.T, v *fullView) {
	t.Helper()
	// Use a separate view so a deliberate revocation cannot count as an
	// outage in the live user's sample stream.
	view := &fullView{current: v.current, service: v.service, peers: v.peers}
	s := search.ScopeSelector{Kind: search.ScopeAllCode}
	opts := search.Options{MaxMatches: 1}
	expr := comparisonProbes[0].Query
	sent := 0
	st, r, err := view.StreamScoped(t.Context(), s, expr, opts, func(*search.Result) { sent++; view.denied.Store(true) })
	if err == nil || sent != 1 || r != nil || st != nil {
		t.Fatal("late revocation completed a stream")
	}
	if got, err := view.SearchScoped(t.Context(), s, expr, opts); got != nil || err == nil {
		t.Fatal("denied query returned results")
	}
	view.denied.Store(false)
	if got, err := view.SearchScoped(t.Context(), s, expr+" rev:invalid", opts); got != nil || err == nil {
		t.Fatal("unsupported revision accepted")
	}
}
