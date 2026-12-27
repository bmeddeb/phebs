package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/coreos/go-oidc/v3/oidc/oidctest"
	"github.com/go-jose/go-jose/v4"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
)

type memorySession struct {
	data   []byte
	expiry time.Time
}

type memoryAuthStore struct {
	mu            sync.Mutex
	users         map[string]store.User
	keys          map[string]store.APIKey
	sessions      map[string]memorySession
	setupComplete bool
}

func newMemoryAuthStore() *memoryAuthStore {
	return &memoryAuthStore{users: map[string]store.User{}, keys: map[string]store.APIKey{}, sessions: map[string]memorySession{}}
}

// bearerRequest wraps a fresh background request for authenticateBearer call
// sites, which thread *http.Request for audit source attribution.
// bearerRequest builds a request with an optional Bearer credential.
func bearerRequest(authorization ...string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/api/mcp", nil)
	req.RemoteAddr = "192.0.2.1:1234"
	if len(authorization) > 0 {
		req.Header.Set("Authorization", authorization[0])
	}
	return req
}

func (m *memoryAuthStore) AuthStats(context.Context) (store.AuthStats, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	stats := store.AuthStats{Users: len(m.users)}
	stats.SetupComplete = m.setupComplete
	for _, user := range m.users {
		if user.PasswordHash != "" {
			stats.PasswordUsers++
		}
	}
	return stats, nil
}

func (m *memoryAuthStore) CreateFirstUser(_ context.Context, user store.User) (*store.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.users) != 0 {
		return nil, store.ErrConflict
	}
	user.IsAdmin = true
	user.UpdatedAt = user.CreatedAt
	m.users[user.ID] = user
	m.setupComplete = true
	copy := user
	return &copy, nil
}

func (m *memoryAuthStore) CreateUser(_ context.Context, user store.User) (*store.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, existing := range m.users {
		if existing.NormalizedEmail == user.NormalizedEmail {
			return nil, store.ErrConflict
		}
	}
	user.UpdatedAt = user.CreatedAt
	m.users[user.ID] = user
	copy := user
	return &copy, nil
}

