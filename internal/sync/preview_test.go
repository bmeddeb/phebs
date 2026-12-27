package sync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/bmeddeb/phebs/internal/config"
)

func TestPreviewConnectionGit(t *testing.T) {
	// A nonexistent path and an unreachable remote are both identifiable.
	for _, tc := range []struct{ raw, want string }{
		{"/does/not/exist.git", "local/does/not/exist"},
		{"file:///team/api.git", "local/team/api"},
		{"https://git.example.invalid/team/api.git", "git.example.invalid/team/api"},
	} {
		names, err := PreviewConnection(t.Context(), config.Connection{Type: "git", URL: tc.raw})
		if err != nil || !slices.Equal(names, []string{tc.want}) {
			t.Fatalf("%s: got %v, %v", tc.raw, names, err)
		}
	}
}

func TestPreviewConnectionHosted(t *testing.T) {
	const secret = "test-private-token"
	// Only listing endpoints are available. A mirror, collaborator lookup
	// or grant read would fail this preview.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected method %s", r.Method)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		auth := "Bearer " + secret
		if strings.HasPrefix(r.URL.Path, "/tea/") {
			auth = "token " + secret
		}
		if r.Header.Get("Authorization") != auth {
			t.Error("missing code-host auth")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/orgs/team/repos":
			if r.URL.Query().Get("page") == "" {
				w.Header().Set("Link", `<?page=2>; rel="next"`)
				_ = json.NewEncoder(w).Encode([]ghRepo{
					{FullName: "team/z", CloneURL: "https://github.com/team/z.git", Private: true},
					{FullName: "team/fork", Fork: true},
				})
				return
			}
			_ = json.NewEncoder(w).Encode([]ghRepo{
				{FullName: "team/z", CloneURL: "https://github.com/team/z.git", Private: true},
				{FullName: "team/a", CloneURL: "https://github.com/team/a.git"},
				{FullName: "team/old", Archived: true},
			})
		case "/tea/api/v1/users/dev/repos":
			_ = json.NewEncoder(w).Encode([]gtRepo{
				{FullName: "dev/hidden-docs"},
				{FullName: "dev/tools", CloneURL: "http://" + r.Host + "/tea/dev/tools.git", Private: true},
			})
		case "/lab/api/v4/groups/sub/team/projects":
			_ = json.NewEncoder(w).Encode([]glProject{
				{PathWithNamespace: "sub/team/old", Archived: true},
				{PathWithNamespace: "sub/team/app", HTTPURLToRepo: "http://" + r.Host + "/lab/sub/team/app.git"},
			})
		default:
			t.Errorf("unexpected host path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	old := ghAPIBase
	ghAPIBase = srv.URL
	t.Cleanup(func() { ghAPIBase = old })
	host := srv.Listener.Addr().String()
	for _, tc := range []struct {
		conn config.Connection
		want []string
	}{
		{config.Connection{Type: "github", Orgs: []string{"team"}}, []string{"github.com/team/a", "github.com/team/z"}},
		{config.Connection{Type: "gitea", URL: srv.URL + "/tea", Users: []string{"dev"}}, []string{host + "/tea/dev/tools"}},
		{config.Connection{Type: "gitlab", URL: srv.URL + "/lab", Groups: []string{"sub/team"}}, []string{host + "/lab/sub/team/app"}},
	} {
		t.Run(tc.conn.Type, func(t *testing.T) {
			tc.conn.Token = secret
			tc.conn.Exclude = config.Exclude{Archived: true, Forks: true, Repos: []string{"dev/hidden-*"}}
			names, err := PreviewConnection(t.Context(), tc.conn)
			if err != nil || !slices.Equal(names, tc.want) {
				t.Fatalf("got %v, %v, want %v", names, err, tc.want)
			}
		})
	}
}

func TestPreviewConnectionApp(t *testing.T) {
	_, path := testAppKey(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/app/installations/7/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprint(w, `{"token":"ephemeral-test-token"}`)
		case r.URL.Path == "/installation/repositories" && r.Header.Get("Authorization") == "Bearer ephemeral-test-token":
			_, _ = fmt.Fprint(w, `{"repositories":[{"full_name":"dev/app","clone_url":"https://github.com/dev/app.git"},{"full_name":"other/repo"}]}`)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer srv.Close()
	old := ghAPIBase
	ghAPIBase = srv.URL
	t.Cleanup(func() { ghAPIBase = old })
	conn := config.Connection{
		Type: "github", Users: []string{"dev"},
		App: config.GitHubApp{ID: 1, InstallationID: 7, PrivateKeyPath: path},
	}
	got, err := PreviewConnection(t.Context(), conn)
	if err != nil || !slices.Equal(got, []string{"github.com/dev/app"}) {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestPreviewConnectionRefusesPartialOrUnsafeResults(t *testing.T) {
	const secret = "credential-canary"
	for _, tt := range []struct{ name, full, clone string }{
		{"bad path", "org/../" + secret, ""},
		{"off origin", "org/another", "https://other.invalid/" + secret},
		{"different path", "org/listed", "other/path.git"},
		{"unsafe clone path", "org/listed", "org/../other.git"},
		{"reflected auth", "org/" + secret, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				base := "http://" + r.Host + "/"
				clone := tt.clone
				if clone == "" {
					clone = base + tt.full + ".git"
				} else if !strings.Contains(clone, "://") {
					clone = base + clone
				}
				_ = json.NewEncoder(w).Encode([]gtRepo{
					{FullName: "org/ok", CloneURL: base + "org/ok.git"},
					{FullName: tt.full, CloneURL: clone},
				})
			}))
			defer srv.Close()
			names, err := PreviewConnection(t.Context(), config.Connection{Type: "gitea", URL: srv.URL, Token: secret, Orgs: []string{"org"}})
			if !errors.Is(err, errPreview) || names != nil || strings.Contains(err.Error(), secret) {
				t.Fatal("unsafe or partial discovery")
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if names, err := PreviewConnection(ctx, config.Connection{Type: "git", URL: "/tmp/repo"}); names != nil || !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation ignored")
	}
}

func TestPreviewConnectionBudget(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("Link", `<?page=2>; rel="next"`)
		}
		_, _ = fmt.Fprint(w, `[{"full_name":"dev/tool"}]`)
	}))
	defer srv.Close()
	for _, budget := range []previewBudget{
		{requests: 1, bytes: 100, rows: 2},
		{requests: 2, bytes: 40, rows: 2},
		{requests: 2, bytes: 100, rows: 1},
	} {
		c := &hostClient{base: srv.URL, preview: &budget}
		if rows, err := listPages[ghRepo](t.Context(), c, "/repos"); rows != nil || err == nil {
			t.Fatal("exhausted budget returned a partial listing")
		}
	}
}
