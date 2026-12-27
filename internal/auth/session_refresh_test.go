package auth

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
)

type refreshTestStore struct {
	*memoryAuthStore
	fail bool
}

func (st *refreshTestStore) RefreshAuthSession(ctx context.Context, token string, now, expiry time.Time) error {
	if st.fail {
		return errors.New("session renewal unavailable")
	}
	return st.memoryAuthStore.RefreshAuthSession(ctx, token, now, expiry)
}

func TestBrowserSessionRefresh(t *testing.T) {
	st := &refreshTestStore{memoryAuthStore: newMemoryAuthStore()}
	seedUser(t, st.memoryAuthStore, "alice", false)
	s, err := New(t.Context(), Options{Store: st, Config: config.Auth{CookieSecure: insecureCookieConfig()}})
	if err != nil {
		t.Fatal(err)
	}
	const base = "https://example.test"
	jar, _ := cookiejar.New(nil)
	csrf := establishSession(t, s, jar, base, "alice")
	cookie := jar.Cookies(mustURL(t, base))[0]
	digest := sessionDigest(t, st, jar, base)
	requestWithCookie := func(method, path string) *http.Request {
		r := httptest.NewRequestWithContext(t.Context(), method, path, nil)
		r.AddCookie(cookie)
		return r
	}

	// Simulate a session nearing its idle limit. A refresh must keep the
	// payload intact and extend the session by at most the idle window.
	now := time.Now().UTC()
	payload, _, err := st.FindAuthSession(t.Context(), digest, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CommitAuthSession(t.Context(), digest, payload, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	status := httptest.NewRecorder()
	s.Handler().ServeHTTP(status, requestWithCookie("GET", "/api/auth/status"))
	st.mu.Lock()
	got := st.sessions[digest]
	st.mu.Unlock()
	if status.Code != http.StatusOK || !bytes.Equal(got.data, payload) ||
		got.expiry.Before(now.Add(30*time.Minute)) || got.expiry.After(time.Now().Add(30*time.Minute)) {
		t.Fatalf("status=%d expiry=%v", status.Code, got.expiry)
	}

	// A near absolute deadline takes precedence over another full idle window.
	deadline := now.Add(5 * time.Minute)
	_, values, err := s.sessions.Codec.Decode(payload)
	if err != nil {
		t.Fatal(err)
	}
	short, err := s.sessions.Codec.Encode(deadline, values)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CommitAuthSession(t.Context(), digest, short, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	status = httptest.NewRecorder()
	s.Handler().ServeHTTP(status, requestWithCookie("GET", "/api/auth/status"))
	st.mu.Lock()
	got = st.sessions[digest]
	st.mu.Unlock()
	if status.Code != http.StatusOK || !got.expiry.Equal(deadline) {
		t.Fatalf("status=%d expiry=%v, want %v", status.Code, got.expiry, deadline)
	}

	// Log out before a previously authenticated read sends its response.
	// The read must not restore the deleted row as it finishes.
	calls := 0
	read := s.LoadAndRefresh(s.Require(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		logout := requestWithCookie("POST", "/api/auth/logout")
		logout.Header.Set("X-CSRF-Token", csrf)
		res := httptest.NewRecorder()
		s.Handler().ServeHTTP(res, logout)
		if res.Code != http.StatusNoContent {
			t.Fatalf("logout returned %d", res.Code)
		}
		w.WriteHeader(http.StatusOK)
	})))
	folder := func() *httptest.ResponseRecorder {
		res := httptest.NewRecorder()
		read.ServeHTTP(res, requestWithCookie("GET", "/api/folder_contents"))
		return res
	}
	st.fail = true
	if res := folder(); res.Code != http.StatusInternalServerError || res.Body.String() != "Internal Server Error\n" || calls != 0 {
		t.Fatalf("renewal failure status=%d dispatches=%d", res.Code, calls)
	}
	st.fail = false
	if res := folder(); res.Code != http.StatusOK || calls != 1 {
		t.Fatalf("folder status=%d dispatches=%d", res.Code, calls)
	}
	if res := folder(); res.Code != http.StatusUnauthorized || calls != 1 {
		t.Fatalf("old cookie after logout status=%d dispatches=%d", res.Code, calls)
	}
}