func (m *memoryAuthStore) GetUserByID(_ context.Context, id string) (*store.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	user, ok := m.users[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	return &user, nil
}

func (m *memoryAuthStore) GetUserByEmail(_ context.Context, email string) (*store.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, user := range m.users {
		if user.NormalizedEmail == email {
			copy := user
			return &copy, nil
		}
	}
	return nil, store.ErrNotFound
}

func (m *memoryAuthStore) GetUserByOIDCIdentity(_ context.Context, issuer, subject string) (*store.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, user := range m.users {
		if user.OIDCIssuer == issuer && user.OIDCSubject == subject {
			copy := user
			return &copy, nil
		}
	}
	return nil, store.ErrNotFound
}

func (m *memoryAuthStore) UpsertOIDCUser(_ context.Context, issuer, subject, email, normalizedEmail, displayName string, verified bool) (*store.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !verified {
		return nil, fmt.Errorf("unverified")
	}
	m.setupComplete = true
	for _, user := range m.users {
		if user.OIDCIssuer == issuer && user.OIDCSubject == subject {
			return &user, nil
		}
		if user.NormalizedEmail == normalizedEmail {
			return nil, store.ErrConflict
		}
	}
	id := fmt.Sprintf("oidc-%d", len(m.users)+1)
	user := store.User{ID: id, Email: email, NormalizedEmail: normalizedEmail,
		DisplayName: displayName, OIDCIssuer: issuer, OIDCSubject: subject,
		IsAdmin: len(m.users) == 0, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	m.users[id] = user
	return &user, nil
}

func TestMalformedLoginDoesNotConsumeAttemptQuota(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := newMemoryAuthStore()
	service, err := New(ctx, Options{Store: st, Config: config.Auth{
		CookieSecure: insecureCookieConfig(),
		BootstrapUser: config.BootstrapUser{
			Email: "admin@example.com", Password: "correct horse battery staple",
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	handler := service.Handler()
	login := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(body))
		req.RemoteAddr = "192.0.2.1:1234"
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	for range 8 {
		response := login(`{`)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("malformed login = %d, want 400", response.Code)
		}
	}
	response := login(`{"email":"admin@example.com","password":"correct horse battery staple"}`)
	if response.Code != http.StatusOK {
		t.Fatalf("valid login after malformed bodies = %d: %s", response.Code, response.Body.String())
	}
}

func (m *memoryAuthStore) MarkUserLogin(_ context.Context, id string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	user, ok := m.users[id]
	if !ok {
		return store.ErrNotFound
	}
	user.LastLoginAt = &at
	m.users[id] = user
	return nil
}

func (m *memoryAuthStore) CreateAPIKey(_ context.Context, key store.APIKey) (*store.APIKey, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.keys[key.ID]; exists {
		return nil, store.ErrConflict
	}
	capabilities, err := store.CanonicalAPIKeyCapabilities(key.Capabilities)
	if err != nil {
		return nil, err
	}
	key.Capabilities = capabilities
	m.keys[key.ID] = key
	copy := key
	return &copy, nil
}

func (m *memoryAuthStore) GetAPIKey(_ context.Context, id string) (*store.APIKey, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key, ok := m.keys[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	key.Capabilities = append(
		[]store.APIKeyCapability(nil),
		key.Capabilities...,
	)
	return &key, nil
}

func (m *memoryAuthStore) ListAPIKeys(_ context.Context, userID string) ([]store.APIKey, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var keys []store.APIKey
	for _, key := range m.keys {
		if key.UserID == userID && key.RevokedAt == nil {
			key.Capabilities = append(
				[]store.APIKeyCapability(nil),
				key.Capabilities...,
			)
			keys = append(keys, key)
		}
	}
	return keys, nil
}

func (m *memoryAuthStore) RevokeAPIKey(_ context.Context, id, userID string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key, ok := m.keys[id]
	if !ok || key.UserID != userID || key.RevokedAt != nil {
		return store.ErrNotFound
	}
	key.RevokedAt = &at
	m.keys[id] = key
	return nil
}

func (m *memoryAuthStore) TouchAPIKey(_ context.Context, id string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key, ok := m.keys[id]
	if !ok {
		return store.ErrNotFound
	}
	key.LastUsedAt = &at
	m.keys[id] = key
	return nil
}

func (m *memoryAuthStore) SetLegacyAPIKey(_ context.Context, hash string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if hash == "" {
		delete(m.keys, legacyKeyID)
		return nil
	}
	key := store.APIKey{
		ID: legacyKeyID, UserID: store.LegacyAPIKeyUserID,
		Name: "Legacy config key", Prefix: "legacy",
		Hash: hash, Capabilities: []store.APIKeyCapability{}, CreatedAt: at,
	}
	if existing, ok := m.keys[legacyKeyID]; ok {
		key.CreatedAt = existing.CreatedAt
		// Mirror the store: an unchanged config hash preserves an API
		// revocation across restarts; a rotated hash starts unrevoked.
		if existing.Hash == hash {
			key.RevokedAt = existing.RevokedAt
		}
	}
	m.keys[legacyKeyID] = key
	return nil
}

func (m *memoryAuthStore) CommitAuthSession(_ context.Context, token string, data []byte, expiry time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessions[token] = memorySession{data: append([]byte(nil), data...), expiry: expiry}
	return nil
}

func (m *memoryAuthStore) RefreshAuthSession(_ context.Context, token string, now, expiry time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if session, ok := m.sessions[token]; ok && session.expiry.After(now) && expiry.After(session.expiry) {
		session.expiry = expiry
		m.sessions[token] = session
	}
	return nil
}

func (m *memoryAuthStore) FindAuthSession(_ context.Context, token string, now time.Time) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	session, ok := m.sessions[token]
	if !ok || !session.expiry.After(now) {
		return nil, false, nil
	}
	return append([]byte(nil), session.data...), true, nil
}

func (m *memoryAuthStore) DeleteAuthSession(_ context.Context, token string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, token)
	return nil
}

func (m *memoryAuthStore) DeleteExpiredAuthSessions(_ context.Context, now time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for token, session := range m.sessions {
		if !session.expiry.After(now) {
			delete(m.sessions, token)
			n++
		}
	}
	return n, nil
}

func insecureCookieConfig() *bool {
	value := false
	return &value
}

func TestSetupLoginSessionAPIKeyAndCSRF(t *testing.T) {
	st := newMemoryAuthStore()
	checkSetupLoginSessionAPIKeyAndCSRF(t, st, func() store.AuthStore { return st })
}

func checkSetupLoginSessionAPIKeyAndCSRF(t *testing.T, st store.AuthStore, reopen func() store.AuthStore) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	service, err := New(ctx, Options{Store: st, Config: config.Auth{CookieSecure: insecureCookieConfig()}, ArgonConcurrency: 1})
	if err != nil {
		t.Fatal(err)
	}
	if service.SetupToken() == "" {
		t.Fatal("fresh install has no setup token")
	}
	server := httptest.NewServer(service.Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}

	status := getStatus(t, client, server.URL)
	if !status.SetupRequired || !status.AuthRequired || status.Authenticated {
		t.Fatalf("fresh status = %+v", status)
	}
	plain, err := client.Post(server.URL+"/api/auth/setup", "text/plain",
		strings.NewReader(`{"email":"admin@example.com"}`))
	if err != nil {
		t.Fatal(err)
	}
	if plain.StatusCode != http.StatusBadRequest {
		t.Fatalf("simple cross-site content type = %d, want 400", plain.StatusCode)
	}
	_ = plain.Body.Close()
	setupBody := fmt.Sprintf(`{"email":"admin@example.com","display_name":"Admin","password":"correct horse battery staple","setup_token":%q}`, service.SetupToken())
	response := request(t, client, http.MethodPost, server.URL+"/api/auth/setup", setupBody, "", "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("setup status = %d: %s", response.StatusCode, readBody(response))
	}
	var loggedIn statusResponse
	decodeResponse(t, response, &loggedIn)
	if !loggedIn.Authenticated || loggedIn.SetupRequired || loggedIn.CSRFToken == "" || loggedIn.User == nil || !loggedIn.User.IsAdmin {
		t.Fatalf("setup: authenticated=%t setup required=%t user present=%t csrf set=%t", loggedIn.Authenticated, loggedIn.SetupRequired, loggedIn.User != nil, loggedIn.CSRFToken != "")
	}
	stored, err := st.GetUserByID(ctx, loggedIn.User.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.PasswordHash == "correct horse battery staple" || !strings.HasPrefix(stored.PasswordHash, "$argon2id$") {
		t.Fatal("password persisted unsafely")
	}

	response = request(t, client, http.MethodPost, server.URL+"/api/auth/keys", `{"name":"CI"}`, "", "")
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("create key without CSRF = %d, want 403", response.StatusCode)
	}
	response = request(t, client, http.MethodPost, server.URL+"/api/auth/keys", `{"name":"CI"}`, loggedIn.CSRFToken, "")
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("create key = %d: %s", response.StatusCode, readBody(response))
	}
	var created struct {
		Key   keyResponse `json:"key"`
		Token string      `json:"token"`
	}
	decodeResponse(t, response, &created)
	if !strings.HasPrefix(created.Token, "phebs_") || created.Key.ID == "" {
		t.Fatalf("key response: valid prefix=%t id present=%t", strings.HasPrefix(created.Token, "phebs_"), created.Key.ID != "")
	}
	if created.Key.Capabilities == nil || len(created.Key.Capabilities) != 0 {
		t.Fatalf("omitted capability selection = %#v, want explicit read-only metadata", created.Key.Capabilities)
	}
	storedKey, err := st.GetAPIKey(ctx, created.Key.ID)
	if err != nil {
		t.Fatal(err)
	}
	if storedKey.Hash == created.Token || storedKey.Hash != bearerHash(created.Token) {
		t.Fatal("API key was not hashed")
	}
	readPrincipal, err := service.authenticateBearer(bearerRequest().Context(), created.Token)
	if err != nil {
		t.Fatal(err)
	}
	if readPrincipal.APIKeyID != created.Key.ID || readPrincipal.AuthMethod != "api_key" {
		t.Fatalf("named bearer: method=%q key matches=%t", readPrincipal.AuthMethod, readPrincipal.APIKeyID == created.Key.ID)
	}

	for _, invalid := range []struct {
		name string
		body string
	}{
		{"unknown", `{"name":"unknown","capabilities":["repository:admin"]}`},
		{"retired", `{"name":"retired","capabilities":["investigation:write"]}`},
		{"future", `{"name":"future","capabilities":["investigation:write:v2"]}`},
		{"duplicate", `{"name":"duplicate","capabilities":["investigation:write","investigation:write"]}`},
		{"malformed_member", `{"name":"malformed","capabilities":[1]}`},
		{"malformed_shape", `{"name":"malformed","capabilities":{}}`},
		{"null", `{"name":"null","capabilities":null}`},
		{"unknown_field", `{"name":"unknown field","capabilities":[],"authority":"write"}`},
		{"trailing_json", `{"name":"trailing","capabilities":[]} {}`},
	} {
		t.Run("reject_capability_"+invalid.name, func(t *testing.T) {
			invalidResponse := request(
				t,
				client,
				http.MethodPost,
				server.URL+"/api/auth/keys",
				invalid.body,
				loggedIn.CSRFToken,
				"",
			)
			if invalidResponse.StatusCode != http.StatusBadRequest {
				t.Fatalf(
					"invalid capability request = %d: %s",
					invalidResponse.StatusCode,
					readBody(invalidResponse),
				)
			}
			_ = invalidResponse.Body.Close()
		})
	}
	keys, err := st.ListAPIKeys(ctx, loggedIn.User.ID)
	if err != nil {
		t.Fatal(err)
	}
	keyCountAfterRefusals := len(keys)
	if keyCountAfterRefusals != 1 {
		t.Fatalf("invalid capability requests created %d keys, want 1", keyCountAfterRefusals)
	}

	response = request(
		t,
		client,
		http.MethodPost,
		server.URL+"/api/auth/keys",
		`{"name":"Build reader","capabilities":[]}`,
		loggedIn.CSRFToken,
		"",
	)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("create explicitly empty key = %d: %s", response.StatusCode, readBody(response))
	}
	var secondCreated struct {
		Key   keyResponse `json:"key"`
		Token string      `json:"token"`
	}
	decodeResponse(t, response, &secondCreated)
	if secondCreated.Key.Capabilities == nil || len(secondCreated.Key.Capabilities) != 0 {
		t.Fatalf("explicit capabilities: nil=%t count=%d", secondCreated.Key.Capabilities == nil, len(secondCreated.Key.Capabilities))
	}
	response = request(t, client, http.MethodGet, server.URL+"/api/auth/keys", "", "", "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("list keys = %d: %s", response.StatusCode, readBody(response))
	}
	listBody, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(listBody), created.Token) ||
		strings.Contains(string(listBody), secondCreated.Token) ||
		strings.Contains(string(listBody), storedKey.Hash) ||
		strings.Contains(string(listBody), `"hash"`) ||
		strings.Contains(string(listBody), `"investigation:write"`) ||
		strings.Count(string(listBody), `"capabilities":[]`) != 2 {
		t.Fatal("unsafe or incomplete key list metadata")
	}

	for _, attempt := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/api/auth/keys", ""},
		{http.MethodPost, "/api/auth/keys", `{"name":"replacement"}`},
		{http.MethodDelete, "/api/auth/keys/" + created.Key.ID, ""},
	} {
		response = request(t, client, attempt.method, server.URL+attempt.path, attempt.body, "", created.Token)
		if response.StatusCode != http.StatusForbidden {
			t.Fatalf("bearer %s key management = %d, want 403", attempt.method, response.StatusCode)
		}
		_ = response.Body.Close()
	}
	response = request(t, client, http.MethodGet, server.URL+"/api/auth/status", "", "", created.Token)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("bearer status auth = %d: %s", response.StatusCode, readBody(response))
	}
	_ = response.Body.Close()
	response = request(t, client, http.MethodDelete, server.URL+"/api/auth/keys/"+created.Key.ID, "", loggedIn.CSRFToken, "")
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke key = %d: %s", response.StatusCode, readBody(response))
	}
	response = request(t, client, http.MethodGet, server.URL+"/api/auth/keys", "", "", created.Token)
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked bearer = %d, want 401", response.StatusCode)
	}
	response = request(t, client, http.MethodGet, server.URL+"/api/auth/status", "", "", "invalid-explicit-bearer")
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("invalid bearer fell back to session: status=%d", response.StatusCode)
	}
	response = request(t, client, http.MethodPost, server.URL+"/api/auth/logout", "", "", "")
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("logout without CSRF = %d, want 403", response.StatusCode)
	}
	beforeLogout := sessionDigest(t, st, jar, server.URL)
	response = request(t, client, http.MethodPost, server.URL+"/api/auth/logout", "", loggedIn.CSRFToken, "")
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("logout = %d: %s", response.StatusCode, readBody(response))
	}
	if _, found, err := st.FindAuthSession(ctx, beforeLogout, time.Now()); err != nil || found {
		t.Fatal("logout left a replayable session")
	}
	if status := getStatus(t, client, server.URL); status.Authenticated {
		t.Fatalf("status after logout = %+v", status)
	}
	service.argonSlots <- struct{}{}
	response = request(t, client, http.MethodPost, server.URL+"/api/auth/login",
		`{"email":"admin@example.com","password":"correct horse battery staple"}`, "", "")
	if response.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("login under Argon2 saturation = %d, want 429", response.StatusCode)
	}
	_ = response.Body.Close()
	<-service.argonSlots
	response = request(t, client, http.MethodPost, server.URL+"/api/auth/login",
		`{"email":"admin@example.com","password":"wrong password"}`, "", "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong password login = %d, want 401", response.StatusCode)
	}
	response = request(t, client, http.MethodPost, server.URL+"/api/auth/login",
		`{"email":"Admin@Example.COM","password":"correct horse battery staple"}`, "", "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("password login = %d: %s", response.StatusCode, readBody(response))
	}
	var relogged statusResponse
	decodeResponse(t, response, &relogged)
	if !relogged.Authenticated || relogged.CSRFToken == "" || relogged.CSRFToken == loggedIn.CSRFToken {
		t.Fatalf("password login: authenticated=%t csrf set=%t csrf changed=%t", relogged.Authenticated, relogged.CSRFToken != "", relogged.CSRFToken != loggedIn.CSRFToken)
	}

	// A second service instance over the same session table can load the SCS
	// cookie, proving sessions bridge process restarts rather than memory state.
	server.Close()
	cancel()
	st = reopen()
	second, err := New(t.Context(), Options{Store: st, Config: config.Auth{CookieSecure: insecureCookieConfig()}})
	if err != nil {
		t.Fatal(err)
	}
	secondServer := httptest.NewServer(second.Handler())
	defer secondServer.Close()
	for _, cookie := range jar.Cookies(mustURL(t, server.URL)) {
		jar.SetCookies(mustURL(t, secondServer.URL), []*http.Cookie{cookie})
	}
	status = getStatus(t, client, secondServer.URL)
	if !status.Authenticated || status.User == nil || status.User.Email != "admin@example.com" {
		t.Fatalf("restart: authenticated=%t user present=%t", status.Authenticated, status.User != nil)
	}
	sessionDigest(t, st, jar, secondServer.URL)
	if u, err := st.GetUserByID(t.Context(), loggedIn.User.ID); err != nil || u.LastLoginAt == nil {
		t.Fatal("last login lost across restart")
	}
	if _, err := second.authenticateBearer(t.Context(), created.Token); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("revocation lost on restart")
	}
	if _, err := second.authenticateBearer(t.Context(), secondCreated.Token); err != nil {
		t.Fatal("unrevoked key lost on restart")
	}
}

