package p6a

import (
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/bmeddeb/phebs/internal/api"
	phebsmcp "github.com/bmeddeb/phebs/internal/mcp"
	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/servicequery"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Exercise both layouts through the same HTTP and MCP handlers. The harness
// supplies an already authenticated view, as it does for the load probe.
type parityClient struct {
	web        *httptest.Server
	agent      *sdk.ClientSession
	serviceKey string
}

func newParityClient(t *testing.T, ui, agent search.ScopedSearcher) parityClient {
	t.Helper()
	srv := phebsmcp.NewServer(phebsmcp.Options{Version: "p6a", ScopedSearch: agent})
	serverWire, clientWire := sdk.NewInMemoryTransports()
	serverSession, err := srv.Connect(t.Context(), serverWire, nil)
	must(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })
	client := sdk.NewClient(&sdk.Implementation{Name: "p6a", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), clientWire, nil)
	must(t, err)
	t.Cleanup(func() { _ = session.Close() })
	web := httptest.NewServer(api.New(api.Options{Version: "p6a", APIKey: "test-key", ScopedSearch: ui}))
	t.Cleanup(web.Close)
	return parityClient{web: web, agent: session}
}

type parityCase struct {
	expr         string
	limit, count int
	service      string
}

func (p parityClient) query(t *testing.T, q parityCase, transport string) search.Result {
	t.Helper()
	values := url.Values{"q": {q.expr}, "max_matches": {strconv.Itoa(q.limit)}}
	args := map[string]any{"query": q.expr, "max_matches": q.limit}
	if q.service != "" {
		for k, v := range map[string]string{"scope": search.ScopeService, "repository": q.service, "service_key": cmp.Or(p.serviceKey, "orders")} {
			values.Set(k, v)
			args[k] = v
		}
	}
	var result search.Result
	if transport == "MCP" {
		reply, err := p.agent.CallTool(t.Context(), &sdk.CallToolParams{Name: "search_code", Arguments: args})
		must(t, err)
		if reply.IsError || reply.StructuredContent == nil {
			t.Fatalf("search_code failed: %+v", reply.Content)
		}
		data, err := json.Marshal(reply.StructuredContent)
		must(t, err)
		must(t, json.Unmarshal(data, &result))
		return result
	}
	path := "/api/search"
	if transport == "SSE" {
		path = "/api/stream_search"
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, p.web.URL+path+"?"+values.Encode(), nil)
	must(t, err)
	req.Header.Set("Authorization", "Bearer test-key")
	resp, err := p.web.Client().Do(req)
	must(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	must(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("search failed: %d %s", resp.StatusCode, body)
	}
	if transport != "SSE" {
		must(t, json.Unmarshal(body, &result))
		return result
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatal("missing event stream")
	}
	done := false
	for frame := range strings.SplitSeq(strings.TrimSpace(string(body)), "\n\n") {
		event, data, ok := strings.Cut(frame, "\ndata: ")
		if !ok || done {
			t.Fatalf("invalid SSE frame %q", event)
		}
		switch event {
		case "event: results":
			var batch search.Result
			must(t, json.Unmarshal([]byte(data), &batch))
			if result.Scope != nil || len(batch.Files) == 0 {
				t.Fatal("late or empty batch")
			}
			result.Files = append(result.Files, batch.Files...)
		case "event: scope":
			if result.Scope != nil {
				t.Fatal("duplicate scope")
			}
			must(t, json.Unmarshal([]byte(data), &result.Scope))
		case "event: done":
			if result.Scope == nil {
				t.Fatal("done before scope")
			}
			must(t, json.Unmarshal([]byte(data), &result.Stats))
			done = true
		default:
			t.Fatalf("unexpected SSE event %s: %s", event, data)
		}
	}
	if !done {
		t.Fatal("truncated stream")
	}
	return result
}

func (q parityCase) check(t *testing.T, f *corpus, result *search.Result, restricted bool) {
	t.Helper()
	if len(result.Files) != q.count || result.Stats.FileCount != q.count || result.Stats.MatchCount != q.count ||
		result.Scope == nil || result.Scope.ResultFiles != q.count || result.Scope.ResultMatches != q.count || result.Scope.Digest == "" {
		t.Fatalf("%s: files=%d stats=%+v scope=%+v, want %d", q.expr, len(result.Files), result.Stats, result.Scope, q.count)
	}
	result.Stats.DurationMS = 0
	expected := map[string]string{}
	for i, src := range f.sources {
		if restricted && i != 0 {
			continue
		}
		expected[src.Repo] = src.Head
		if strings.Contains(q.expr, "rev:stable") {
			expected[src.Repo] = src.Commits["stable"]
		}
	}
	seen := map[string]bool{}
	for _, file := range result.Files {
		key := file.Repo + "\x00" + file.Path
		if strings.HasPrefix(q.expr, "updatedToken") && file.Path != "000.txt" {
			t.Fatalf("updated query returned unrelated path %q", file.Path)
		}
		if expected[file.Repo] == "" || file.Ref != expected[file.Repo] || seen[key] || len(file.Chunks) != 1 ||
			!strings.Contains(file.Chunks[0].Content, strings.TrimPrefix(strings.Fields(q.expr)[0], "sym:")) {
			t.Fatalf("invalid or duplicate citation: %+v", file)
		}
		seen[key] = true
	}
	if q.service != "" {
		s := result.Scope
		if result.Files[0].Path != "000.txt" || s.Authority == nil || s.ServiceKey != "orders" || s.Repository != q.service ||
			s.Authority.RevisionCommit != expected[q.service] || s.Authority.PathCount != 1 ||
			s.Authority.CurrentCatalogGeneration != s.Authority.ActiveCatalogGeneration || s.ServiceStatus != "current" {
			t.Fatalf("wrong service binding: %+v", s)
		}
		must(t, servicequery.ValidateAuthority(*s.Authority))
		return
	}
	want, err := search.AllCodeReceipt(q.expr, result)
	must(t, err)
	if !reflect.DeepEqual(*result.Scope, want) {
		t.Fatal("receipt does not cover exactly the emitted citations")
	}
}

// HTTP and MCP are ranked. SSE is progressive, so a capped stream can
// finish with a different subset. Without truncation, require the complete
// stream (including each chunk and citation) to match the ranked response.
func (p parityClient) compareTransports(t *testing.T, f *corpus, q parityCase, restricted bool) search.Result {
	t.Helper()
	return p.compareResponses(t, q, func(r *search.Result) { q.check(t, f, r, restricted) })
}

func (p parityClient) compareResponses(t *testing.T, q parityCase, check func(*search.Result)) search.Result {
	t.Helper()
	query := func(transport string) search.Result {
		t.Helper()
		r := p.query(t, q, transport)
		check(&r)
		return r
	}
	httpResult := query("HTTP")
	if mcpResult := query("MCP"); !reflect.DeepEqual(httpResult, mcpResult) {
		t.Fatal("ranked HTTP and MCP results differ")
	}
	stream := query("SSE")
	if q.count < q.limit {
		want := slices.Clone(httpResult.Files)
		order := func(a, b search.FileResult) int {
			return cmp.Or(cmp.Compare(a.Repo, b.Repo), cmp.Compare(a.Path, b.Path))
		}
		slices.SortFunc(want, order)
		slices.SortFunc(stream.Files, order)
		if !reflect.DeepEqual(stream.Scope, httpResult.Scope) ||
			!slices.EqualFunc(want, stream.Files, func(a, b search.FileResult) bool { return reflect.DeepEqual(a, b) }) {
			t.Fatal("SSE citations, contents or scope differ from HTTP")
		}
	}
	// An operator catalog binds its absolute fixture path. Both that
	// path and the physical shard identity can differ across hosts. Only
	// after checking each layout's own authority and all three transports,
	// remove those digests and the dependent hashes from the comparison.
	if a := httpResult.Scope.Authority; a != nil {
		a.CurrentCatalogGeneration, a.ActiveCatalogGeneration = "", ""
		a.ServiceStateDigest, a.StateSummaryDigest, a.RepositorySearchGeneration = "", "", ""
		a.Digest, httpResult.Scope.Digest = "", ""
	}
	return httpResult
}

func checkParity(t *testing.T, f *corpus, direct *directServer, c *Coordinator) {
	t.Helper()
	repo, err := direct.st.GetRepo(t.Context(), f.sources[0].Repo)
	must(t, err)
	service := directService(t, direct.root, *repo, f.sources[0].Catalog)
	limited := newDirect(t, direct.root, direct.binary, direct.origins, direct.st, []string{restrictedID})
	defer limited.Close()
	baseline := newParityClient(t, direct, direct)
	fleet := newParityClient(t, c.View(readerID, false), c.View(readerID, true))
	orders := newParityClient(t, service, service)
	narrow := newParityClient(t, limited, limited)
	restrictedFleet := newParityClient(t, c.View(restrictedID, false), c.View(restrictedID, true))
	for _, tc := range []struct {
		name       string
		q          parityCase
		restricted bool
	}{
		{"all", parityCase{"sharedNeedle", 500, 257, ""}, false},
		{"ties", parityCase{"updatedToken", 3, 3, ""}, false},
		{"filter", parityCase{"updatedToken repo:p6/r[13]", 10, 2, ""}, false},
		{"fork", parityCase{"updatedToken fork:yes", 10, 1, ""}, false},
		{"revision", parityCase{"initialToken rev:stable", 10, 8, ""}, false},
		{"empty", parityCase{"absentToken", 10, 0, ""}, false},
		{"orders", parityCase{"sharedNeedle", 10, 1, repo.Name}, false},
		{"restricted", parityCase{"sharedNeedle", 10, 2, ""}, true},
		{"hidden", parityCase{"updatedToken repo:p6/r1", 10, 0, ""}, true},
		{"revoked", parityCase{"sharedNeedle", 10, 0, ""}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			left, right := baseline, fleet
			if tc.q.service != "" {
				left = orders
			}
			if tc.restricted {
				left, right = narrow, restrictedFleet
			}
			if tc.name == "revoked" {
				for _, st := range []Catalog{direct.st, c.st} {
					must(t, st.SetRepoPermissions(t.Context(), repo.Name, []string{readerID}))
					defer func() { must(t, st.SetRepoPermissions(t.Context(), repo.Name, []string{readerID, restrictedID})) }()
				}
			}
			want := left.compareTransports(t, f, tc.q, tc.restricted)
			got := right.compareTransports(t, f, tc.q, tc.restricted)
			for i, a := range want.Files {
				if b := got.Files[i]; !reflect.DeepEqual(a, b) {
					t.Fatalf("rank %d: direct %+v distributed %+v", i, a, b)
				}
			}
			if !reflect.DeepEqual(want.Scope, got.Scope) {
				t.Fatalf("scopes differ: direct %+v distributed %+v", want.Scope, got.Scope)
			}
		})
	}
}
