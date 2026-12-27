// Package config defines and loads the phebs YAML config schema (T1.1).
//
// See docs/config.example.yaml for the annotated reference.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/bmeddeb/phebs/internal/analysisunit"
	"github.com/bmeddeb/phebs/internal/packrelease"
	"github.com/bmeddeb/phebs/internal/reponame"
	"github.com/bmeddeb/phebs/internal/servicecatalog"
	"gopkg.in/yaml.v3"
)

type Config struct {
	Storage      Storage      `yaml:"storage,omitempty"`
	Server       Server       `yaml:"server"`
	Auth         Auth         `yaml:"auth"`
	Sync         Sync         `yaml:"sync"`
	Indexing     Indexing     `yaml:"indexing"`
	Diagnostics  Diagnostics  `yaml:"diagnostics"`
	Webhook      Webhook      `yaml:"webhook"`
	Audit        Audit        `yaml:"audit"`
	Analytics    Analytics    `yaml:"analytics"`
	ProofBundles ProofBundles `yaml:"proof_bundles"`
	Lifecycle    Lifecycle    `yaml:"lifecycle"`
	ManagedSCIP  *ManagedSCIP `yaml:"managed_scip"`
	Experimental Experimental `yaml:"experimental"`
	// Permissions enables permission-aware search (T10.3) when the block is
	// present: non-administrators then see only public repositories, the
	// repositories their mapped code-host identities grant, and
	// always_visible matches. Omit the block to keep every authenticated
	// user seeing everything (the single-tenant default).
	Permissions        *Permissions             `yaml:"permissions"`
	Connections        []Connection             `yaml:"connections"`
	ManagedConnections *ManagedConnectionPolicy `yaml:"managed_connections,omitempty"`
	// Contexts are named repo sets for `context:<name>` search filters
	// (T8.1): name → glob patterns matched against full repo names
	// ("github.com/acme/api-*"; `*` does not cross `/`).
	Contexts map[string][]string `yaml:"contexts"`
	// Revisions is an explicit per-repository allowlist of additional Git
	// branches/tags. HEAD remains implicit; each inner map is the selector
	// accepted by `rev:<selector>` to a full refs/heads/* or refs/tags/* ref.
	Revisions RevisionAllowlist `yaml:"revisions"`
	// ManagedRevisions delegates only these exact repository names to the
	// administrator editor. Ownership is fixed for the life of the server.
	ManagedRevisions []string `yaml:"managed_revisions,omitempty"`
	// AnalysisUnits names at most one exact semantic service scope per
	// repository. T30.2 commits its identity with index state; T30.3 makes the
	// physical zoekt corpus honor the selected paths.
	AnalysisUnits map[string]analysisunit.Config `yaml:"analysis_units"`
	// ServiceCatalogs explicitly selects one v2 base authority per repository.
	// When absent, T33.2 imports the committed analysis-unit-v1 state instead.
	ServiceCatalogs map[string]ServiceCatalog `yaml:"service_catalogs"`
	// ReleaseSelection names the signed PackRelease records admitted at startup
	// (T48.2). An absent Path falls back to the signed records shipped in a
	// release package beside the executable (T48.6, PackageDefault); a build
	// without that layout admits no released pack and adds no pack work. A
	// provisional extraction switch is never a path to this ordinary/released
	// admission set.
	ReleaseSelection ReleaseSelection `yaml:"release_selection"`
}

// ReleaseSelection is the operator-controlled signed-release admission block
// consumed once at the admitted startup boundary. See docs/PACK_MANIFEST.md
// section 4: the release record, not a self-asserted manifest or card field,
// determines what may load. Only a record that verifies against Keys and
// carries the released lifecycle status enters the ordinary admission set.
type ReleaseSelection struct {
	// Path is a directory of signed PackRelease JSON records. Empty admits no
	// released pack and performs no read. When set, the directory must exist
	// and every record it holds must verify; a malformed or unverifiable record
	// refuses startup rather than being skipped.
	Path string `yaml:"path"`
	// Keys is the ed25519 trust anchor. A record signed by a key absent here is
	// refused. The ring is never populated from a record's own key material.
	Keys []ReleaseKey `yaml:"keys"`
	// ArtifactsPath is the directory holding the card, manifest and validation
	// artifacts the admitted records reference. Startup censuses it once at the
	// admitted boundary: the bytes present derive the referenced-artifacts root
	// digest each record must name and the resolver its references are checked
	// against, while the running implementation identity is derived from the
	// binary itself. Required whenever Path is set, so a load is always bound
	// to the artifacts actually present rather than to an asserted root. The
	// field is inert while Path is empty, so an artifact directory can be
	// staged before its release records arrive.
	ArtifactsPath string `yaml:"artifacts_path"`
	// Revoked lists release_ids withdrawn by operator decision: a suspension,
	// revocation or supersession recorded out of band. Listing the record that
	// governs its pack withdraws that pack, which is the supported suspension
	// and rollback control. Withdrawal never falls back to an older released
	// record in the same directory; a rollback is a newly signed record. Each
	// entry must match a release_id's grammar and must be unique. The list is
	// inert while Path is empty, so a revocation can be staged before the
	// selection directory is configured.
	Revoked []string `yaml:"revoked"`
	// PackageDefault governs the T48.6 package default used when Path is
	// empty: "" or "auto" admits the signed records shipped in the release
	// package beside the running executable (packs/selection and
	// packs/artifacts), verified against the in-tree release trust anchor;
	// "off" keeps startup dark without reading anything. A build with no
	// package layout stays dark either way. Revoked still applies.
	PackageDefault string `yaml:"package_default"`
}

// Release package default modes for ReleaseSelection.PackageDefault.
const (
	ReleasePackageDefaultAuto = "auto"
	ReleasePackageDefaultOff  = "off"
)

// ReleaseKey binds an approved key identifier to its base64-encoded ed25519
// public key.
type ReleaseKey struct {
	ID        string `yaml:"id"`
	PublicKey string `yaml:"public_key"`
}

// ManagedSCIP selects a trusted, digest-bound local installation. It never
// accepts tool commands, flags or browser-controlled installation paths.
type ManagedSCIP struct {
	Manifest string `yaml:"manifest"`
	SHA256   string `yaml:"sha256"`
}

const (
	ServiceCatalogRuntimeV2 = "v2"
	ServiceCatalogRuntimeV3 = "v3"
)

// ServiceCatalog selects one exact normalized catalog input. Both kinds use an
// absolute local Path; committed content must declare the indexed HEAD as its
// Version, while operator content uses the explicit configured Version. Runtime
// is an explicit v3 opt-in; omission preserves v2. T33.2 deliberately installs
// no build-system or directory adapter.
type ServiceCatalog struct {
	Kind    string `yaml:"kind" json:"kind"`
	ID      string `yaml:"id" json:"id"`
	Version string `yaml:"version,omitempty" json:"version,omitempty"`
	Path    string `yaml:"path" json:"path"`
	Runtime string `yaml:"runtime,omitempty" json:"runtime,omitempty"`
}

func (catalog ServiceCatalog) RuntimeVersion() string {
	if catalog.Runtime == "" {
		return ServiceCatalogRuntimeV2
	}
	return catalog.Runtime
}

// MaxIndexedRevisions is the total per-repository revision ceiling, including
// the implicit HEAD revision. Keeping the cap here makes config admission and
// index execution share one resource bound.
const MaxIndexedRevisions = 8

// RevisionAllowlist maps repository name -> query selector -> full Git ref.
// A repository not present in the map retains the HEAD-only default.
type RevisionAllowlist map[string]map[string]string

