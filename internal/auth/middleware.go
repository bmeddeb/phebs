package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
)

var (
	ErrUnauthenticated = errors.New("authentication required")
	ErrInvalidCSRF     = errors.New("invalid CSRF token")
)

// LoadAndSave wraps handlers that can change session data, including login and OIDC.
func (s *Service) LoadAndSave(next http.Handler) http.Handler {
	return s.sessions.LoadAndSave(next)
}

// LoadAndRefresh is for handlers that only read session data. Renew before
// dispatch so a failed refresh cannot append an application body to a 500.
// SCS still owns the token hash, idle timeout, absolute deadline and cookie.
func (s *Service) LoadAndRefresh(next http.Handler) http.Handler {
	sessions := *s.sessions
	sessions.Store = sessionStore{store: s.store, refreshOnly: true}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Cookie")
		var token string
		if cookie, err := r.Cookie(sessions.Cookie.Name); err == nil {
			token = cookie.Value
		}
		ctx, err := sessions.Load(r.Context(), token)
		if err != nil {
			sessions.ErrorFunc(w, r, err)
			return
		}
		if sessions.Token(ctx) != "" {
			token, expiry, err := sessions.Commit(ctx)
			if err != nil {
				sessions.ErrorFunc(w, r, err)
				return
			}
			sessions.WriteSessionCookie(ctx, w, token, expiry)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Authenticate accepts either one Bearer API key or the SCS browser session.
// An explicitly malformed/invalid Authorization header never falls back to a
// cookie, preventing ambiguous credential selection.
func (s *Service) Authenticate(r *http.Request) (Principal, error) {
	values := r.Header.Values("Authorization")
	if len(values) > 0 {
		if len(values) != 1 {
			return Principal{}, ErrUnauthenticated
		}
		fields := strings.Fields(values[0])
		if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") || len(fields[1]) > 512 {
			return Principal{}, ErrUnauthenticated
		}
		return s.authenticateBearer(r.Context(), fields[1])
	}

	userID := s.sessions.GetString(r.Context(), sessionUserID)
	if userID == "" {
		return Principal{}, ErrUnauthenticated
	}
	user, err := s.store.GetUserByID(r.Context(), userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return Principal{}, ErrUnauthenticated
		}
		return Principal{}, fmt.Errorf("load session user: %w", err)
	}
	if user.Disabled {
		return Principal{}, ErrUnauthenticated
	}
	return Principal{User: user, AuthMethod: "session", IsAdmin: user.IsAdmin}, nil
}

func (s *Service) authenticateBearer(ctx context.Context, token string) (Principal, error) {
	id := legacyKeyID
	if strings.HasPrefix(token, "phebs_") {
		rest := strings.TrimPrefix(token, "phebs_")
		var ok bool
		id, _, ok = strings.Cut(rest, ".")
		if !ok || id == "" || len(id) > 64 {
			return Principal{}, ErrUnauthenticated
		}
	}
	now := s.now()
	key, err := s.store.GetAPIKey(ctx, id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return Principal{}, fmt.Errorf("load API key: %w", err)
	}
	valid := err == nil && key.RevokedAt == nil &&
		(key.ExpiresAt == nil || key.ExpiresAt.After(now)) && secureEqual(key.Hash, bearerHash(token))
	// A migration key may itself use the new-looking phebs_<id>.<secret>
	// shape. Fall back to its reserved row only when the parsed key did not
	// authenticate; an invalid explicit credential still never falls back to a
	// browser session.
	if !valid && id != legacyKeyID {
		key, err = s.store.GetAPIKey(ctx, legacyKeyID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return Principal{}, fmt.Errorf("load legacy API key: %w", err)
		}
		valid = err == nil && key.RevokedAt == nil &&
			(key.ExpiresAt == nil || key.ExpiresAt.After(now)) && secureEqual(key.Hash, bearerHash(token))
	}
	if !valid {
		return Principal{}, ErrUnauthenticated
	}
	if key.LastUsedAt == nil || now.Sub(*key.LastUsedAt) >= 5*time.Minute {
		if err := s.store.TouchAPIKey(ctx, key.ID, now); err != nil {
			return Principal{}, fmt.Errorf("touch API key: %w", err)
		}
	}
	if key.ID == legacyKeyID && (key.UserID == "" || key.UserID == store.LegacyAPIKeyUserID) {
		return Principal{APIKeyID: key.ID, AuthMethod: "api_key", IsAdmin: true}, nil
	}
	user, err := s.store.GetUserByID(ctx, key.UserID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return Principal{}, ErrUnauthenticated
		}
		return Principal{}, fmt.Errorf("load API key user: %w", err)
	}
	if user.Disabled {
		return Principal{}, ErrUnauthenticated
	}
	return Principal{
		User: user, APIKeyID: key.ID,
		AuthMethod: "api_key", IsAdmin: user.IsAdmin,
	}, nil
}

