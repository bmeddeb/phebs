package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
)

const revisionRepo = "github.com/foo/bar"

func revisionRequest(t *testing.T, h http.Handler, repo, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, api.RepoRevisionsPath+"?repo="+url.QueryEscape(repo), nil)
	if body != "" {
		req = httptest.NewRequest(http.MethodPost, api.RepoRevisionsPath+"/preview", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	return checkRevisionResponse(t, h, req, want)
}

func saveRevisions(t *testing.T, h http.Handler, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, api.RepoRevisionsPath+"/save", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return checkRevisionResponse(t, h, req, want)
}

func checkRevisionResponse(t *testing.T, h http.Handler, req *http.Request, want int) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != want {
		t.Fatalf("%s %s: got %d, want %d: %.300s", req.Method, req.URL, w.Code, want, w.Body)
	}
	if want == http.StatusOK && w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("configuration response must not be cached")
	}
	return w
}

type revisionStore struct {
	fakeStore
	repo store.Repo
}

func (s *revisionStore) GetRepo(context.Context, string) (*store.Repo, error) {
	if s.repo.Name == "" {
		return nil, store.ErrNotFound
	}
	return &s.repo, nil
}

func TestRepoRevisionsGuards(t *testing.T) {
	admin := func(context.Context) bool { return true }
	for _, tc := range []struct {
		name   string
		admin  func(context.Context) bool
		st     store.Store
		hidden bool
		want   int
	}{
		{"no authorizer", nil, &fakeStore{}, false, 403},
		{"non-admin", func(context.Context) bool { return false }, &fakeStore{}, false, 403},
		{"hidden", admin, &fakeStore{}, true, 404},
		{"missing", admin, &revisionStore{}, false, 404},
		{"different identity", admin, &revisionStore{repo: store.Repo{Name: "github.com/other/bar"}}, false, 404},
		{"deleting", admin, &revisionStore{repo: store.Repo{Name: revisionRepo, Deleting: true}}, false, 404},
		{"store failed", admin, &faultSearchStore{}, false, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := api.New(api.Options{
				Store: tc.st, IsAdmin: tc.admin,
				Visible: func(context.Context) func(store.Repo) bool { return func(store.Repo) bool { return !tc.hidden } },
				RepoRevisionsSource: func(string) (uint64, map[string]string) {
					t.Fatal("accessed snapshot before checking permissions and repository")
					return 0, nil
				},
			})
			revisionRequest(t, h, revisionRepo, "", tc.want)
			revisionRequest(t, h, revisionRepo, `{"repo":"github.com/foo/bar","version":1,"revisions":[]}`, tc.want)
			saveRevisions(t, h, `{"repo":"github.com/foo/bar","version":1,"edit_token":"one","revisions":[]}`, tc.want)
		})
	}
	h := api.New(api.Options{Store: &fakeStore{}, IsAdmin: admin})
	revisionRequest(t, h, revisionRepo, "", 503)
	revisionRequest(t, h, revisionRepo, `{"repo":"github.com/foo/bar","version":1,"revisions":[]}`, 503)
}