func sessionDigest(t *testing.T, st store.AuthStore, jar *cookiejar.Jar, base string) string {
	t.Helper()
	for _, cookie := range jar.Cookies(mustURL(t, base)) {
		if cookie.Name != "phebs_session" {
			continue
		}
		hash := sha256.Sum256([]byte(cookie.Value))
		digest := base64.RawURLEncoding.EncodeToString(hash[:])
		if _, found, err := st.FindAuthSession(t.Context(), cookie.Value, time.Now()); err != nil || found {
			t.Fatalf("raw cookie lookup: found=%t err=%v", found, err)
		}
		if _, found, err := st.FindAuthSession(t.Context(), digest, time.Now()); err != nil || !found {
			t.Fatalf("session digest lookup: found=%t err=%v", found, err)
		}
		return digest
	}
	t.Fatal("missing session cookie")
	return ""
}

func TestLegacyBearerImportedAsHash(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := newMemoryAuthStore()
	const legacyToken = "phebs_legacy-shaped.token"
	service, err := New(ctx, Options{Store: st, Config: config.Auth{APIKey: legacyToken, CookieSecure: insecureCookieConfig()}})
	if err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	legacy := st.keys[legacyKeyID]
	st.mu.Unlock()
	if legacy.Hash == legacyToken || legacy.Hash != bearerHash(legacyToken) {
		t.Fatalf("legacy key persisted incorrectly: %+v", legacy)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+legacyToken)
	principal, err := service.Authenticate(serviceRequestContext(t, service, req))
	if err != nil || !principal.IsAdmin || principal.User != nil {
		t.Fatalf("legacy principal = %+v, %v", principal, err)
	}
	if legacy.Capabilities == nil || len(legacy.Capabilities) != 0 {
		t.Fatalf("legacy key gained capabilities: key=%+v principal=%+v", legacy, principal)
	}
}