// authenticateOIDCToken verifies a provider-issued access token (JOSE typ
// at+jwt, signature, issuer, expiry via the shared JWKS key set) and
// resolves it to the local user through the exact issuer+subject binding.
// ID tokens are refused even from the configured issuer: they prove a
// browser login to phebs, not that the presenter is entitled to act as
// the MCP resource's caller. An unknown binding is ErrUnauthenticated; a
// browser OIDC login must have provisioned the account first.
func (s *Service) authenticateOIDCToken(r *http.Request, token string) (Principal, error) {
	ctx := r.Context()
	// Distinguish access tokens from ID tokens before any signature work
	// (MCP authorization spec, Token Handling; RFC 9068 §5). A JWT access
	// token declares typ "at+jwt" or "application/at+jwt"; media type values
	// compare case-insensitively (RFC 7515 §4.1.9). An absent or different
	// typ is refused — OpenID Connect ID tokens carry "JWT" or none — so a
	// login credential from the configured issuer can never pass as an
	// access token, whatever its audience.
	header, err := parseJOSEHeader(token)
	if err != nil || !isAccessTokenTyp(header.Typ) {
		return Principal{}, ErrUnauthenticated
	}
	verified, err := s.bearerVerifier.Verify(ctx, token)
	if err != nil {
		return Principal{}, ErrUnauthenticated
	}
	// Any configured audience present in the token grants access (RFC 8707
	// semantics); an empty or unrecognized audience list is refused.
	allowed := false
	for _, aud := range verified.Audience {
		if s.bearerAudiences[aud] {
			allowed = true
			break
		}
	}
	if !allowed {
		return Principal{}, ErrUnauthenticated
	}
	user, err := s.store.GetUserByOIDCIdentity(ctx, s.cfg.OIDC.IssuerURL, verified.Subject)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			return Principal{}, fmt.Errorf("load OIDC token user: %w", err)
		}
		return Principal{}, ErrUnauthenticated
	}
	if user.Disabled {
		return Principal{}, ErrUnauthenticated
	}
	return Principal{User: user, AuthMethod: "oidc_token", IsAdmin: user.IsAdmin}, nil
}

// bearerTokenCap bounds a Bearer credential at the MCP endpoint: real JWT
// access tokens run to a few kilobytes, so the API-key cap of 512 is
// raised here only, keeping the DoS bound on every other route.
const bearerTokenCap = 4096