// Experimental contains opt-in work whose validation gate has not passed.
// Options here must remain off by default and must not be promoted without a
// superseding PLAN decision.
type Experimental struct {
	// ProvisionalProtoExtraction enables the T12 declared-protobuf reader.
	// T11.1 remains STOP/not established and its repo/path lineage is not the
	// canonical descriptor/module lineage required to complete T12.3.
	ProvisionalProtoExtraction bool `yaml:"provisional_proto_extraction"`
	// TypedScopeReservations is the deprecated T47.2d opt-in for the corrected
	// typed-partition reservation policy. PHEBS-36 promoted that policy to
	// indexing.typed_scope_reservations (default on), so for ordinary serve
	// this switch is redundant and true cannot be combined with an explicit
	// indexing false. The pinned T422 semantic launch still reads it alone, so
	// its custodied identities reconstruct byte-exactly.
	TypedScopeReservations bool `yaml:"typed_scope_reservations"`
	// ProvisionalThriftExtraction enables the T19 Thrift protocol pack
	// (thrift-contract declarations and thrift-consumer Go evidence). Rule
	// validation is the T19.1 spike; the same provisional repo/path lineage
	// limitation applies.
	ProvisionalThriftExtraction bool `yaml:"provisional_thrift_extraction"`
	// ProvisionalThriftFieldExtraction enables the T22 thriftrw and Apache
	// Thrift field-reference reader. It is a separate dark capability because
	// committed SCIP input and canonical package lineage have different
	// coverage and identity semantics from the T19 declaration/consumer pack.
	ProvisionalThriftFieldExtraction bool `yaml:"provisional_thrift_field_extraction"`
	// ProvisionalKafkaExtraction enables the T23 Kafka topic-evidence pack
	// (kafka-producer and kafka-consumer planes). Rule validation is the
	// T23.1 spike; the pack is abstention-dominant by design and the same
	// provisional repo/path lineage limitation applies.
	ProvisionalKafkaExtraction bool `yaml:"provisional_kafka_extraction"`
}

type Sync struct {
	// CleanupOrphans deletes repo rows and mirrors no connection claims
	// (mirrors upstream's isAutoCleanupDisabled semantics, default off).
	CleanupOrphans bool `yaml:"cleanup_orphans"`
	// PollInterval is the job-runner poll cadence (Go duration, default
	// "15s"). Lower it when watch mode should feel instant.
	PollInterval string `yaml:"poll_interval"`
	// ResyncInterval re-syncs remote connections on a cadence (T7.5).
	// Go duration, default "1h"; "0" disables.
	ResyncInterval string `yaml:"resync_interval"`
}

// Indexing controls operator diagnostics for the OOM-isolated zoekt builder.
type Indexing struct {
	// Verbose forwards child stdout/stderr and parent phase transitions to the
	// phebs log. It is disabled by default because large builds can be noisy.
	Verbose bool `yaml:"verbose"`
	// TypedScopeReservations selects the corrected T47.2d typed-partition
	// reservation policy, which weighs a typed partition by its validated
	// TypedScope.Records (minimum one) instead of the historical weight-one
	// sliver. PHEBS-36 promotes it: nil (omitted) means on. An explicit false
	// restores the historical extraction policy identity byte-exactly as the
	// operator rollback.
	TypedScopeReservations *bool `yaml:"typed_scope_reservations"`
}

// TypedScopeReservations reports the effective typed-scope reservation policy
// for ordinary serve: on unless indexing.typed_scope_reservations is
// explicitly false. The deprecated experimental.typed_scope_reservations
// switch can only agree with that default; Validate rejects a contradiction.
func (c *Config) TypedScopeReservations() bool {
	if c.Indexing.TypedScopeReservations != nil {
		return *c.Indexing.TypedScopeReservations
	}
	return true
}

// Diagnostics controls bounded, source-free operational receipts. These
// switches are restart-bound and independent of indexing.verbose because the
// latter may forward substantial child-process output.
type Diagnostics struct {
	Jobs             bool `yaml:"jobs"`
	Candidates       bool `yaml:"candidates"`
	Extraction       bool `yaml:"extraction"`
	ExtractorDetails bool `yaml:"extractor_details"`
}

// Webhook configures POST /api/webhook (T7.4).
type Webhook struct {
	// Secret verifies X-Hub-Signature-256 payload signatures; empty leaves
	// the endpoint disabled. ${ENV} references are expanded.
	Secret string `yaml:"secret"`
}

// Audit configures the append-only action log (T10.1). Recording is always
// on; only retention is tunable.
type Audit struct {
	// Retention prunes audit events older than this Go duration.
	// Default "2160h" (90 days); "0" keeps events forever.
	Retention string `yaml:"retention"`
}

// RetentionFor returns the parsed audit retention; 0 means keep forever.
func (a Audit) RetentionFor() time.Duration {
	return retention(a.Retention, 90*24*time.Hour)
}

// Analytics configures local usage events (T10.2). Recording is always on
// and never leaves the machine (zero telemetry).
type Analytics struct {
	// Retention prunes usage events older than this Go duration.
	// Default "8760h" (365 days); "0" keeps events forever.
	Retention string `yaml:"retention"`
}

// ProofBundles configures lifecycle for immutable proof answers. Retention is
// opt-in because proof extraction itself is validation-gated and default-dark.
type ProofBundles struct {
	// Retention expires bundles this long after their most recent successful
	// materialization. Empty or "0" disables expiry.
	Retention string `yaml:"retention"`
}

// Lifecycle controls T35's owner-separated bounded maintenance. Safety
// admission at the hard disk watermark remains active when collection is
// disabled.
type Lifecycle struct {
	Enabled *bool `yaml:"enabled"`
}

// EnabledFor reports the default-on collection posture. A pointer preserves
// the semantic distinction between omission and an explicit false value.
func (l Lifecycle) EnabledFor() bool {
	return l.Enabled == nil || *l.Enabled
}

// RetentionFor returns the parsed proof-bundle retention; 0 means disabled.
func (p ProofBundles) RetentionFor() time.Duration {
	return retention(p.Retention, 0)
}

// RetentionFor returns the parsed usage retention; 0 means keep forever.
func (a Analytics) RetentionFor() time.Duration {
	return retention(a.Retention, 365*24*time.Hour)
}

// Permissions maps phebs users to code-host identities and declares repos
// visible to everyone. Identities are "<host>:<login>" where <host> is the
// repo-name prefix that host produces ("github.com:bmeddeb",
// "gitea.example.com:ben", "git.example.com/gitlab:ben" for a path-hosted
// instance); matching is case-insensitive.
type Permissions struct {
	// Users maps a phebs user's email to their code-host identities.
	Users map[string][]string `yaml:"users"`
	// AlwaysVisible are repo-name globs every authenticated user may see —
	// the escape hatch for repos with no code-host ACL source (type git,
	// local watches). `*` does not cross `/`.
	AlwaysVisible []string `yaml:"always_visible"`
}

