package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bmeddeb/phebs/internal/api"
)

func TestReloadStatusAuthorizesBeforeSource(t *testing.T) {
	admin := func(context.Context) bool { return true }
	user := func(context.Context) bool { return false }
	for _, tc := range []struct {
		name       string
		check      func(context.Context) bool
		configured bool
		want       int
	}{
		{"no check", nil, true, http.StatusForbidden},
		{"ordinary user", user, true, http.StatusForbidden},
		{"unavailable", admin, false, http.StatusServiceUnavailable},
		{"administrator", admin, true, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			opts := api.Options{IsAdmin: tc.check}
			if tc.configured {
				opts.ReloadStatusSource = func() api.ReloadStatus {
					calls++
					return api.ReloadStatus{ActiveGeneration: 1}
				}
			}
			w := httptest.NewRecorder()
			api.New(opts).ServeHTTP(w, httptest.NewRequest(http.MethodGet, api.ReloadStatusPath, nil))
			if w.Code != tc.want {
				t.Fatalf("status %d, want %d", w.Code, tc.want)
			}
			if tc.want == http.StatusOK {
				if calls != 1 || w.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("calls=%d cache=%q", calls, w.Header().Get("Cache-Control"))
				}
			} else if calls != 0 {
				t.Fatal("read status before authorization")
			}
		})
	}
}
