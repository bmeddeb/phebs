package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
)

const connectionCanary = "PastedSecret-Example"

type connectionBackend struct {
	reads int
	edits []api.ConnectionEdit
	err   error
}

func (b *connectionBackend) ListConnections(context.Context) (api.ConnectionAdmin, error) {
	b.reads++
	return api.ConnectionAdmin{
		Version: 3, EditToken: "epoch", Connections: []config.ManagedConnection{},
		Sources: []api.ConnectionSource{
			{Name: "project", Type: "git", Target: "/work/project", Local: true, Scope: []string{}, ExcludeRepos: []string{}},
			{Name: "team", Type: "github", Target: "https://github.com", Authenticated: true, Scope: []string{"Organization org"}, ExcludeRepos: []string{}},
		},
	}, b.err
}

func (b *connectionBackend) PreviewConnection(_ context.Context, edit api.ConnectionEdit) (api.ConnectionPreview, error) {
	b.edits = append(b.edits, edit)
	return api.ConnectionPreview{
		Version: edit.Version, Name: edit.Connection.Name, Action: edit.Action, PreviewToken: "preview-1", Watcher: "unchanged",
		Discovered: []string{}, Shared: []string{}, Released: []string{},
	}, b.err
}

func (b *connectionBackend) SaveConnection(_ context.Context, edit api.ConnectionEdit) (api.SavedConnection, error) {
	b.edits = append(b.edits, edit)
	scheduling := "scheduled"
	if edit.Action == "remove" {
		scheduling = "retiring"
	}
	return api.SavedConnection{
		Version: edit.Version + 1, Name: edit.Connection.Name, Action: edit.Action, Scheduling: scheduling,
	}, b.err
}

func connectionRequest(t *testing.T, h http.Handler, endpoint, body string, want int) string {
	t.Helper()
	method := http.MethodGet
	if endpoint != "" {
		method = http.MethodPost
	}
	req := httptest.NewRequest(method, api.ConnectionsPath+endpoint, strings.NewReader(body))
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if strings.Contains(w.Body.String(), connectionCanary) {
		t.Fatal("request or backend credential reflected in response")
	}
	if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s %s: status %d, want %d, cache policy %q", method, req.URL, w.Code, want, w.Header().Get("Cache-Control"))
	}
	return w.Body.String()
}

func TestConnectionsGuards(t *testing.T) {
	backend := &connectionBackend{}
	for _, tc := range []struct {
		name  string
		admin func(context.Context) bool
		opts  api.ConnectionAdministration
	}{
		{"missing authorizer", nil, backend},
		{"not admin", func(context.Context) bool { return false }, backend},
		{"disabled", func(context.Context) bool { return true }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := api.New(api.Options{Store: &fakeStore{}, IsAdmin: tc.admin, ConnectionAdmin: tc.opts})
			connectionRequest(t, h, "", "", 403)
			for _, endpoint := range []string{"/preview", "/save"} {
				connectionRequest(t, h, endpoint, `{"version":3,"edit_token":"epoch","action":"add","connection":{"name":"catalog","source":"project"}}`, 403)
				// Authorize before decoding even an invalid request.
				connectionRequest(t, h, endpoint, connectionCanary, 403)
			}
		})
	}
	if backend.reads != 0 || len(backend.edits) != 0 {
		t.Fatal("unauthorized request reached connection backend")
	}
}