func retention(raw string, def time.Duration) time.Duration {
	if raw == "" {
		return def
	}
	if raw == "0" {
		return 0
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 { // validation guarantees this branch is dead
		return def
	}
	return d
}

// Interval returns the parsed poll cadence; validation guarantees the
// string parses, so the default only covers the empty case.
func (s Sync) Interval() time.Duration {
	if d, err := time.ParseDuration(s.PollInterval); err == nil && d > 0 {
		return d
	}
	return 15 * time.Second
}

// ResyncEvery returns the parsed re-sync cadence; 0 means disabled.
func (s Sync) ResyncEvery() time.Duration {
	if s.ResyncInterval == "" {
		return time.Hour
	}
	if s.ResyncInterval == "0" {
		return 0
	}
	d, err := time.ParseDuration(s.ResyncInterval)
	if err != nil || d < 0 { // validation guarantees this branch is dead
		return time.Hour
	}
	return d
}

type Server struct {
	// Addr is the listen address. Default "127.0.0.1:3070"; deployments that
	// intentionally expose phebs should configure a trusted TLS proxy.
	Addr string `yaml:"addr"`
	// DataDir holds all state: shards at <DataDir>/index, bare repos at
	// <DataDir>/repos/<host>/<path>.git, the embedded DB at <DataDir>/db.
	// Default "~/.phebs".
	DataDir string `yaml:"data_dir"`
	// SecurityHeaders enables the hardening response headers on every HTTP
	// response: X-Content-Type-Options: nosniff, X-Frame-Options: DENY,
	// Referrer-Policy: no-referrer, and a conservative Content-Security-Policy
	// (the embedded UI serves from 'self'; no HSTS, since docs tell operators
	// to terminate TLS at a reverse proxy). Default true; set to false when a
	// reverse proxy or other operator tooling manages these headers instead.
	SecurityHeaders *bool `yaml:"security_headers"`
}

// SecurityHeadersEnabled reports whether the hardening response headers are
// emitted. It defaults to true; explicit false opts out.
func (s Server) SecurityHeadersEnabled() bool {
	return s.SecurityHeaders == nil || *s.SecurityHeaders
}

type Auth struct {
	// APIKey is the legacy bearer token. Epic 9 imports only its hash into the
	// api_key table; new clients should create individually revocable keys.
	APIKey string `yaml:"api_key"`
	// CookieSecure controls the Secure attribute on browser session cookies.
	// It defaults to true. Plain-HTTP local development must explicitly opt
	// out; the default listener may be exposed beyond loopback.
	CookieSecure *bool `yaml:"cookie_secure"`
	// SessionLifetime is an absolute SCS session lifetime (default 12h).
	SessionLifetime string `yaml:"session_lifetime"`
	// TrustedProxies contains CIDRs for reverse-proxy hops. An
	// X-Forwarded-For chain is considered only when the direct peer is in one
	// of these networks; forwarded headers from every other peer are ignored.
	TrustedProxies []string      `yaml:"trusted_proxies"`
	BootstrapUser  BootstrapUser `yaml:"bootstrap_user"`
	OIDC           OIDC          `yaml:"oidc"`
}

// BootstrapUser creates the first local administrator, once. The password is
// environment-expandable and is hashed before the user is persisted.
type BootstrapUser struct {
	Email       string `yaml:"email"`
	DisplayName string `yaml:"display_name"`
	Password    string `yaml:"password"`
}

// IsZero reports whether no bootstrap user was configured.
func (u BootstrapUser) IsZero() bool { return u == BootstrapUser{} }

// OIDC configures one OpenID Connect provider. Provider discovery, ID-token
// verification, nonce checking, and PKCE are handled by coreos/go-oidc.
type OIDC struct {
	IssuerURL    string   `yaml:"issuer_url"`
	ClientID     string   `yaml:"client_id"`
	ClientSecret string   `yaml:"client_secret"`
	RedirectURL  string   `yaml:"redirect_url"`
	Scopes       []string `yaml:"scopes"`
	// AcceptBearerTokens enables Bearer JWT authentication at the MCP
	// endpoint (/api/mcp) beside phebs API keys. A token starting with
	// the JWT "eyJ" prefix is verified against the provider's JWKS
	// (signature, iss, exp), must be an access token (JOSE header typ
	// "at+jwt" or "application/at+jwt", case-insensitive; an absent typ and
	// ID tokens are refused even from the same issuer) and must carry one
	// of BearerAudiences in aud. It must map to an existing, enabled
	// issuer+subject user binding, so browser OIDC login provisions the
	// account before its tokens authenticate anything. Nothing in this
	// path falls back to a browser session or an API key.
	AcceptBearerTokens bool `yaml:"accept_bearer_tokens"`
	// BearerAudiences lists accepted JWT audience values: the Phebs MCP
	// resource identifier(s) the provider issues access tokens for — the
	// endpoint URL, or a name configured at the IdP for it. Required
	// (non-empty) when AcceptBearerTokens is true, with no default, so an
	// operator cannot silently accept every token the provider minted for
	// this client; the browser client_id is refused as an entry because
	// ID tokens carry it as aud. Ignored unless AcceptBearerTokens is true.
	BearerAudiences []string `yaml:"bearer_audiences"`
	// Deprecated: v0.3.28 shipped this key set to false. Accept that value
	// on upgrade and reject true even when OIDC login is disabled.
	AllowInsecureHTTP bool `yaml:"allow_insecure_http,omitempty"`
}

// IsZero reports whether OIDC login is disabled.
func (o OIDC) IsZero() bool {
	return o.IssuerURL == "" && o.ClientID == "" && o.ClientSecret == "" &&
		o.RedirectURL == "" && len(o.Scopes) == 0
}

// SessionDuration returns the validated absolute session lifetime.
func (a Auth) SessionDuration() time.Duration {
	if a.SessionLifetime == "" {
		return 12 * time.Hour
	}
	d, err := time.ParseDuration(a.SessionLifetime)
	if err != nil {
		return 12 * time.Hour
	}
	return d
}

// SecureCookies reports the session cookie transport policy. Secure is the
// fail-closed default; local HTTP development explicitly opts out.
func (a Auth) SecureCookies() bool {
	return a.CookieSecure == nil || *a.CookieSecure
}

// Connection declares one source of repos to sync (Epic 2 consumes these).
type Connection struct {
	Name string `yaml:"name"` // required, unique, [a-z0-9-]+
	Type string `yaml:"type"` // "github", "gitlab", "gitea", or "git"

	// code-host types. Token is a PAT; ${ENV} references are expanded so
	// secrets stay out of the file.
	Token   string   `yaml:"token"`
	Orgs    []string `yaml:"orgs"`   // github/gitea: all repos of each org
	Groups  []string `yaml:"groups"` // gitlab: all projects of each group (subgroups included)
	Users   []string `yaml:"users"`
	Repos   []string `yaml:"repos"` // explicit "owner/name" (gitlab: full project path)
	Exclude Exclude  `yaml:"exclude"`

	// github only: authenticate as a GitHub App installation instead of a
	// PAT (higher rate limits, per-install scoping).
	App GitHubApp `yaml:"app"`

	// git: clone URL of a single repository (plain absolute paths, ~/ paths,
	// and file:// URLs point at local repos). gitlab: optional http(s) base
	// URL of a self-hosted instance (default https://gitlab.com). gitea:
	// required http(s) base URL.
	URL string `yaml:"url"`
	// HTTPAuth supplies Basic authentication for an HTTP(S) generic-git
	// connection. Credentials are injected into each git invocation and are
	// never embedded in URL or persisted in the mirror config.
	HTTPAuth HTTPAuth `yaml:"http_auth"`
	// Watch (local git only): poll the repo's HEAD and re-sync/re-index
	// when it moves — live search over a working repo.
	Watch bool `yaml:"watch"`
}

// HTTPAuth is the username/password pair used by a generic HTTP(S) Git
// remote. Both fields support environment expansion.
type HTTPAuth struct {
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

// IsZero reports whether no HTTP authentication was configured.
func (a HTTPAuth) IsZero() bool { return a == HTTPAuth{} }

// IsLocalURL reports whether a git connection URL points at a repo on this
// machine (plain absolute path, an exact ~/ path, or file://).
func IsLocalURL(raw string) bool {
	return filepath.IsAbs(raw) || strings.HasPrefix(raw, "~/") ||
		strings.HasPrefix(strings.ToLower(raw), "file://")
}

// ResolveHomeRelativePath resolves one portable ~/ repository path without
// invoking a shell or admitting glob/discovery semantics. The returned
// relative path is slash-normalized and is stable across users; callers use it
// for the repository identity while Git receives the absolute path.
func ResolveHomeRelativePath(raw string) (absolute, relative string, err error) {
	if !strings.HasPrefix(raw, "~/") {
		return "", "", errors.New("home-relative path must start with ~/")
	}
	relative = strings.TrimPrefix(raw, "~/")
	if relative == "" {
		return "", "", errors.New("home-relative path must name a repository below ~/")
	}
	if strings.ContainsAny(relative, `*?[\`) {
		return "", "", errors.New("home-relative path must not contain glob metacharacters (*, ?, [, or \\)")
	}
	for _, r := range relative {
		if r < 0x20 || r == 0x7f {
			return "", "", errors.New("home-relative path contains a control character")
		}
	}
	for _, component := range strings.Split(relative, "/") {
		if component == "" || component == "." || component == ".." {
			return "", "", errors.New("home-relative path must not contain empty, '.', or '..' components")
		}
	}

	relativePath := filepath.Clean(filepath.FromSlash(relative))
	if relativePath == "." || filepath.IsAbs(relativePath) {
		return "", "", errors.New("home-relative path must name a repository below ~/")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", fmt.Errorf("resolve user home: %w", err)
	}
	home, err = filepath.Abs(home)
	if err != nil {
		return "", "", fmt.Errorf("resolve user home: %w", err)
	}
	absolute = filepath.Join(home, relativePath)
	withinHome, err := filepath.Rel(home, absolute)
	if err != nil || withinHome == ".." ||
		strings.HasPrefix(withinHome, ".."+string(filepath.Separator)) {
		return "", "", errors.New("home-relative path escapes the user home")
	}
	return absolute, filepath.ToSlash(relativePath), nil
}

// GitHubApp authenticates a github connection as an App installation.
// Exactly one of PrivateKeyPath / PrivateKey (inline PEM, ${ENV} expanded)
// is required.
type GitHubApp struct {
	ID             int64  `yaml:"id"`
	InstallationID int64  `yaml:"installation_id"`
	PrivateKeyPath string `yaml:"private_key_path"`
	PrivateKey     string `yaml:"private_key"`
}

// IsZero reports whether no app block was configured.
func (a GitHubApp) IsZero() bool { return a == GitHubApp{} }

// Exclude filters repos out of a github connection's listing.
type Exclude struct {
	Archived bool     `yaml:"archived"`
	Forks    bool     `yaml:"forks"`
	Repos    []string `yaml:"repos"` // glob patterns on "owner/name"
}

func (e Exclude) isZero() bool {
	return !e.Archived && !e.Forks && len(e.Repos) == 0
}

var nameRE = regexp.MustCompile(`^[a-z0-9-]+$`)

var managedSCIPDigestRE = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

// Load reads and validates the config at path.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	cfg, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// LoadForRecovery reads configuration for an offline backup or restore
// command. It validates the same shape and semantics as Load, but deliberately
// leaves secret references unexpanded: recovery needs the data-directory
// location and the bytes' digest, not live provider credentials.
func LoadForRecovery(path string) (*Config, []byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("read config: %w", err)
	}
	cfg, err := parse(data, false, false)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, data, nil
}

// Parse decodes and validates config bytes. Errors carry YAML line numbers:
// syntax/type/unknown-field errors from the strict decoder, semantic errors
// from the node tree.
func Parse(data []byte) (*Config, error) {
	return parse(data, true, false)
}

// ParseLiteral validates an explicitly located configuration without ambient
// secret or data-directory expansion. It shares Parse's strict decoder,
// validation and deterministic defaults, but rejects decoded dollar signs and
// requires a clean absolute data_dir before defaults can resolve HOME or cwd.
func ParseLiteral(data []byte) (*Config, error) {
	return parse(data, false, true)
}

func parse(data []byte, expandSecrets, literal bool) (*Config, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("empty config")
		}
		return nil, err
	}
	var doc yaml.Node
	// cannot fail: the strict decode above already parsed the same bytes
	_ = yaml.Unmarshal(data, &doc)
	if hasTopLevelKey(&doc, "storage") || cfg.Storage != (Storage{}) {
		if cfg.Storage.Backend == "" {
			return nil, errors.New("storage requires an explicit backend")
		}
		if literal && cfg.Storage.Backend == "postgresql" {
			return nil, errors.New("literal launch does not support postgresql")
		}
		if err := cfg.Storage.validateServer(); err != nil {
			return nil, err
		}
	}
	if literal {
		if err := literalConfigScalars(&doc); err != nil {
			return nil, err
		}
		if !filepath.IsAbs(cfg.Server.DataDir) || filepath.Clean(cfg.Server.DataDir) != cfg.Server.DataDir {
			return nil, errors.New("literal config requires an explicit clean absolute server.data_dir")
		}
	}
	// A bare `permissions:` key decodes to a nil pointer (YAML null), which
	// would silently DISABLE the enforcement its presence promises (T10.3).
	// Presence is the documented switch, so null means the empty block.
	if cfg.Permissions == nil && hasTopLevelKey(&doc, "permissions") {
		cfg.Permissions = &Permissions{}
	}
	if err := cfg.validate(connectionLines(&doc)); err != nil {
		return nil, err
	}
	if err := cfg.applyDefaults(expandSecrets); err != nil {
		return nil, err
	}
	if err := cfg.prepareConnectionPolicy(expandSecrets); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// The existing node tree already contains escaped string values. Binary
// scalars additionally decode base64 when assigned to Config's string fields.
// Visit Content only: each alias target is already present at its declaration.
func literalConfigScalars(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		value := node.Value
		if node.Tag == "!!binary" {
			if err := node.Decode(&value); err != nil {
				return err
			}
		}
		if strings.Contains(value, "$") {
			return fmt.Errorf("line %d: literal config scalar must not contain a dollar sign", node.Line)
		}
	}
	for _, child := range node.Content {
		if err := literalConfigScalars(child); err != nil {
			return err
		}
	}
	return nil
}

// hasTopLevelKey reports whether the document's root mapping contains key.
func hasTopLevelKey(doc *yaml.Node, key string) bool {
	if len(doc.Content) == 0 {
		return false
	}
	root := doc.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == key {
			return true
		}
	}
	return false
}

// connectionLines returns the YAML line of each entry under "connections".
func connectionLines(doc *yaml.Node) []int {
	if len(doc.Content) == 0 {
		return nil
	}
	root := doc.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "connections" {
			seq := root.Content[i+1]
			lines := make([]int, len(seq.Content))
			for j, item := range seq.Content {
				lines[j] = item.Line
			}
			return lines
		}
	}
	return nil
}

func (c *Config) validate(lines []int) error {
	var errs []error
	if m := c.ManagedSCIP; m != nil {
		if !filepath.IsAbs(m.Manifest) || filepath.Clean(m.Manifest) != m.Manifest || len(m.Manifest) > 4096 ||
			strings.ContainsAny(m.Manifest, ":\x00\r\n") || !managedSCIPDigestRE.MatchString(m.SHA256) {
			errs = append(errs, errors.New("managed_scip requires a clean absolute manifest path without ':' or control characters and an explicit sha256 digest"))
		}
	}
	if c.Diagnostics.ExtractorDetails && !c.Diagnostics.Extraction {
		errs = append(errs, errors.New(
			"diagnostics.extractor_details requires diagnostics.extraction",
		))
	}
	fail := func(i int, format string, args ...any) {
		line := 0
		if i < len(lines) {
			line = lines[i]
		}
		errs = append(errs, fmt.Errorf("line %d: connections[%d]: %s", line, i, fmt.Sprintf(format, args...)))
	}

	if c.Sync.PollInterval != "" {
		if d, err := time.ParseDuration(c.Sync.PollInterval); err != nil || d <= 0 {
			errs = append(errs, fmt.Errorf("sync.poll_interval %q: not a positive Go duration", c.Sync.PollInterval))
		}
	}
	if ri := c.Sync.ResyncInterval; ri != "" && ri != "0" {
		if d, err := time.ParseDuration(ri); err != nil || d <= 0 {
			errs = append(errs, fmt.Errorf("sync.resync_interval %q: not a positive Go duration (or \"0\" to disable)", ri))
		}
	}
	for field, raw := range map[string]string{
		"audit.retention": c.Audit.Retention, "analytics.retention": c.Analytics.Retention,
		"proof_bundles.retention": c.ProofBundles.Retention,
	} {
		if raw != "" && raw != "0" {
			if d, err := time.ParseDuration(raw); err != nil || d <= 0 {
				errs = append(errs, fmt.Errorf("%s %q: not a positive Go duration (or \"0\" to keep forever)", field, raw))
			}
		}
	}
	if raw := c.Auth.SessionLifetime; raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d < 15*time.Minute || d > 30*24*time.Hour {
			errs = append(errs, fmt.Errorf("auth.session_lifetime %q: must be a Go duration from 15m through 720h", raw))
		}
	}
	for _, cidr := range c.Auth.TrustedProxies {
		if strings.TrimSpace(cidr) != cidr || cidr == "" {
			errs = append(errs, fmt.Errorf("auth.trusted_proxies entry %q must be a CIDR without surrounding whitespace", cidr))
			continue
		}
		if _, _, err := net.ParseCIDR(cidr); err != nil {
			errs = append(errs, fmt.Errorf("auth.trusted_proxies entry %q must be a valid CIDR", cidr))
		}
	}
	if bootstrap := c.Auth.BootstrapUser; !bootstrap.IsZero() {
		if strings.TrimSpace(bootstrap.Email) == "" || bootstrap.Password == "" {
			errs = append(errs, errors.New("auth.bootstrap_user requires email and password"))
		}
	}
	if c.Auth.OIDC.AllowInsecureHTTP {
		errs = append(errs, errors.New("remove auth.oidc.allow_insecure_http and use HTTPS for issuer_url and redirect_url outside loopback"))
	}
	if oidc := c.Auth.OIDC; !oidc.IsZero() {
		if oidc.IssuerURL == "" || oidc.ClientID == "" || oidc.ClientSecret == "" || oidc.RedirectURL == "" {
			errs = append(errs, errors.New("auth.oidc requires issuer_url, client_id, client_secret, and redirect_url"))
		} else {
			if err := validateAuthURL("issuer_url", oidc.IssuerURL); err != nil {
				errs = append(errs, err)
			}
			if err := validateAuthURL("redirect_url", oidc.RedirectURL); err != nil {
				errs = append(errs, err)
			}
		}
		for _, scope := range oidc.Scopes {
			if strings.TrimSpace(scope) == "" || strings.ContainsAny(scope, " \t\r\n") {
				errs = append(errs, fmt.Errorf("auth.oidc scope %q must be one non-empty token", scope))
			}
		}
		if oidc.AcceptBearerTokens {
			if len(oidc.BearerAudiences) == 0 {
				errs = append(errs, errors.New("auth.oidc.accept_bearer_tokens requires at least one bearer_audiences entry (the Phebs MCP resource identifier)"))
			}
			for _, aud := range oidc.BearerAudiences {
				if strings.TrimSpace(aud) == "" || strings.ContainsAny(aud, " \t\r\n") {
					errs = append(errs, fmt.Errorf("auth.oidc bearer_audiences entry %q must be one non-empty token", aud))
				}
				if aud == oidc.ClientID {
					errs = append(errs, errors.New("auth.oidc bearer_audiences must not list client_id: ID tokens carry it as aud, so the MCP resource could not tell them from access tokens"))
				}
			}
		} else if len(oidc.BearerAudiences) > 0 {
			errs = append(errs, errors.New("auth.oidc.bearer_audiences requires accept_bearer_tokens: true"))
		}
	}

	if p := c.Permissions; p != nil {
		for email, identities := range p.Users {
			if !strings.Contains(email, "@") || strings.TrimSpace(email) != email || email == "" {
				errs = append(errs, fmt.Errorf("permissions.users: key %q must be an email address", email))
			}
			for _, id := range identities {
				// The host part is the repo-name prefix, which keeps its
				// subpath for path-hosted instances ("git.example.com/gitlab"),
				// so "/" is legal before the colon. The login never has one.
				host, login, ok := strings.Cut(id, ":")
				if !ok || host == "" || login == "" || strings.ContainsAny(id, " \t\r\n") || strings.Contains(login, "/") {
					errs = append(errs, fmt.Errorf("permissions.users[%s]: identity %q must be \"<host>:<login>\"", email, id))
				}
			}
		}
		for _, pat := range p.AlwaysVisible {
			if _, err := path.Match(pat, "x/y"); err != nil {
				errs = append(errs, fmt.Errorf("permissions.always_visible: bad pattern %q: %v", pat, err))
			}
		}
	}

	for name, patterns := range c.Contexts {
		if !nameRE.MatchString(name) {
			errs = append(errs, fmt.Errorf("contexts: name %q must match %s", name, nameRE))
		}
		if len(patterns) == 0 {
			errs = append(errs, fmt.Errorf("contexts: %q has no repo patterns", name))
		}
		for _, pat := range patterns {
			if _, err := path.Match(pat, "x/y"); err != nil {
				errs = append(errs, fmt.Errorf("contexts: %q: bad pattern %q: %v", name, pat, err))
			}
		}
	}

	managed := make(map[string]bool, len(c.ManagedRevisions))
	for _, repo := range c.ManagedRevisions {
		if err := reponame.Validate(repo); err != nil {
			errs = append(errs, fmt.Errorf("managed_revisions: repository %q: %w", repo, err))
		}
		if managed[repo] {
			errs = append(errs, fmt.Errorf("managed_revisions: duplicate repository %q", repo))
		}
		if _, inline := c.Revisions[repo]; inline {
			errs = append(errs, fmt.Errorf("managed_revisions: repository %q also has inline revisions", repo))
		}
		managed[repo] = true
	}
	revisionRepos := make([]string, 0, len(c.Revisions))
	for repo := range c.Revisions {
		revisionRepos = append(revisionRepos, repo)
	}
	sort.Strings(revisionRepos)
	for _, repo := range revisionRepos {
		if err := ValidateRevisionMappings(repo, c.Revisions[repo]); err != nil {
			errs = append(errs, err)
		}
	}

	analysisUnitRepos := make([]string, 0, len(c.AnalysisUnits))
	for repo := range c.AnalysisUnits {
		analysisUnitRepos = append(analysisUnitRepos, repo)
	}
	sort.Strings(analysisUnitRepos)
	for _, repo := range analysisUnitRepos {
		scope := c.AnalysisUnits[repo].Scope(repo)
		if _, err := scope.Canonical(); err != nil {
			errs = append(errs, fmt.Errorf("analysis_units[%s]: %v", repo, err))
		}
	}

	if c.Experimental.TypedScopeReservations && c.Indexing.TypedScopeReservations != nil &&
		!*c.Indexing.TypedScopeReservations {
		errs = append(errs, errors.New(
			"experimental.typed_scope_reservations: true contradicts indexing.typed_scope_reservations: false; remove the deprecated experimental switch",
		))
	}

	serviceCatalogRepos := make([]string, 0, len(c.ServiceCatalogs))
	relationshipExtractionEnabled := c.Experimental.ProvisionalProtoExtraction ||
		c.Experimental.ProvisionalThriftExtraction
	for repo := range c.ServiceCatalogs {
		serviceCatalogRepos = append(serviceCatalogRepos, repo)
	}
	sort.Strings(serviceCatalogRepos)
	for _, repo := range serviceCatalogRepos {
		selection := c.ServiceCatalogs[repo]
		if err := reponame.Validate(repo); err != nil {
			errs = append(errs, fmt.Errorf(
				"service_catalogs: repository %q is not canonical", repo,
			))
		}
		switch selection.Kind {
		case servicecatalog.AuthorityCommitted:
			if selection.Version != "" {
				errs = append(errs, fmt.Errorf(
					"service_catalogs[%s]: committed version is the indexed HEAD and must be omitted",
					repo,
				))
			}
			if err := servicecatalog.ValidateAuthority(servicecatalog.Authority{
				Kind: selection.Kind, ID: selection.ID,
				Version: strings.Repeat("0", 40),
			}); err != nil {
				errs = append(errs, fmt.Errorf("service_catalogs[%s]: %v", repo, err))
			}
			if !validAbsoluteConfigPath(selection.Path) {
				errs = append(errs, fmt.Errorf(
					"service_catalogs[%s]: committed path must be absolute, clean, and unpadded",
					repo,
				))
			}
		case servicecatalog.AuthorityOperator:
			if err := servicecatalog.ValidateAuthority(servicecatalog.Authority{
				Kind: selection.Kind, ID: selection.ID, Version: selection.Version,
			}); err != nil {
				errs = append(errs, fmt.Errorf("service_catalogs[%s]: %v", repo, err))
			}
			if !validAbsoluteConfigPath(selection.Path) {
				errs = append(errs, fmt.Errorf(
					"service_catalogs[%s]: operator path must be absolute, clean, and unpadded",
					repo,
				))
			}
		default:
			errs = append(errs, fmt.Errorf(
				"service_catalogs[%s]: kind must be %q or %q",
				repo, servicecatalog.AuthorityCommitted, servicecatalog.AuthorityOperator,
			))
		}
		if runtime := selection.RuntimeVersion(); runtime != ServiceCatalogRuntimeV2 &&
			runtime != ServiceCatalogRuntimeV3 {
			errs = append(errs, fmt.Errorf(
				"service_catalogs[%s]: runtime must be %q or %q",
				repo, ServiceCatalogRuntimeV2, ServiceCatalogRuntimeV3,
			))
		} else if runtime == ServiceCatalogRuntimeV3 && !relationshipExtractionEnabled {
			errs = append(errs, fmt.Errorf(
				"service_catalogs[%s]: runtime %q requires provisional protobuf or Thrift extraction",
				repo, ServiceCatalogRuntimeV3,
			))
		}
	}

	validateConnections(c.Connections, fail)

	seenKeyIDs := map[string]bool{}
	for i, key := range c.ReleaseSelection.Keys {
		switch {
		case strings.TrimSpace(key.ID) == "":
			errs = append(errs, fmt.Errorf("release_selection.keys[%d]: id is required", i))
		case !packrelease.ValidKeyID(key.ID):
			errs = append(errs, fmt.Errorf(
				"release_selection.keys[%d]: id %q must match [A-Za-z0-9._:/-]{1,256}, as a record's key_id does", i, key.ID))
		case seenKeyIDs[key.ID]:
			errs = append(errs, fmt.Errorf("release_selection.keys[%d]: duplicate id %q", i, key.ID))
		}
		seenKeyIDs[key.ID] = true
		if _, err := packrelease.ParsePublicKey(key.PublicKey); err != nil {
			errs = append(errs, fmt.Errorf("release_selection.keys[%d]: public_key: %w", i, err))
		}
	}

	if c.ReleaseSelection.Path != "" && !validAbsoluteConfigPath(c.ReleaseSelection.Path) {
		errs = append(errs, fmt.Errorf(
			"release_selection: path must be absolute, clean, and unpadded, got %q", c.ReleaseSelection.Path))
	}
	if c.ReleaseSelection.ArtifactsPath != "" && !validAbsoluteConfigPath(c.ReleaseSelection.ArtifactsPath) {
		errs = append(errs, fmt.Errorf(
			"release_selection: artifacts_path must be absolute, clean, and unpadded, got %q",
			c.ReleaseSelection.ArtifactsPath))
	}
	// A configured selection directory is an operator intent to admit released
	// packs, so the trust anchor that makes any record verifiable and the
	// artifact directory the admitted load is bound to must be present with it.
	// Refusing here keeps a half-configured gate from reaching startup, where
	// every record would fail closed anyway but only after the directory had
	// been read.
	if c.ReleaseSelection.Path != "" && len(c.ReleaseSelection.Keys) == 0 {
		errs = append(errs, errors.New(
			"release_selection: path is set but keys is empty, so no record could ever be admitted"))
	}
	if c.ReleaseSelection.Path != "" && c.ReleaseSelection.ArtifactsPath == "" {
		errs = append(errs, errors.New(
			"release_selection: path is set but artifacts_path is empty, so no load could ever be bound"))
	}
	switch c.ReleaseSelection.PackageDefault {
	case "", ReleasePackageDefaultAuto, ReleasePackageDefaultOff:
	default:
		errs = append(errs, fmt.Errorf(
			"release_selection: package_default must be %q or %q, got %q",
			ReleasePackageDefaultAuto, ReleasePackageDefaultOff, c.ReleaseSelection.PackageDefault))
	}

	seenReleaseIDs := map[string]bool{}
	for i, id := range c.ReleaseSelection.Revoked {
		switch {
		case strings.TrimSpace(id) == "":
			errs = append(errs, fmt.Errorf("release_selection.revoked[%d]: release id is required", i))
		case !packrelease.ValidReleaseID(id):
			errs = append(errs, fmt.Errorf(
				"release_selection.revoked[%d]: id %q must match [A-Za-z0-9._:/-]{1,256}, as a record's release_id does", i, id))
		case seenReleaseIDs[id]:
			errs = append(errs, fmt.Errorf("release_selection.revoked[%d]: duplicate release id %q", i, id))
		}
		seenReleaseIDs[id] = true
	}

	return errors.Join(errs...)
}

// validAbsoluteConfigPath reports whether value is a stable operator-supplied
// filesystem path: absolute, already clean, unpadded and free of control
// characters. A committed service catalog, the signed-release selection
// directory and its artifacts directory all use it, so none resolves against
// the process working directory.
func validAbsoluteConfigPath(value string) bool {
	if value == "" || !filepath.IsAbs(value) || filepath.Clean(value) != value ||
		strings.TrimSpace(value) != value {
		return false
	}
	for _, current := range value {
		if current < 0x20 || current == 0x7f {
			return false
		}
	}
	return true
}

// AnalysisUnitScopes returns a defensive, repository-keyed copy of the
// validated semantic scopes.
func (c *Config) AnalysisUnitScopes() map[string]analysisunit.Scope {
	if len(c.AnalysisUnits) == 0 {
		return nil
	}
	scopes := make(map[string]analysisunit.Scope, len(c.AnalysisUnits))
	for repository, unit := range c.AnalysisUnits {
		scopes[repository] = unit.Scope(repository)
	}
	return scopes
}

// ValidateRevisionMappings checks one repository entry using the same rules
// for configuration loads and administrator previews. To keep only HEAD, omit
// the repository entry entirely.
func ValidateRevisionMappings(repo string, refs map[string]string) error {
	var errs []error
	if err := validateRevisionRepoName(repo); err != nil {
		errs = append(errs, fmt.Errorf("revisions: repository %q: %v", repo, err))
	}
	if len(refs) == 0 {
		errs = append(errs, fmt.Errorf("revisions: repository %q has no additional revisions", repo))
	}
	if len(refs)+1 > MaxIndexedRevisions {
		errs = append(errs, fmt.Errorf("revisions: repository %q has %d additional revisions; at most %d are allowed (%d including HEAD)",
			repo, len(refs), MaxIndexedRevisions-1, MaxIndexedRevisions))
	}
	selectors := make([]string, 0, len(refs))
	for selector := range refs {
		selectors = append(selectors, selector)
	}
	sort.Strings(selectors)
	seenRefs := make(map[string]string, len(refs))
	for _, selector := range selectors {
		ref := refs[selector]
		if err := validateRevisionSelector(selector); err != nil {
			errs = append(errs, fmt.Errorf("revisions[%s]: selector %q: %v", repo, selector, err))
		}
		if err := validateRevisionRef(ref); err != nil {
			errs = append(errs, fmt.Errorf("revisions[%s][%s]: %v", repo, selector, err))
		}
		if prior, ok := seenRefs[ref]; ok {
			errs = append(errs, fmt.Errorf("revisions[%s]: selectors %q and %q name the same ref %q", repo, prior, selector, ref))
		} else {
			seenRefs[ref] = selector
		}
	}
	return errors.Join(errs...)
}

var revisionSelectorRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

func validateRevisionSelector(selector string) error {
	if selector == "HEAD" {
		return errors.New("HEAD is reserved for the implicit default revision")
	}
	if !revisionSelectorRE.MatchString(selector) || strings.HasSuffix(selector, "/") ||
		strings.Contains(selector, "//") || strings.Contains(selector, "..") {
		return errors.New("must be a bare rev: token using letters, digits, '.', '_', '-', or '/'")
	}
	return nil
}

func validateRevisionRef(ref string) error {
	if !strings.HasPrefix(ref, "refs/heads/") && !strings.HasPrefix(ref, "refs/tags/") {
		return errors.New("ref must start with refs/heads/ or refs/tags/")
	}
	if strings.HasSuffix(ref, ".") || strings.Contains(ref, "..") || strings.Contains(ref, "@{") ||
		strings.ContainsAny(ref, " ~^:?*[\\,") {
		return errors.New("ref is not a canonical branch/tag ref")
	}
	for _, part := range strings.Split(ref, "/") {
		if part == "" || part == "." || part == ".." || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return errors.New("ref is not a canonical branch/tag ref")
		}
		for _, r := range part {
			if r < 0x20 || r == 0x7f {
				return errors.New("ref is not a canonical branch/tag ref")
			}
		}
	}
	return nil
}

func validateRevisionRepoName(name string) error {
	if name == "" || filepath.IsAbs(name) || strings.ContainsRune(name, 0) || strings.Contains(name, `\`) {
		return errors.New("unsafe repository name")
	}
	parts := strings.Split(name, "/")
	for i, part := range parts {
		if part == "" || part == "." || part == ".." {
			return errors.New("unsafe repository name")
		}
		for _, r := range part {
			if r < 0x20 || r == 0x7f {
				return errors.New("unsafe repository name")
			}
		}
		if i < len(parts)-1 && strings.HasSuffix(strings.ToLower(part), ".git") {
			return errors.New("repository namespace ending in .git is unsupported")
		}
	}
	return nil
}

// isHTTPBase reports whether s can serve as a code-host API base URL.
func isHTTPBase(s string) bool {
	return isHTTPURL(s)
}

func isHTTPURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Opaque == "" && (strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")) && u.Hostname() != ""
}

func looksHTTPURL(s string) bool {
	lower := strings.ToLower(s)
	return strings.HasPrefix(lower, "http:") || strings.HasPrefix(lower, "https:")
}

var apparentHTTPCredRE = regexp.MustCompile(`(?i)^https?:/*[^/?#@\s]*@`)

func hasDisallowedURLCredentials(s string) bool {
	if isSCPLikeURL(s) {
		return false
	}
	u, err := url.Parse(s)
	if err != nil {
		return apparentHTTPCredRE.MatchString(s)
	}
	if u.User != nil {
		if isSSHScheme(u.Scheme) {
			_, hasPassword := u.User.Password()
			return hasPassword
		}
		return true
	}
	authority, _, _ := strings.Cut(u.Opaque, "/")
	userinfo, _, hasUserinfo := strings.Cut(authority, "@")
	if hasUserinfo {
		return !isSSHScheme(u.Scheme) || strings.Contains(userinfo, ":")
	}
	return apparentHTTPCredRE.MatchString(s)
}

func isSSHScheme(s string) bool {
	switch strings.ToLower(s) {
	case "ssh", "git+ssh", "ssh+git", "sftp":
		return true
	default:
		return false
	}
}

func isSCPLikeURL(s string) bool {
	host, repoPath, ok := strings.Cut(s, ":")
	if !ok || repoPath == "" || strings.Contains(host, "/") || strings.HasPrefix(repoPath, "//") {
		return false
	}
	switch strings.ToLower(host) {
	case "http", "https", "ssh", "git", "ftp", "file", "sftp", "rsync", "git+ssh", "ssh+git":
		return false
	default:
		return true
	}
}

func httpURLHasQueryOrFragment(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.RawQuery != "" || u.ForceQuery || u.Fragment != "")
}

func validateConnections(connections []Connection, fail func(int, string, ...any)) {
	seen := map[string]bool{}
	for i, conn := range connections {
		switch {
		case conn.Name == "":
			fail(i, "name is required")
		case !nameRE.MatchString(conn.Name):
			fail(i, "name %q must match %s", conn.Name, nameRE)
		case seen[conn.Name]:
			fail(i, "duplicate name %q", conn.Name)
		}
		seen[conn.Name] = true

		if hasDisallowedURLCredentials(conn.URL) {
			if conn.Type == "git" {
				fail(i, "url must not contain credentials; move the username and password to http_auth")
			} else {
				fail(i, "url must not contain credentials")
			}
		}
		if conn.Type != "git" && !conn.HTTPAuth.IsZero() {
			fail(i, "http_auth is only valid for type git")
		}

		switch conn.Type {
		case "github":
			// app-authed connections may omit selectors: they default to
			// everything the installation was granted
			if len(conn.Orgs)+len(conn.Users)+len(conn.Repos) == 0 && conn.App.IsZero() {
				fail(i, "github connection needs at least one of orgs, users, repos (or an app block)")
			}
			if !conn.App.IsZero() {
				if conn.Token != "" {
					fail(i, "app and token are mutually exclusive")
				}
				if conn.App.ID <= 0 || conn.App.InstallationID <= 0 {
					fail(i, "app requires id and installation_id")
				}
				if (conn.App.PrivateKeyPath == "") == (conn.App.PrivateKey == "") {
					fail(i, "app requires exactly one of private_key_path, private_key")
				}
			}
			if len(conn.Groups) > 0 {
				fail(i, "groups is only valid for type gitlab (github uses orgs)")
			}
			if conn.URL != "" {
				fail(i, "url is not valid for type github")
			}
			if conn.Watch {
				fail(i, "watch is only valid for local git connections")
			}
			validateExcludes(fail, i, conn.Exclude)
		case "gitlab":
			if len(conn.Groups)+len(conn.Users)+len(conn.Repos) == 0 {
				fail(i, "gitlab connection needs at least one of groups, users, repos")
			}
			if !conn.App.IsZero() {
				fail(i, "app is only valid for type github")
			}
			if len(conn.Orgs) > 0 {
				fail(i, "orgs is only valid for type github/gitea (gitlab uses groups)")
			}
			if conn.URL != "" && !isHTTPBase(conn.URL) {
				fail(i, "gitlab url must be an http(s) base URL")
			}
			if httpURLHasQueryOrFragment(conn.URL) {
				fail(i, "gitlab url must not contain a query or fragment")
			}
			if conn.Watch {
				fail(i, "watch is only valid for local git connections")
			}
			validateExcludes(fail, i, conn.Exclude)
		case "gitea":
			if len(conn.Orgs)+len(conn.Users)+len(conn.Repos) == 0 {
				fail(i, "gitea connection needs at least one of orgs, users, repos")
			}
			if !conn.App.IsZero() {
				fail(i, "app is only valid for type github")
			}
			if len(conn.Groups) > 0 {
				fail(i, "groups is only valid for type gitlab (gitea uses orgs)")
			}
			if !isHTTPBase(conn.URL) {
				fail(i, "gitea connection requires an http(s) base url")
			}
			if httpURLHasQueryOrFragment(conn.URL) {
				fail(i, "gitea url must not contain a query or fragment")
			}
			if conn.Watch {
				fail(i, "watch is only valid for local git connections")
			}
			validateExcludes(fail, i, conn.Exclude)
		case "git":
			if conn.URL == "" {
				fail(i, "git connection requires url")
			}
			if strings.HasPrefix(conn.URL, "~") {
				if _, _, err := ResolveHomeRelativePath(conn.URL); err != nil {
					fail(i, "invalid home-relative git url: %v", err)
				}
			}
			if strings.HasPrefix(strings.ToLower(conn.URL), "file://~") {
				fail(i, "file:// does not expand '~'; use a quoted ~/ path instead")
			}
			if looksHTTPURL(conn.URL) && !isHTTPURL(conn.URL) {
				fail(i, "git HTTP(S) url is invalid")
			}
			if isHTTPURL(conn.URL) && httpURLHasQueryOrFragment(conn.URL) {
				fail(i, "git HTTP(S) url must not contain a query or fragment; move credentials to http_auth")
			}
			if !conn.HTTPAuth.IsZero() {
				if !isHTTPURL(conn.URL) {
					fail(i, "http_auth requires an HTTP(S) git url")
				}
				if conn.HTTPAuth.Username == "" || conn.HTTPAuth.Password == "" {
					fail(i, "http_auth requires both username and password")
				}
			}
			if len(conn.Orgs)+len(conn.Groups)+len(conn.Users)+len(conn.Repos) > 0 || conn.Token != "" || !conn.Exclude.isZero() || !conn.App.IsZero() {
				fail(i, "orgs/groups/users/repos/token/exclude/app are only valid for code-host types")
			}
			if conn.Watch && !IsLocalURL(conn.URL) {
				fail(i, "watch requires a local url (absolute path, quoted ~/ path, or file://)")
			}
		case "":
			fail(i, "type is required (github, gitlab, gitea, or git)")
		default:
			fail(i, "unknown type %q (want github, gitlab, gitea, or git)", conn.Type)
		}
	}
}

func validateExcludes(fail func(int, string, ...any), i int, ex Exclude) {
	for _, pat := range ex.Repos {
		if _, err := path.Match(pat, "x/y"); err != nil {
			fail(i, "bad exclude pattern %q: %v", pat, err)
		}
	}
}

func validateAuthURL(field, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return fmt.Errorf("auth.oidc.%s must be an absolute URL without credentials, query, or fragment", field)
	}
	if u.Scheme == "https" {
		return nil
	}
	host := strings.Trim(u.Hostname(), "[]")
	if u.Scheme == "http" && (host == "localhost" || net.ParseIP(host) != nil && net.ParseIP(host).IsLoopback()) {
		return nil
	}
	return fmt.Errorf("auth.oidc.%s must use HTTPS (HTTP is allowed only for loopback testing)", field)
}

func expandConnectionSecrets(section string, connections []Connection) error {
	var err error
	for i := range connections {
		conn := &connections[i]
		if conn.Token, err = expandSecret(fmt.Sprintf("%s[%d].token", section, i), conn.Token); err != nil {
			return err
		}
		if conn.App.PrivateKey, err = expandSecret(fmt.Sprintf("%s[%d].app.private_key", section, i), conn.App.PrivateKey); err != nil {
			return err
		}
		if conn.HTTPAuth.Username, err = expandSecret(fmt.Sprintf("%s[%d].http_auth.username", section, i), conn.HTTPAuth.Username); err != nil {
			return err
		}
		if conn.HTTPAuth.Password, err = expandSecret(fmt.Sprintf("%s[%d].http_auth.password", section, i), conn.HTTPAuth.Password); err != nil {
			return err
		}
	}
	return nil
}

func (c *Config) applyDefaults(expandSecrets bool) error {
	// Secret expansion is strict: a referenced variable that is absent or
	// empty is a configuration error, even when other literal text would keep
	// the final value non-empty. This prevents a typo from silently weakening
	// authentication or changing which private repositories are visible.
	var err error
	if expandSecrets {
		if c.Auth.APIKey, err = expandSecret("auth.api_key", c.Auth.APIKey); err != nil {
			return err
		}
		if c.Auth.BootstrapUser.Password, err = expandSecret("auth.bootstrap_user.password", c.Auth.BootstrapUser.Password); err != nil {
			return err
		}
		if c.Auth.OIDC.ClientSecret, err = expandSecret("auth.oidc.client_secret", c.Auth.OIDC.ClientSecret); err != nil {
			return err
		}
		if c.Webhook.Secret, err = expandSecret("webhook.secret", c.Webhook.Secret); err != nil {
			return err
		}
		if err := expandConnectionSecrets("connections", c.Connections); err != nil {
			return err
		}
	}
	if c.Server.Addr == "" {
		c.Server.Addr = "127.0.0.1:3070"
	}
	if c.Server.DataDir == "" {
		c.Server.DataDir = "~/.phebs"
	}
	if c.Server.DataDir == "~" || len(c.Server.DataDir) > 1 && c.Server.DataDir[:2] == "~/" {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("resolve data_dir: %w", err)
		}
		c.Server.DataDir = filepath.Join(home, c.Server.DataDir[1:])
	}
	abs, err := filepath.Abs(c.Server.DataDir)
	if err != nil {
		return fmt.Errorf("resolve data_dir: %w", err)
	}
	if strings.ContainsAny(abs, `*?[\`) {
		return errors.New("server.data_dir must not contain glob metacharacters (*, ?, [, or \\)")
	}
	c.Server.DataDir = abs
	return nil
}

func expandSecret(field, raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	var unavailable []string
	seen := map[string]bool{}
	expanded := os.Expand(raw, func(name string) string {
		value, ok := os.LookupEnv(name)
		if (!ok || value == "") && !seen[name] {
			seen[name] = true
			unavailable = append(unavailable, name)
		}
		return value
	})
	if len(unavailable) > 0 {
		return "", fmt.Errorf("%s references unset or empty environment variable %q", field, strings.Join(unavailable, ", "))
	}
	if expanded == "" {
		return "", fmt.Errorf("%s expands to empty; refusing to start", field)
	}
	return expanded, nil
}