// AuthenticateMCP is the MCP endpoint's credential boundary. It accepts a
// provider access token (when accept_bearer_tokens is on) or everything
// Authenticate accepts; a JWT-shaped token never falls through to the
// API-key lookup, and no invalid Authorization header ever falls back to
// a session cookie. Outside /api/mcp the ordinary Authenticate applies,
// so a provider token authenticates nothing but MCP.
func (s *Service) AuthenticateMCP(r *http.Request) (Principal, error) {
	if s.bearerVerifier == nil {
		return s.Authenticate(r)
	}
	values := r.Header.Values("Authorization")
	if len(values) == 0 {
		return s.Authenticate(r)
	}
	if len(values) != 1 {
		return Principal{}, ErrUnauthenticated
	}
	fields := strings.Fields(values[0])
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") || len(fields[1]) > bearerTokenCap {
		return Principal{}, ErrUnauthenticated
	}
	if strings.HasPrefix(fields[1], "eyJ") {
		return s.authenticateOIDCToken(r, fields[1])
	}
	return s.authenticateBearer(r.Context(), fields[1])
}

// RequireMCP is Require for the MCP endpoint: it authenticates through
// AuthenticateMCP, so a provider access token is admitted here and only
// here.
func (s *Service) RequireMCP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, err := s.AuthenticateMCP(r)
		if err != nil {
			status := http.StatusInternalServerError
			message := "authentication unavailable"
			if errors.Is(err, ErrUnauthenticated) {
				status = http.StatusUnauthorized
				message = "authentication required"
			}
			writeError(w, status, message)
			return
		}
		if principal.AuthMethod == "session" && isUnsafe(r.Method) && !s.validCSRF(r) {
			writeError(w, http.StatusForbidden, ErrInvalidCSRF.Error())
			return
		}
		ctx := context.WithValue(r.Context(), principalContextKey{}, principal)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Require establishes a Principal and enforces CSRF on unsafe browser-session
// requests. Bearer clients are not vulnerable to ambient-cookie CSRF.
func (s *Service) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, err := s.Authenticate(r)
		if err != nil {
			status := http.StatusInternalServerError
			message := "authentication unavailable"
			if errors.Is(err, ErrUnauthenticated) {
				status = http.StatusUnauthorized
				message = "authentication required"
			}
			writeError(w, status, message)
			return
		}
		if principal.AuthMethod == "session" && isUnsafe(r.Method) && !s.validCSRF(r) {
			writeError(w, http.StatusForbidden, ErrInvalidCSRF.Error())
			return
		}
		ctx := context.WithValue(r.Context(), principalContextKey{}, principal)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Identify attaches a principal when the request authenticates successfully,
// but preserves public access when it does not. It is intentionally narrower
// than Require: public handlers must still decide which response fields are
// safe without a principal, and invalid credentials never reveal protected
// state through a distinguishable response.
func (s *Service) Identify(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, err := s.Authenticate(r)
		if err == nil {
			ctx := context.WithValue(r.Context(), principalContextKey{}, principal)
			r = r.WithContext(ctx)
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Service) validCSRF(r *http.Request) bool {
	want := s.sessions.GetString(r.Context(), sessionCSRF)
	got := r.Header.Get("X-CSRF-Token")
	return want != "" && len(got) <= 256 && secureEqual(want, got)
}

func isUnsafe(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return false
	default:
		return true
	}
}

// joseHeader decodes only the protected header of a compact JWS. It does
// not verify the signature; callers must still verify through the JWKS
// key set before trusting any claim.
type joseHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
}

func parseJOSEHeader(token string) (joseHeader, error) {
	dot := strings.IndexByte(token, '.')
	if dot <= 0 {
		return joseHeader{}, errors.New("malformed compact JWS")
	}
	raw, err := base64.RawURLEncoding.DecodeString(token[:dot])
	if err != nil {
		return joseHeader{}, err
	}
	var h joseHeader
	if err := json.Unmarshal(raw, &h); err != nil {
		return joseHeader{}, err
	}
	return h, nil
}

// isAccessTokenTyp reports whether a JOSE typ header names a JWT access
// token under RFC 9068 §5: "at+jwt" or "application/at+jwt", compared
// case-insensitively as media types are (RFC 7515 §4.1.9).
func isAccessTokenTyp(typ string) bool {
	typ = strings.ToLower(strings.TrimSpace(typ))
	return typ == "at+jwt" || typ == "application/at+jwt"
}
