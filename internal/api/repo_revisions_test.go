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

func (s *revisionStore) GetRepo(_ context.Context, name string) (*store.Repo, error) {
	if s.repo.Name != name {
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

func TestRepoRevisionsPreviewValidation(t *testing.T) {
	h := api.New(api.Options{
		Store: &fakeStore{}, IsAdmin: func(context.Context) bool { return true },
		RepoRevisionsSource: func(string) (uint64, map[string]string) { return 3, nil },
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
		})
	}
	revisionRequest(t, h, "../foo", "", 400)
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