func TestNamedBearerPreservesDisabledRevokedAndExpiryChecks(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 7, 27, 12, 0, 0, 0, time.UTC)
	st := newMemoryAuthStore()
	service, err := New(ctx, Options{
		Store: st,
		Config: config.Auth{
			CookieSecure: insecureCookieConfig(),
		},
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	st.users["owner"] = store.User{
		ID: "owner", Email: "owner@example.com",
		NormalizedEmail: "owner@example.com",
	}
	st.users["disabled"] = store.User{
		ID: "disabled", Email: "disabled@example.com",
		NormalizedEmail: "disabled@example.com", Disabled: true,
	}
	revokedAt := now.Add(-time.Minute)
	expiredAt := now.Add(-time.Second)
	for _, fixture := range []struct {
		id, userID, token string
		revokedAt         *time.Time
		expiresAt         *time.Time
	}{
		{"read", "owner", "phebs_read.secret", nil, nil},
		{"second", "owner", "phebs_second.secret", nil, nil},
		{"revoked", "owner", "phebs_revoked.secret", &revokedAt, nil},
		{"expired", "owner", "phebs_expired.secret", nil, &expiredAt},
		{"disabled-key", "disabled", "phebs_disabled-key.secret", nil, nil},
	} {
		st.keys[fixture.id] = store.APIKey{
			ID: fixture.id, UserID: fixture.userID, Name: fixture.id,
			Prefix: fixture.id, Hash: bearerHash(fixture.token),
			Capabilities: []store.APIKeyCapability{},
			CreatedAt:    now.Add(-time.Hour),
			RevokedAt:    fixture.revokedAt,
			ExpiresAt:    fixture.expiresAt,
		}
	}
	st.mu.Unlock()

	readPrincipal, err := service.authenticateBearer(bearerRequest().Context(), "phebs_read.secret")
	if err != nil {
		t.Fatal(err)
	}
	if readPrincipal.APIKeyID != "read" || readPrincipal.User == nil || readPrincipal.User.ID != "owner" {
		t.Fatalf("read bearer identity = %+v", readPrincipal)
	}
	secondPrincipal, err := service.authenticateBearer(bearerRequest().Context(), "phebs_second.secret")
	if err != nil {
		t.Fatal(err)
	}
	if secondPrincipal.APIKeyID != "second" || secondPrincipal.User == nil || secondPrincipal.User.ID != "owner" {
		t.Fatalf("second bearer identity = %+v", secondPrincipal)
	}
	for _, token := range []string{
		"phebs_revoked.secret",
		"phebs_expired.secret",
		"phebs_disabled-key.secret",
	} {
		if _, authErr := service.authenticateBearer(bearerRequest().Context(), token); !errors.Is(
			authErr,
			ErrUnauthenticated,
		) {
			t.Errorf("%s authentication error = %v, want unauthenticated", token, authErr)
		}
	}
}

func TestOIDCLoginBridgesToSession(t *testing.T) {
	checkOIDCLoginBridgesToSession(t, newMemoryAuthStore())
}

func checkOIDCLoginBridgesToSession(t *testing.T, st store.AuthStore) {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const clientID = "phebs-test-client"
	var issuer string
	var challenge string
	var nonce string
	testIDP := &oidctest.Server{PublicKeys: []oidctest.PublicKey{{
		PublicKey: privateKey.Public(), KeyID: "test-key", Algorithm: oidc.RS256,
	}}}
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth":
			challenge = r.URL.Query().Get("code_challenge")
			nonce = r.URL.Query().Get("nonce")
			http.Error(w, "browser interaction not used in test", http.StatusTeapot)
		case "/token":
			if err := r.ParseForm(); err != nil {
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if challenge == "" || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
				http.Error(w, "bad PKCE verifier", http.StatusUnauthorized)
				return
			}
			claims := fmt.Sprintf(`{"iss":%q,"aud":%q,"sub":"subject-123","exp":%d,"iat":%d,"nonce":%q,"email":"oidc@example.com","email_verified":true,"name":"OIDC User"}`,
				issuer, clientID, time.Now().Add(time.Hour).Unix(), time.Now().Unix(), nonce)
			raw := oidctest.SignIDToken(privateKey, "test-key", oidc.RS256, claims)
			writeJSON(w, http.StatusOK, map[string]any{"access_token": "access", "token_type": "Bearer", "expires_in": 3600, "id_token": raw})
		default:
			testIDP.ServeHTTP(w, r)
		}
	}))
	defer idp.Close()
	issuer = idp.URL
	testIDP.SetIssuer(issuer)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	service, err := New(ctx, Options{Store: st, Config: config.Auth{
		CookieSecure: insecureCookieConfig(), OIDC: config.OIDC{
			IssuerURL: issuer, ClientID: clientID, ClientSecret: "client-secret",
			RedirectURL: "http://127.0.0.1/callback",
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(service.Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	start, err := client.Get(server.URL + "/api/auth/oidc/start")
	if err != nil {
		t.Fatal(err)
	}
	if start.StatusCode != http.StatusFound {
		t.Fatalf("OIDC start = %d: %s", start.StatusCode, readBody(start))
	}
	location, err := url.Parse(start.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	challenge = location.Query().Get("code_challenge")
	nonce = location.Query().Get("nonce")
	if location.Query().Get("code_challenge_method") != "S256" || challenge == "" || nonce == "" {
		t.Fatal("OIDC authorization URL missing nonce/PKCE")
	}
	flow := sessionDigest(t, st, jar, server.URL)
	for _, minutes := range []int{9, 11} {
		if _, found, err := st.FindAuthSession(ctx, flow, time.Now().Add(time.Duration(minutes)*time.Minute)); err != nil || found != (minutes == 9) {
			t.Fatalf("anonymous OIDC flow after %d minutes: found=%t err=%v", minutes, found, err)
		}
	}
	callbackURL := server.URL + "/api/auth/oidc/callback?code=valid-code&state=" + url.QueryEscape(location.Query().Get("state"))
	callback, err := client.Get(callbackURL)
	if err != nil {
		t.Fatal(err)
	}
	if callback.StatusCode != http.StatusSeeOther || callback.Header.Get("Location") != "/" {
		t.Fatalf("unexpected OIDC callback, status %d", callback.StatusCode)
	}
	status := getStatus(t, client, server.URL)
	if !status.Authenticated || status.SetupRequired || status.User == nil ||
		status.User.Email != "oidc@example.com" || !status.User.IsAdmin || status.CSRFToken == "" {
		t.Fatalf("OIDC session: authenticated=%t setup required=%t user present=%t csrf set=%t", status.Authenticated, status.SetupRequired, status.User != nil, status.CSRFToken != "")
	}
	if sessionDigest(t, st, jar, server.URL) == flow {
		t.Fatal("cookie did not rotate on login")
	}
	if _, found, err := st.FindAuthSession(ctx, flow, time.Now()); err != nil || found {
		t.Fatal("pre-login token survived renewal")
	}
	preservedCSRF := status.CSRFToken
	preserved, err := client.Get(server.URL + "/api/auth/oidc/start")
	if err != nil {
		t.Fatal(err)
	}
	if preserved.StatusCode != http.StatusFound {
		t.Fatalf("authenticated OIDC start = %d", preserved.StatusCode)
	}
	_ = preserved.Body.Close()
	status = getStatus(t, client, server.URL)
	if !status.Authenticated || status.CSRFToken != preservedCSRF {
		t.Fatalf("OIDC start: authenticated=%t csrf changed=%t", status.Authenticated, status.CSRFToken != preservedCSRF)
	}
	replay, err := client.Get(callbackURL)
	if err != nil {
		t.Fatal(err)
	}
	if replay.StatusCode != http.StatusBadRequest {
		t.Fatalf("OIDC callback replay = %d, want 400", replay.StatusCode)
	}
	_ = replay.Body.Close()
	rateLimited := false
	for range 20 {
		response, err := client.Get(server.URL + "/api/auth/oidc/start")
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode == http.StatusTooManyRequests {
			rateLimited = true
			break
		}
	}
	if !rateLimited {
		t.Fatal("OIDC starts were not rate limited")
	}
}

func TestArgonSemaphoreBoundsConcurrentWork(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service, err := New(ctx, Options{
		Store: newMemoryAuthStore(), Config: config.Auth{CookieSecure: insecureCookieConfig()},
		ArgonConcurrency: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	const callers = 32
	start := make(chan struct{})
	release := make(chan struct{})
	var attempted sync.WaitGroup
	var finished sync.WaitGroup
	attempted.Add(callers)
	finished.Add(callers)
	acquired := make(chan struct{}, callers)
	for range callers {
		go func() {
			defer finished.Done()
			<-start
			if !service.acquireArgon() {
				attempted.Done()
				return
			}
			acquired <- struct{}{}
			attempted.Done()
			<-release
			service.releaseArgon()
		}()
	}
	close(start)
	attempted.Wait()
	if got := len(acquired); got != 2 {
		t.Fatalf("concurrent Argon work = %d, want hard cap 2", got)
	}
	close(release)
	finished.Wait()
}

func serviceRequestContext(t *testing.T, service *Service, request *http.Request) *http.Request {
	t.Helper()
	var captured *http.Request
	service.LoadAndSave(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { captured = r })).ServeHTTP(httptest.NewRecorder(), request)
	if captured == nil {
		t.Fatal("session middleware did not invoke handler")
	}
	return captured
}

func getStatus(t *testing.T, client *http.Client, base string) statusResponse {
	t.Helper()
	response, err := client.Get(base + "/api/auth/status")
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status endpoint = %d: %s", response.StatusCode, readBody(response))
	}
	var status statusResponse
	decodeResponse(t, response, &status)
	return status
}

func request(t *testing.T, client *http.Client, method, target, body, csrf, bearer string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func decodeResponse(t *testing.T, response *http.Response, target any) {
	t.Helper()
	defer func() {
		if err := response.Body.Close(); err != nil {
			t.Errorf("close response body: %v", err)
		}
	}()
	if err := json.NewDecoder(response.Body).Decode(target); err != nil {
		t.Fatal(err)
	}
}

func readBody(response *http.Response) string {
	defer func() {
		_ = response.Body.Close()
	}()
	var value any
	if err := json.NewDecoder(response.Body).Decode(&value); err != nil {
		return err.Error()
	}
	return fmt.Sprint(value)
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	value, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

// newBearerIDP builds an ES256 test IdP (the provider shape baobao-work
// issues) and returns the issuer URL plus a claim signer for that issuer.
// Variadic extra fragments are spliced verbatim into the claim JSON.
func newBearerIDP(t *testing.T) (string, *ecdsa.PrivateKey, func(sub string, aud []string, exp time.Time, extra ...string) string) {
	t.Helper()
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	testIDP := &oidctest.Server{PublicKeys: []oidctest.PublicKey{{
		PublicKey: privateKey.Public(), KeyID: "bearer-key", Algorithm: oidc.ES256,
	}}}
	idp := httptest.NewServer(testIDP)
	t.Cleanup(idp.Close)
	issuer := idp.URL
	testIDP.SetIssuer(issuer)
	sign := func(sub string, aud []string, exp time.Time, extra ...string) string {
		t.Helper()
		audJSON, err := json.Marshal(aud)
		if err != nil {
			t.Fatal(err)
		}
		additional := ""
		for _, fragment := range extra {
			additional += "," + fragment
		}
		claims := fmt.Sprintf(`{"iss":%q,"aud":%s,"sub":%q,"exp":%d,"iat":%d%s}`,
			issuer, audJSON, sub, exp.Unix(), time.Now().Unix(), additional)
		// A compliant access token declares its type (RFC 9068 §5).
		return signWithTyp(privateKey, "at+jwt", claims)
	}
	return issuer, privateKey, sign
}

// newBearerService builds a service with AcceptBearerTokens configured. The
// store is pre-seeded with one OIDC-bound active user (subject 42) through the
// real UpsertOIDCUser path, mirroring browser-login provisioning.
func newBearerService(t *testing.T, issuer string, audiences []string) (*Service, *memoryAuthStore, func(bool)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	st := newMemoryAuthStore()
	cfg := config.Auth{CookieSecure: insecureCookieConfig(), OIDC: config.OIDC{
		IssuerURL: issuer, ClientID: "bbc-test", ClientSecret: "client-secret",
		RedirectURL: "http://127.0.0.1/callback", AcceptBearerTokens: true,
		BearerAudiences: audiences,
	}}
	service, err := New(ctx, Options{Store: st, Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.WaitCleanup() })
	if _, err := st.UpsertOIDCUser(ctx, issuer, "42", "agent@example.com", "agent@example.com", "Agent", true); err != nil {
		t.Fatal(err)
	}
	setDisabled := func(disabled bool) {
		st.mu.Lock()
		defer st.mu.Unlock()
		for id, user := range st.users {
			if user.OIDCSubject == "42" {
				user.Disabled = disabled
				st.users[id] = user
				return
			}
		}
	}
	return service, st, setDisabled
}

func TestOIDCBearerTokenAuthentication(t *testing.T) {
	issuer, legitKey, sign := newBearerIDP(t)
	service, _, _ := newBearerService(t, issuer, []string{"bbc-test", "https://phebs.example.com"})
	future := time.Now().Add(time.Hour)

	t.Run("client-id audience", func(t *testing.T) {
		principal, err := service.AuthenticateMCP(bearerRequest(
			"Bearer " + sign("42", []string{"bbc-test"}, future)))
		if err != nil {
			t.Fatalf("client-id audience rejected: %v", err)
		}
		if principal.AuthMethod != "oidc_token" || principal.User == nil || principal.User.Email != "agent@example.com" {
			t.Fatalf("principal = %+v", principal)
		}
	})
	t.Run("agent ticket endpoint URL audience", func(t *testing.T) {
		principal, err := service.AuthenticateMCP(bearerRequest(
			"Bearer " + sign("42", []string{"https://phebs.example.com"}, future)))
		if err != nil {
			t.Fatalf("endpoint URL audience rejected: %v", err)
		}
		if principal.AuthMethod != "oidc_token" {
			t.Fatalf("auth method = %q", principal.AuthMethod)
		}
	})
	t.Run("unknown audience refused", func(t *testing.T) {
		if _, err := service.AuthenticateMCP(bearerRequest(
			"Bearer " + sign("42", []string{"https://other.example.com"}, future))); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("err = %v, want unauthenticated", err)
		}
	})
	t.Run("expired token refused", func(t *testing.T) {
		if _, err := service.AuthenticateMCP(bearerRequest(
			"Bearer " + sign("42", []string{"bbc-test"}, time.Now().Add(-time.Minute)))); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("err = %v, want unauthenticated", err)
		}
	})
	t.Run("unbound subject refused without creating an account", func(t *testing.T) {
		// Without a prior browser login there is no issuer+subject binding;
		// the bearer path never provisions, so the user table is untouched.
		users := service.store.(*memoryAuthStore)
		before := len(users.users)
		if _, err := service.AuthenticateMCP(bearerRequest(
			"Bearer " + sign("999", []string{"bbc-test"}, future))); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("err = %v, want unauthenticated", err)
		}
		if after := len(users.users); after != before {
			t.Fatalf("user count %d -> %d: bearer auth must not provision", before, after)
		}
	})
	t.Run("application/at+jwt typ admitted", func(t *testing.T) {
		claims := fmt.Sprintf(`{"iss":%q,"aud":"bbc-test","sub":"42","exp":%d}`, issuer, future.Unix())
		principal, err := service.AuthenticateMCP(bearerRequest(
			"Bearer " + signWithTyp(legitKey, "application/at+jwt", claims)))
		if err != nil {
			t.Fatalf("application/at+jwt rejected: %v", err)
		}
		if principal.AuthMethod != "oidc_token" {
			t.Fatalf("auth method = %q", principal.AuthMethod)
		}
	})
	t.Run("typ compares case-insensitively", func(t *testing.T) {
		claims := fmt.Sprintf(`{"iss":%q,"aud":"bbc-test","sub":"42","exp":%d}`, issuer, future.Unix())
		if _, err := service.AuthenticateMCP(bearerRequest(
			"Bearer " + signWithTyp(legitKey, "AT+JWT", claims))); err != nil {
			t.Fatalf("AT+JWT rejected: %v", err)
		}
	})
}

func TestOIDCBearerTokenRefusals(t *testing.T) {
	issuer, legitKey, sign := newBearerIDP(t)
	service, _, setDisabled := newBearerService(t, issuer, []string{"bbc-test"})

	checkBearerRefusals(t, service, issuer, legitKey, sign)
	t.Run("disabled user refused", func(t *testing.T) {
		setDisabled(true)
		defer setDisabled(false)
		if _, err := service.AuthenticateMCP(bearerRequest(
			"Bearer " + sign("42", []string{"bbc-test"}, time.Now().Add(time.Hour)))); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("err = %v, want unauthenticated", err)
		}
	})
}

func checkBearerRefusals(t *testing.T, service *Service, issuer string, legitKey *ecdsa.PrivateKey, sign func(string, []string, time.Time, ...string) string) {
	t.Run("unknown subject refused", func(t *testing.T) {
		if _, err := service.AuthenticateMCP(bearerRequest("Bearer " + sign("unbound", []string{"bbc-test"}, time.Now().Add(time.Hour)))); !errors.Is(err, ErrUnauthenticated) {
			t.Fatal("unknown subject accepted")
		}
	})
	t.Run("wrong audience refused", func(t *testing.T) {
		if _, err := service.AuthenticateMCP(bearerRequest(
			"Bearer " + sign("42", []string{"https://phebs.example.com"}, time.Now().Add(time.Hour)))); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("err = %v, want unauthenticated", err)
		}
	})
	t.Run("ID token refused even from the configured issuer", func(t *testing.T) {
		// Same key, same issuer, same subject as the access token, but the
		// JOSE typ says this is an OpenID Connect ID token: it proves a
		// login, not the right to call the MCP resource.
		claims := fmt.Sprintf(`{"iss":%q,"aud":"bbc-test","sub":"42","exp":%d}`,
			issuer, time.Now().Add(time.Hour).Unix())
		idToken := signWithTyp(legitKey, "JWT", claims)
		if _, err := service.AuthenticateMCP(bearerRequest("Bearer " + idToken)); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("err = %v, want unauthenticated", err)
		}
	})
	t.Run("unknown typ refused", func(t *testing.T) {
		claims := fmt.Sprintf(`{"iss":%q,"aud":"bbc-test","sub":"42","exp":%d}`,
			issuer, time.Now().Add(time.Hour).Unix())
		if _, err := service.AuthenticateMCP(bearerRequest(
			"Bearer " + signWithTyp(legitKey, "login+jwt", claims))); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("err = %v, want unauthenticated", err)
		}
	})
	t.Run("absent typ refused", func(t *testing.T) {
		// oidctest signs without a typ header. RFC 9068 §5 has the resource
		// server reject any typ other than at+jwt, and OIDC Core lets ID
		// tokens omit it too, so absence proves nothing.
		claims := fmt.Sprintf(`{"iss":%q,"aud":"bbc-test","sub":"42","exp":%d}`,
			issuer, time.Now().Add(time.Hour).Unix())
		if _, err := service.AuthenticateMCP(bearerRequest(
			"Bearer " + oidctest.SignIDToken(legitKey, "bearer-key", oidc.ES256, claims))); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("err = %v, want unauthenticated", err)
		}
	})
	t.Run("signature from another key refused", func(t *testing.T) {
		// Signed with a rogue P-256 key under the legit kid: the JWKS key set
		// cannot verify it regardless of well-formed claims.
		rogueKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		rogue := fmt.Sprintf(`{"iss":%q,"aud":"bbc-test","sub":"42","exp":%d}`,
			issuer, time.Now().Add(time.Hour).Unix())
		forged := signWithTyp(rogueKey, "at+jwt", rogue)
		if _, err := service.AuthenticateMCP(bearerRequest("Bearer " + forged)); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("err = %v, want unauthenticated", err)
		}
	})
	t.Run("issuer mismatch refused", func(t *testing.T) {
		// A well-signed token from a foreign issuer is still refused.
		rogue := fmt.Sprintf(`{"iss":"https://evil.example.com","aud":"bbc-test","sub":"42","exp":%d}`,
			time.Now().Add(time.Hour).Unix())
		forged := signWithTyp(legitKey, "at+jwt", rogue)
		if _, err := service.AuthenticateMCP(bearerRequest("Bearer " + forged)); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("err = %v, want unauthenticated", err)
		}
	})
	t.Run("garbage JWT refused and never falls back to API keys", func(t *testing.T) {
		if _, err := service.AuthenticateMCP(bearerRequest("Bearer eyJnot.a.jwt")); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("err = %v, want unauthenticated", err)
		}
	})
}