func TestRepoRevisionsPreview(t *testing.T) {
	st := &fakeStore{}
	admin := true
	active := map[string]string{"z": "refs/heads/z", "a": "refs/tags/v1"}
	var audit []store.AuditEvent
	h := api.New(api.Options{
		Store: st, IsAdmin: func(context.Context) bool { return admin },
		RepoRevisionsSource: func(repo string) (uint64, map[string]string) {
			if repo != revisionRepo {
				t.Fatalf("read another repo %q", repo)
			}
			return 3, active
		},
		AuditRecord: func(_ context.Context, e store.AuditEvent) { audit = append(audit, e) },
	})
	read := func() api.RepoRevisions {
		t.Helper()
		var out api.RepoRevisions
		w := revisionRequest(t, h, revisionRepo, "", 200)
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	want := []api.RevisionMapping{{Selector: "a", Ref: "refs/tags/v1"}, {Selector: "z", Ref: "refs/heads/z"}}
	if got := read(); got.Repo != revisionRepo || got.Version != 3 || !slices.Equal(got.Revisions, want) {
		t.Fatalf("unexpected configured revisions: %+v", got)
	}
	const body = `{"repo":"github.com/foo/bar","version":3,"revisions":[{"selector":"true","ref":"refs/tags/v1#ok"},{"selector":"0","ref":"refs/heads/release/1"}]}`
	w := revisionRequest(t, h, revisionRepo, body, 200)
	var preview api.RevisionPreview
	if err := json.Unmarshal(w.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.Repo != revisionRepo || preview.Version != 3 || !strings.HasPrefix(preview.YAML, "  ") {
		t.Fatalf("wrong preview: %+v", preview)
	}
	cfg, err := config.Parse([]byte("revisions:\n" + preview.YAML))
	if err != nil || len(cfg.Revisions) != 1 || !maps.Equal(cfg.Revisions[revisionRepo], map[string]string{"true": "refs/tags/v1#ok", "0": "refs/heads/release/1"}) {
		t.Fatalf("invalid YAML fragment %q, err=%v", preview.YAML, err)
	}
	if len(audit) != 1 || audit[0].Target != revisionRepo || audit[0].Action != "preview-repo-revisions" || audit[0].Status != 200 {
		t.Fatalf("unexpected audit trail: %+v", audit)
	}
	w = revisionRequest(t, h, revisionRepo, `{"repo":"github.com/foo/bar","version":3,"revisions":[]}`, 200)
	if !strings.Contains(w.Body.String(), `"yaml":""`) {
		t.Fatalf("expected empty removal fragment: %s", w.Body)
	}
	if !slices.Equal(read().Revisions, want) || len(st.enqueued) > 0 || len(st.cleared) > 0 {
		t.Fatal("preview changed repository state")
	}
	active = nil
	if got := read(); got.Revisions == nil || len(got.Revisions) != 0 {
		t.Fatalf("HEAD-only result must be an empty array: %+v", got)
	}
	admin = false
	revisionRequest(t, h, revisionRepo, body, 403)
}

func TestRepoRevisionsDraftValidation(t *testing.T) {
	h := api.New(api.Options{
		Store: &fakeStore{}, IsAdmin: func(context.Context) bool { return true },
		RepoRevisionsSource: func(string) (uint64, map[string]string) { return 3, nil },
		RevisionEditToken:   func(string, uint64) string { return "current" },
		SaveRepoRevisions: func(context.Context, string, uint64, string, map[string]string) (api.RevisionSaveResult, error) {
			t.Fatal("invalid draft reached the writer")
			return api.RevisionSaveResult{}, nil
		},
	})
	const prefix = `{"repo":"github.com/foo/bar","version":3,"revisions":`
	const first = `{"selector":"a","ref":"refs/tags/v1"}`
	for _, tc := range []struct {
		name, body string
		want       int
		detail     string
	}{
		{"stale", `{"repo":"github.com/foo/bar","version":2,"revisions":[]}`, 409, "configuration changed"},
		{"missing array", `{"repo":"github.com/foo/bar","version":3}`, 422, ""},
		{"null array", prefix + `null}`, 422, ""},
		{"malformed", prefix, 400, ""},
		{"missing version", `{"repo":"github.com/foo/bar","revisions":[]}`, 422, ""},
		{"unsafe repository", `{"repo":"../foo","version":3,"revisions":[]}`, 400, "invalid repository"},
		{"selector reused", prefix + "[" + first + `,{"selector":"a","ref":"refs/heads/b"}]}`, 422, "unique"},
		{"ref reused", prefix + "[" + first + `,{"selector":"b","ref":"refs/tags/v1"}]}`, 422, "same ref"},
		{"HEAD", prefix + `[{"selector":"HEAD","ref":"refs/heads/main"}]}`, 422, "HEAD is reserved"},
		{"bad selector", prefix + `[{"selector":"a//x","ref":"refs/tags/v1"}]}`, 422, "bare rev"},
		{"bad ref", prefix + `[{"selector":"a","ref":"refs/heads/../b"}]}`, 422, "canonical"},
		{"too large", prefix + `[{"selector":"a","ref":"refs/tags/` + strings.Repeat("x", 64<<10) + `"}]}`, 413, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := revisionRequest(t, h, revisionRepo, tc.body, tc.want)
			if !strings.Contains(w.Body.String(), tc.detail) {
				t.Fatalf("want %q in %s", tc.detail, w.Body)
			}
			saveBody := strings.Replace(tc.body, "{", `{"edit_token":"current",`, 1)
			w = saveRevisions(t, h, saveBody, tc.want)
			if !strings.Contains(w.Body.String(), tc.detail) {
				t.Fatalf("want %q in %s", tc.detail, w.Body)
			}
		})
	}
	revisionRequest(t, h, "../foo", "", 400)
	saveRevisions(t, h, prefix+`[]}`, 422)
	saveRevisions(t, h, prefix+`[],"edit_token":""}`, 422)
	saveRevisions(t, h, prefix+`[],"edit_token":"other-server"}`, 409)
}

func TestRepoRevisionsSave(t *testing.T) {
	const draft = `{"repo":"github.com/foo/bar","version":1,"edit_token":"edit-1","revisions":[{"selector":"z","ref":"refs/heads/release"},{"selector":"a","ref":"refs/tags/v1"}]}`
	const remove = `{"repo":"github.com/foo/bar","version":2,"edit_token":"edit-2","revisions":[]}`
	var audit []store.AuditEvent
	var active map[string]string
	generation := uint64(1)
	managed, admin := false, true
	h := api.New(api.Options{
		Store: &fakeStore{}, IsAdmin: func(context.Context) bool { return admin },
		RepoRevisionsSource: func(string) (uint64, map[string]string) { return generation, active },
		RevisionEditToken: func(repo string, version uint64) string {
			if !managed || repo != revisionRepo {
				return ""
			}
			return fmt.Sprintf("edit-%d", version)
		},
		SaveRepoRevisions: func(_ context.Context, repo string, version uint64, token string, refs map[string]string) (api.RevisionSaveResult, error) {
			if !admin || !managed || repo != revisionRepo || version != generation || token != fmt.Sprintf("edit-%d", version) {
				t.Fatal("unexpected revision save")
			}
			active = refs
			generation++
			return api.RevisionSaveResult{Version: generation, Scheduling: "deferred", DurabilityUncertain: true}, nil
		},
		AuditRecord: func(_ context.Context, event store.AuditEvent) { audit = append(audit, event) },
	})
	read := func() *httptest.ResponseRecorder { return revisionRequest(t, h, revisionRepo, "", 200) }
	if strings.Contains(read().Body.String(), "edit_token") {
		t.Fatal("YAML-only repository advertised an edit token")
	}
	saveRevisions(t, h, draft, 403)
	managed = true
	if !strings.Contains(read().Body.String(), `"edit_token":"edit-1"`) {
		t.Fatal("missing edit token")
	}
	admin = false
	saveRevisions(t, h, draft, 403)
	admin = true
	var saved api.SavedRepoRevisions
	w := saveRevisions(t, h, draft, 200)
	if err := json.Unmarshal(w.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	want := []api.RevisionMapping{{Selector: "a", Ref: "refs/tags/v1"}, {Selector: "z", Ref: "refs/heads/release"}}
	if saved.Repo != revisionRepo || saved.Version != 2 || saved.EditToken != "edit-2" || saved.Scheduling != "deferred" ||
		!saved.DurabilityUncertain || !slices.Equal(saved.Revisions, want) {
		t.Fatalf("wrong save result: %+v", saved)
	}
	if len(audit) != 3 || audit[2].Target != revisionRepo || audit[2].Action != "save-repo-revisions" || audit[2].Status != 200 {
		t.Fatalf("unexpected audit events: %+v", audit)
	}
	saveRevisions(t, h, draft, 409)
	w = saveRevisions(t, h, remove, 200)
	if len(active) > 0 || generation != 3 || !strings.Contains(w.Body.String(), `"revisions":[]`) {
		t.Fatalf("failed to restore HEAD-only configuration: %s", w.Body)
	}
}

func TestRepoRevisionsSaveRefusals(t *testing.T) {
	const body = `{"repo":"github.com/foo/bar","version":1,"edit_token":"current","revisions":[]}`
	var refusal error
	opts := api.Options{
		Store: &fakeStore{}, IsAdmin: func(context.Context) bool { return true },
		RepoRevisionsSource: func(string) (uint64, map[string]string) { return 1, nil },
		RevisionEditToken:   func(string, uint64) string { return "current" },
	}
	saveRevisions(t, api.New(opts), body, 403)
	opts.SaveRepoRevisions = func(context.Context, string, uint64, string, map[string]string) (api.RevisionSaveResult, error) {
		return api.RevisionSaveResult{}, fmt.Errorf("private path: %w", refusal)
	}
	h := api.New(opts)
	for _, tc := range []struct {
		err  error
		want int
	}{
		{api.ErrRevisionConflict, 409},
		{api.ErrRevisionForbidden, 403},
		{api.ErrRevisionCapacity, 422},
		{context.DeadlineExceeded, 503},
	} {
		refusal = tc.err
		w := saveRevisions(t, h, body, tc.want)
		if strings.Contains(w.Body.String(), "private path") {
			t.Fatal("save error exposed private information")
		}
	}
}

func TestRepoRevisionsYAMLKeysAndLimit(t *testing.T) {
	// A literal merge key, numeric selectors and special characters in Git
	// tags must round-trip as strings alongside unrelated configuration.
	const repo = "<<"
	h := api.New(api.Options{
		Store: &revisionStore{repo: store.Repo{Name: repo}}, IsAdmin: func(context.Context) bool { return true },
		RepoRevisionsSource: func(string) (uint64, map[string]string) { return 1, nil },
	})
	want := make(map[string]string)
	draft := api.RepoRevisions{Repo: repo, Version: 1}
	for i := range config.MaxIndexedRevisions {
		selector, ref := fmt.Sprint(i), fmt.Sprintf("refs/tags/v%d#β\"test", i)
		want[selector] = ref
		draft.Revisions = append(draft.Revisions, api.RevisionMapping{Selector: selector, Ref: ref})
		if i < config.MaxIndexedRevisions-2 {
			continue
		}
		body, err := json.Marshal(draft)
		if err != nil {
			t.Fatal(err)
		}
		if i == config.MaxIndexedRevisions-1 {
			revisionRequest(t, h, repo, string(body), 422)
			break
		}
		w := revisionRequest(t, h, repo, string(body), 200)
		var preview api.RevisionPreview
		if err := json.Unmarshal(w.Body.Bytes(), &preview); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Parse([]byte("revisions:\n  elsewhere: {stable: refs/heads/main}\n" + preview.YAML))
		if err != nil || len(cfg.Revisions) != 2 || !maps.Equal(cfg.Revisions[repo], want) || cfg.Revisions["elsewhere"]["stable"] != "refs/heads/main" {
			t.Fatalf("failed to round-trip %q: %v", preview.YAML, err)
		}
	}
}