// Literal requests pin the browser contract independently of Go struct tags.
func TestConnectionsBrowserContract(t *testing.T) {
	admin := true
	b := &connectionBackend{}
	var audit []store.AuditEvent
	h := api.New(api.Options{
		Store: &fakeStore{}, IsAdmin: func(context.Context) bool { return admin }, ConnectionAdmin: b,
		AuditRecord: func(_ context.Context, event store.AuditEvent) { audit = append(audit, event) },
	})
	list := connectionRequest(t, h, "", "", 200)
	var data api.ConnectionAdmin
	if err := json.Unmarshal([]byte(list), &data); err != nil || data.Version != 3 || data.EditToken != "epoch" ||
		len(data.Sources) != 2 || !data.Sources[0].Local || data.Sources[0].Scope == nil || data.Sources[0].ExcludeRepos == nil ||
		!data.Sources[1].Authenticated || data.Connections == nil || !strings.Contains(list, `"yaml":""`) ||
		!strings.Contains(list, `"cleanup_orphans":false`) || !strings.Contains(list, `"exclude_archived":false`) ||
		!strings.Contains(list, `"exclude_forks":false`) {
		t.Fatal("invalid browser connection inventory")
	}
	if len(audit) != 0 {
		t.Fatal("reading configuration recorded a mutation")
	}
	for _, tc := range []struct {
		action, binding string
		want            config.ManagedConnection
	}{
		{"add", `{"name":"catalog","source":"project","watch":true}`, config.ManagedConnection{Name: "catalog", Source: "project", Watch: true}},
		{"edit", `{"name":"catalog","source":"team","exclude_archived":true,"exclude_forks":true,"exclude_repos":["org/old-*"]}`,
			config.ManagedConnection{Name: "catalog", Source: "team", ExcludeArchived: true, ExcludeForks: true, ExcludeRepos: []string{"org/old-*"}}},
		{"remove", `{"name":"catalog","source":"team"}`, config.ManagedConnection{Name: "catalog", Source: "team"}},
	} {
		t.Run(tc.action, func(t *testing.T) {
			draft := fmt.Sprintf(`{"version":3,"edit_token":"epoch","action":%q,"connection":%s`, tc.action, tc.binding)
			var preview api.ConnectionPreview
			raw := connectionRequest(t, h, "/preview", draft+"}", 200)
			if err := json.Unmarshal([]byte(raw), &preview); err != nil || preview.Version != 3 || preview.Name != "catalog" ||
				preview.Action != tc.action || preview.PreviewToken != "preview-1" || preview.Watcher != "unchanged" ||
				preview.Shared == nil || preview.Released == nil || preview.Discovered == nil || !strings.Contains(raw, `"cleanup_orphans":false`) {
				t.Fatal("invalid browser preview")
			}
			want := api.ConnectionEdit{Version: 3, EditToken: "epoch", Action: tc.action, Connection: tc.want}
			if len(b.edits) == 0 || !reflect.DeepEqual(b.edits[len(b.edits)-1], want) {
				t.Fatal("preview input differs from the browser draft")
			}
			draft += `,"preview_token":"preview-1"`
			want.PreviewToken = preview.PreviewToken
			if tc.action == "remove" {
				before := len(b.edits)
				connectionRequest(t, h, "/save", draft+"}", 422)
				connectionRequest(t, h, "/save", draft+`,"confirm_remove":"wrong"}`, 422)
				if len(b.edits) != before {
					t.Fatal("unconfirmed removal reached the writer")
				}
				draft += `,"confirm_remove":"catalog"`
				want.ConfirmRemove = "catalog"
			}
			admin = false
			connectionRequest(t, h, "/save", draft+"}", 403)
			admin = true
			var saved api.SavedConnection
			raw = connectionRequest(t, h, "/save", draft+"}", 200)
			if err := json.Unmarshal([]byte(raw), &saved); err != nil || saved.Version != 4 || saved.Name != "catalog" ||
				saved.Action != tc.action || saved.Scheduling == "" || !strings.Contains(raw, `"durability_uncertain":false`) ||
				!reflect.DeepEqual(b.edits[len(b.edits)-1], want) {
				t.Fatal("unexpected connection write or confirmation")
			}
			if len(audit) == 0 {
				t.Fatal("missing save audit event")
			}
			event := audit[len(audit)-1]
			if event.Action != "save-connection" || event.Target != tc.action+":catalog" || event.Status != 200 {
				t.Fatalf("unexpected connection audit: %+v", event)
			}
		})
	}
	if len(b.edits) != 6 {
		t.Fatal("expected three previews and three authorized saves")
	}
}

func TestConnectionsRejectInvalidInput(t *testing.T) {
	b := &connectionBackend{}
	var audit []store.AuditEvent
	h := api.New(api.Options{
		Store: &fakeStore{}, IsAdmin: func(context.Context) bool { return true }, ConnectionAdmin: b,
		AuditRecord: func(_ context.Context, e store.AuditEvent) { audit = append(audit, e) },
	})
	const prefix = `{"version":3,"edit_token":"epoch","action":"add","connection":{"name":"catalog","source":"project"`
	const valid = prefix + "}}"
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"empty body", "", 400},
		{"null body", "null", 422},
		{"missing connection", `{"version":3,"edit_token":"epoch","action":"add"}`, 422},
		{"zero version", strings.Replace(valid, ":3", ":0", 1), 422},
		{"missing token", strings.Replace(valid, "epoch", "", 1), 422},
		{"unknown action", strings.Replace(valid, "add", connectionCanary, 1), 422},
		{"unsafe name", strings.Replace(valid, "catalog", "../"+connectionCanary, 1), 422},
		{"wrong type", prefix + `,"watch":"` + connectionCanary + `"}}`, 422},
		{"injected URL", prefix + `,"url":"https://user:` + connectionCanary + `@invalid/"}}`, 422},
		{"inline credentials", prefix + `,"token":"` + connectionCanary + `"}}`, 422},
		{"unknown field", prefix + `},"password":"` + connectionCanary + `"}`, 422},
		{"malformed", prefix + connectionCanary, 422},
		{"trailing value", valid + `{"secret":"` + connectionCanary + `"}`, 422},
		{"invalid UTF8", strings.Replace(valid, "project", "\xff", 1), 422},
		{"too large", strings.Replace(valid, "epoch", connectionCanary+strings.Repeat("x", 64<<10), 1), 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, verb := range []string{"preview", "save"} {
				before := len(audit)
				connectionRequest(t, h, "/"+verb, tc.body, tc.want)
				if len(audit) != before+1 || audit[before].Action != verb+"-connection" ||
					audit[before].Status != tc.want || audit[before].Target != "" {
					t.Fatal("expected a rejection audit with no request data")
				}
			}
		})
	}
	if len(b.edits) != 0 {
		t.Fatal("invalid input reached connection backend")
	}
}

func TestConnectionsErrorsAreRedacted(t *testing.T) {
	b := &connectionBackend{}
	h := api.New(api.Options{Store: &fakeStore{}, IsAdmin: func(context.Context) bool { return true }, ConnectionAdmin: b})
	const draft = `{"version":3,"edit_token":"epoch","action":"edit","connection":{"name":"catalog","source":"project"}}`
	for _, tc := range []struct {
		err  error
		want int
	}{
		{api.ErrConnectionConflict, 409},
		{api.ErrConnectionInvalid, 422},
		{errors.New("unavailable"), 503},
	} {
		b.err = fmt.Errorf("%s: %w", connectionCanary, tc.err)
		connectionRequest(t, h, "", "", tc.want)
		connectionRequest(t, h, "/preview", draft, tc.want)
		connectionRequest(t, h, "/save", strings.TrimSuffix(draft, "}")+`,"preview_token":"preview-1"}`, tc.want)
	}
}