// signWithTyp signs claims with an explicit JOSE typ header, for tokens whose
// type must be told apart from an access token.
func signWithTyp(key *ecdsa.PrivateKey, typ, claims string) string {
	opts := (&jose.SignerOptions{}).WithHeader("kid", "bearer-key").WithType(jose.ContentType(typ))
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, opts)
	if err != nil {
		panic(err)
	}
	raw, err := signer.Sign([]byte(claims))
	if err != nil {
		panic(err)
	}
	encoded, err := raw.CompactSerialize()
	if err != nil {
		panic(err)
	}
	return encoded
}

func TestOIDCBearerTokenDisabledByConfig(t *testing.T) {
	issuer, _, sign := newBearerIDP(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := newMemoryAuthStore()
	service, err := New(ctx, Options{Store: st, Config: config.Auth{
		CookieSecure: insecureCookieConfig(), OIDC: config.OIDC{
			IssuerURL: issuer, ClientID: "bbc-test", ClientSecret: "client-secret",
			RedirectURL: "http://127.0.0.1/callback",
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.WaitCleanup() })
	if _, err := st.UpsertOIDCUser(ctx, issuer, "42", "agent@example.com", "agent@example.com", "Agent", true); err != nil {
		t.Fatal(err)
	}
	// Without accept_bearer_tokens the JWT prefix falls to the API-key path
	// and is refused; it must not authenticate as anything.
	if _, err := service.AuthenticateMCP(bearerRequest(
		"Bearer " + sign("42", []string{"bbc-test"}, time.Now().Add(time.Hour)))); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("err = %v, want unauthenticated", err)
	}
}

// TestOIDCBearerTokenOnlyOnMCP pins the scope Ben asked for in #202: a
// provider access token opens the MCP endpoint and nothing else. The same
// credential against an ordinary protected API route is refused, and the
// ordinary Authenticate never consults the OIDC bearer path.
func TestOIDCBearerTokenOnlyOnMCP(t *testing.T) {
	issuer, _, sign := newBearerIDP(t)
	service, _, _ := newBearerService(t, issuer, []string{"bbc-test"})
	token := sign("42", []string{"bbc-test"}, time.Now().Add(time.Hour))

	mcp := bearerRequest("Bearer " + token)
	principal, err := service.AuthenticateMCP(mcp)
	if err != nil {
		t.Fatalf("MCP rejected a valid access token: %v", err)
	}
	if principal.AuthMethod != "oidc_token" {
		t.Fatalf("auth method = %q", principal.AuthMethod)
	}

	api := httptest.NewRequest(http.MethodGet, "/api/search", nil)
	api.Header.Set("Authorization", "Bearer "+token)
	if _, err := service.Authenticate(api); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("ordinary API accepted an MCP-only credential: err = %v", err)
	}
}

// TestOIDCBearerTokenOnlyOnMCP pins the route scope: a valid provider access
// token authenticates at the MCP endpoint and nowhere else. The ordinary
// API boundary keeps its 512-byte cap and never consults the OIDC verifier,
// so the same credential is refused on /api/, /metrics and the rest.

// TestOIDCBrowserVerifierFollowsDiscoveryAlgorithms pins the browser-login
// verifier to go-oidc's default: the algorithms the provider advertises in
// discovery. PR #203 pinned RS256/ES256 there, which would lock out every
// other algorithm; PS256 stands in for one.
func TestOIDCBrowserVerifierFollowsDiscoveryAlgorithms(t *testing.T) {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	testIDP := &oidctest.Server{
		Algorithms: []string{"PS256"},
		PublicKeys: []oidctest.PublicKey{{PublicKey: privateKey.Public(), KeyID: "browser-key", Algorithm: "PS256"}},
	}
	idp := httptest.NewServer(testIDP)
	t.Cleanup(idp.Close)
	testIDP.SetIssuer(idp.URL)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service, err := New(ctx, Options{Store: newMemoryAuthStore(), Config: config.Auth{
		CookieSecure: insecureCookieConfig(),
		OIDC: config.OIDC{IssuerURL: idp.URL, ClientID: "bbc-test", ClientSecret: "client-secret",
			RedirectURL: "http://127.0.0.1/callback"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.WaitCleanup() })

	claims := fmt.Sprintf(`{"iss":%q,"aud":"bbc-test","sub":"42","exp":%d}`, idp.URL, time.Now().Add(time.Hour).Unix())
	if _, err := service.verifier.Verify(ctx, oidctest.SignIDToken(privateKey, "browser-key", "PS256", claims)); err != nil {
		t.Fatalf("provider-advertised PS256 ID token rejected: %v", err)
	}
}

// TestRequireMCPMiddleware drives the real middleware chain end to end over an
// in-memory store: a valid access token reaches the handler as an
// "oidc_token" principal, an ID token and a wrong audience get 401 without
// reaching it, and an API key still passes through the same boundary.
func TestRequireMCPMiddleware(t *testing.T) {
	issuer, legitKey, sign := newBearerIDP(t)
	service, st, _ := newBearerService(t, issuer, []string{"bbc-test"})

	var got Principal
	handler := service.RequireMCP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = PrincipalFromContext(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}))
	server := httptest.NewServer(service.LoadAndSave(handler))
	defer server.Close()

	do := func(token string) int {
		req, _ := http.NewRequest(http.MethodPost, server.URL, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode
	}

	access := sign("42", []string{"bbc-test"}, time.Now().Add(time.Hour))
	if code := do(access); code != http.StatusNoContent {
		t.Fatalf("valid access token: status %d, want 204", code)
	}
	if got.AuthMethod != "oidc_token" || got.User == nil || got.User.OIDCSubject != "42" {
		t.Fatalf("principal = %+v", got)
	}

	claims := fmt.Sprintf(`{"iss":%q,"aud":"bbc-test","sub":"42","exp":%d}`,
		issuer, time.Now().Add(time.Hour).Unix())
	if code := do(signWithTyp(legitKey, "JWT", claims)); code != http.StatusUnauthorized {
		t.Fatalf("ID token: status %d, want 401", code)
	}
	if code := do(sign("42", []string{"https://other.example.com"}, time.Now().Add(time.Hour))); code != http.StatusUnauthorized {
		t.Fatalf("wrong audience: status %d, want 401", code)
	}

	// An API key keeps working through the same boundary.
	ctx := context.Background()
	key, err := st.CreateAPIKey(ctx, store.APIKey{ID: "k1", UserID: adminUserID(st), Name: "ci",
		Hash: bearerHash("phebs_k1.secret"), CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	_ = key
	if code := do("phebs_k1.secret"); code != http.StatusNoContent {
		t.Fatalf("API key through MCP boundary: status %d, want 204", code)
	}
	if got.AuthMethod != "api_key" {
		t.Fatalf("API key principal = %+v", got)
	}
}

// adminUserID returns the seeded OIDC user's ID (the only user in the test
// store), for binding an API key to a real account.
func adminUserID(st *memoryAuthStore) string {
	st.mu.Lock()
	defer st.mu.Unlock()
	for id := range st.users {
		return id
	}
	return ""
}

func TestOIDCBearerAudienceConfigValidation(t *testing.T) {
	base := "server: {addr: '127.0.0.1:0', data_dir: '/tmp/phebs-bearer-test'}\nauth:\n  oidc:\n    issuer_url: http://127.0.0.1/oauth2\n    client_id: c\n    client_secret: s\n    redirect_url: http://127.0.0.1/cb\n"
	t.Run("audiences without the switch refused", func(t *testing.T) {
		body := base + "    bearer_audiences: [a]\n"
		if _, err := config.Parse([]byte(body)); err == nil ||
			!strings.Contains(fmt.Sprint(err), "bearer_audiences requires accept_bearer_tokens") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("blank audience refused", func(t *testing.T) {
		body := base + "    accept_bearer_tokens: true\n    bearer_audiences: ['']\n"
		if _, err := config.Parse([]byte(body)); err == nil {
			t.Fatal("blank audience accepted")
		}
	})
	t.Run("switch without audiences refused", func(t *testing.T) {
		body := base + "    accept_bearer_tokens: true\n"
		if _, err := config.Parse([]byte(body)); err == nil ||
			!strings.Contains(fmt.Sprint(err), "requires at least one bearer_audiences") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("client_id as audience refused", func(t *testing.T) {
		// ID tokens carry the client_id as aud, so listing it would let a
		// typ-less ID token through the audience check alone.
		body := base + "    accept_bearer_tokens: true\n    bearer_audiences: [c, 'https://phebs.example.com']\n"
		if _, err := config.Parse([]byte(body)); err == nil ||
			!strings.Contains(fmt.Sprint(err), "must not list client_id") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("valid configuration accepted", func(t *testing.T) {
		body := base + "    accept_bearer_tokens: true\n    bearer_audiences: [bbc-test, 'https://phebs.example.com']\n"
		cfg, err := config.Parse([]byte(body))
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if !cfg.Auth.OIDC.AcceptBearerTokens || len(cfg.Auth.OIDC.BearerAudiences) != 2 {
			t.Fatalf("oidc = %+v", cfg.Auth.OIDC)
		}
	})
}
