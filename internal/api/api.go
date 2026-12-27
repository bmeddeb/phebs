// Package api exposes the huma v2 HTTP API (T1.4).
package api

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/danielgtaylor/huma/v2/sse"

	"github.com/bmeddeb/phebs/internal/callerexecute"
	"github.com/bmeddeb/phebs/internal/codenav"
	"github.com/bmeddeb/phebs/internal/compat"
	"github.com/bmeddeb/phebs/internal/lifecycle"
	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/servicequery"
	"github.com/bmeddeb/phebs/internal/store"
	phebssync "github.com/bmeddeb/phebs/internal/sync"
)

const (
	SearchPath                    = "/api/search"
	SearchGenerationWarmingDetail = search.GenerationRetryDetail
)

func searchHTTPError(err error) error {
	switch {
	case search.RetryGeneration(err):
		return huma.Error409Conflict(SearchGenerationWarmingDetail)
	case errors.Is(err, search.ErrInvalidQuery),
		errors.Is(err, search.ErrInvalidScopeSelector):
		return huma.Error400BadRequest(err.Error())
	case errors.Is(err, search.ErrScopeNotFound):
		return huma.Error404NotFound("search scope not found")
	case errors.Is(err, servicequery.ErrUnavailable):
		return huma.Error409Conflict("search scope unavailable", err)
	default:
		return huma.Error500InternalServerError("search", err)
	}
}

type Options struct {
	// TypedIndexAvailable is set only by trusted reconciled runtime composition.
	// Browser input cannot install execution; false keeps all controls unavailable.
	TypedIndexAvailable bool
	// Optional installation fences are pure, bounded lookups. They grant no
	// execution authority and must be set by the trusted runtime, never a request.
	TypedIndexProviderAvailable func(string) bool
	TypedIndexAdmitted          func(store.TypedIndexOperator) bool

	Version string
	APIKey  string // empty = open API; serve logs the warning
	Store   store.Store
	Search  *search.Searcher // nil with no ScopedSearch = search endpoints answer 503
	// ScopedSearch optionally supplies one preconstructed shared search
	// boundary. Nil preserves the ordinary v2 Search path; production supplies
	// the selector-aware v2/v3 boundary.
	ScopedSearch search.ScopedSearcher
	CodeNav      *codenav.Service // nil = precise code navigation answers 503
	DataDir      string           // bare mirrors for file serving (T4.4)
	// IsAdmin is set by serve to gate operational mutations. Nil preserves the
	// standalone handler's test and embedding behavior except for explicitly
	// administrator-only inventory reads, which fail closed when it is nil.
	IsAdmin func(context.Context) bool
	// RetentionStatusSource supplies the bounded T30.6 retention inventory.
	// Nil serves the fixed zero-scan shell. Production binds the T30.6p core
	// Surreal collector; later tickets add the remaining owners. The retention
	// handler authorizes before invoking this function so a denial cannot
	// consume inventory work.
	RetentionStatusSource RetentionStatusSource
	// ReloadStatusSource reads the running server’s in-memory reload monitor.
	ReloadStatusSource func() ReloadStatus
	ConnectionAdmin    ConnectionAdministration
	// RepoRevisionsSource reads a single repo's configured selectors and the
	// process-local generation together, without exposing the rest of the config.
	RepoRevisionsSource func(string) (generation uint64, refs map[string]string)
	// RevisionEditToken returns an empty string for operator-owned repositories.
	// Saves must recheck both the token and version inside the reload transition.
	RevisionEditToken func(repo string, version uint64) string
	SaveRepoRevisions func(ctx context.Context, repo string, version uint64, token string, refs map[string]string) (RevisionSaveResult, error)
	// LifecycleStatusSource supplies T35.4's fixed, source-free in-memory
	// maintenance snapshot. The handler authorizes before invoking it.
	LifecycleStatusSource func(context.Context) lifecycle.Status
	// SelectedLifecycleCleanup is set only by the admitted V3 cleanup epochs.
	// It selects the fixed owner limits, never limits supplied in the snapshot.
	SelectedLifecycleCleanup bool

	// T10.1 audit log. AuditRecord is called for every mutating huma operation
	// (serve resolves the actor from the request context); nil disables
	// recording. AuditLog serves GET /api/audit; nil answers 503.
	AuditRecord func(ctx context.Context, event store.AuditEvent)
	AuditLog    store.AuditStore

	// T10.2 analytics: serves GET /api/analytics; nil answers 503.
	Analytics store.AnalyticsStore

	// Evidence enables the permission-filtered provisional evidence view. A
	// nil store leaves the route unregistered so the dark-launch default has
	// no discoverable read surface.
	Evidence store.EvidenceStore
	// CallerMapEnabled records that the running extractor set registered at
	// least one caller-adapter domain, whether admitted through the ordinary
	// signed release path or the experimental-dark switches. Evidence alone is
	// insufficient because Kafka- or field-only deployments must not advertise
	// an unreachable Caller Map.
	CallerMapEnabled bool
	// CallerComparisonEnabled records explicit comparison admission, through
	// either its own signed claim plus released Caller Map or provisional switches.
	CallerComparisonEnabled bool
	// CallerComparisonReleased restricts the selected claim to its supported
	// protobuf endpoint pairs, including when provisional switches are also on.
	CallerComparisonReleased bool
	// ThriftCallerComparisonReleased admits Thrift-to-Thrift endpoint pairs
	// under their own signed claim (PHEBS-44). When either released flag is
	// set, only same-protocol pairs whose protocol has a released claim are
	// compared; mixed protobuf/Thrift pairs are refused.
	ThriftCallerComparisonReleased bool
	// OperationImpactEnabled requires the independent signed operation-report
	// claim and its actual released Caller Map recipe. Provisional flags do not
	// substitute for either dependency.
	OperationImpactEnabled bool
	// ThriftOperationImpactEnabled admits the same report for exact Thrift
	// endpoints under its own signed claim (PHEBS-45). Each protocol is served
	// only under its own claim: the protobuf claim never serves a Thrift
	// endpoint, and this one never serves a protobuf endpoint.
	ThriftOperationImpactEnabled bool
	// CallerReader is the sole T30.6j product read boundary over an exact
	// complete caller-generation publication. Serve shares its underlying
	// publication registry with the worker and lifecycle reconcilers so an
	// active result lease delays byte retirement. Nil keeps the exact reader
	// dark.
	CallerReader *callerexecute.PublicationReader
	// ContractCatalog, CallerMap, and CallerComparison optionally bind
	// preconstructed shared product read services. Serve supplies the same
	// instances to Huma and MCP so neither transport can recreate
	// authorization, cursor, classification, or evidence semantics. Nil
	// preserves the ordinary constructor path used by tests and embedders.
	ContractCatalog  *ContractCatalogService
	CallerMap        *CallerMapService
	CallerComparison *CallerComparisonService
	OperationImpact  *OperationImpactService
	// ServiceDirectory is the T33.4 authorization-first catalog/state read
	// service shared with MCP. Production binds the store-backed instance;
	// nil leaves both routes and capability discovery absent.
	ServiceDirectory *ServiceDirectoryService
	// ObservationProgress is T36.4's authorization-first, source-free current
	// publication and durable schedule projection shared with MCP.
	ObservationProgress *ObservationProgressService
	// ExtractionProgress is the authorization-first, source-free current
	// partition schedule and domain-authority projection used by operators and
	// the T40.R1 ceremony. Nil leaves the route unregistered.
	ExtractionProgress *ExtractionProgressService
	// Relationships is T37.5's shared authorization-first exact relationship
	// reader. Nil leaves HTTP, MCP, proof annexes, and capability discovery
	// absent without adding filesystem work to ordinary requests.
	Relationships RelationshipQueries
	// FieldReferences is the side-effect-free stable-field read used by the
	// proof endpoint. It never persists a proof bundle itself.
	FieldReferences *FieldReferenceService
	// ContractCatalogFixture is an explicit development/demo adapter. It
	// exposes only synthetic catalog rows projected onto a currently visible
	// indexed repository; production leaves it nil and uses Evidence instead.
	ContractCatalogFixture *ContractCatalogFixture
	// ProofBundles persists T14.1 immutable bundles. It is kept separate from
	// Evidence so embedding/tests can expose the legacy evidence view without
	// accidentally enabling the proof API.
	ProofBundles store.ProofBundleStore
	// ProofBundleRetention is the opt-in lifetime since a bundle was last
	// materialized. Zero keeps bundles indefinitely.
	ProofBundleRetention time.Duration
	// Compatibility supplies the pinned, sandboxed Buf checker. Nil keeps the
	// HTTP operation and corresponding MCP capability undiscoverable.
	Compatibility compat.Service
	// ContractCatalogUnadmitted keeps Contract Atlas off when evidence exists
	// only for a released recipe with no declaration domain (T55.2: a released
	// Kafka producer must not expose Atlas, which Epic 49 owns).
	ContractCatalogUnadmitted bool
	// CatalogReleasedDomains contains every extractor domain admitted by
	// verified recipes in release-only mode. Raw evidence refuses other
	// domains before storage; Atlas describes intersecting catalog domains
	// and names unadmitted relationship sections unavailable. Empty keeps
	// the explicit provisional evidence surface unrestricted.
	CatalogReleasedDomains []string
	// KafkaReleasedPlanes, when non-empty, marks a proof service admitted
	// solely by released Kafka planes ("producer", "consumer"; T55.2/T56.2). It
	// then serves topic usage over exactly those planes' domains and bundle
	// reads, names every other plane unavailable in the census, and registers
	// no other proof, Impact or compatibility surface.
	KafkaReleasedPlanes []string
	// ProtobufFieldReferencesReleased restricts proof products to the signed field
	// recipe (plus independently released Kafka planes), preserving nil defaults.
	ProtobufFieldReferencesReleased bool
	// ThriftFieldReferencesReleased independently admits the signed selected
	// Thrift generator set, without protobuf or the provisional proof umbrella.
	ThriftFieldReferencesReleased bool
	// ChangeImpactReleased admits the composed change-impact claim on the
	// released surface (PHEBS-41): proof-enriched protobuf compatibility and
	// field/change Contract Impact reports built only from the released Buf
	// WIRE verdict and released field-reference planes. Serve sets it only
	// with a verified phebs.protobuf.change-impact record, the released wire
	// claim and released scip-proto-field; operation reports stay on the
	// separate operation-impact claim, and name-matching consumers stay dark.
	ChangeImpactReleased bool
	// EvidenceExtractorVersions fences admitted domains to exact extraction
	// versions, including raw reads and retained bundles. Nil is unrestricted.
	EvidenceExtractorVersions map[string]string
	// KafkaTopicInventoryReleased additionally admits the composed Topics
	// inventory on that released surface: a verified phebs.kafka.topics record
	// with both planes released (T57.3). It has no effect without them.
	KafkaTopicInventoryReleased bool
	// WireCompatibility admits the standalone Buf WIRE verdict (T53.2): the
	// same checker without proof bundles or field-reference enrichment. Nil
	// keeps it undiscoverable; the caller decides admission.
	WireCompatibility compat.Service
	// Principal returns the stable authenticated subject recorded in a bundle.
	// AuthorizationProvider names the visibility policy generation.
	Principal             func(context.Context) string
	AuthorizationProvider string
	// Visible resolves the caller's repo visibility (T10.3): it returns this
	// request's predicate, or nil when the caller may see everything. A nil
	// field disables permission filtering (tests, permissions block absent).
	Visible func(ctx context.Context) func(store.Repo) bool

	// T7.4 webhook: empty secret leaves POST /api/webhook unregistered.
	// ResyncConnections resolves the code-host connection names to re-sync on
	// repository-membership events. It is called once per event and returns
	// a release the handler defers until every enqueue of that event is
	// issued, so the configuration generation stays registered while it is
	// being applied.
	WebhookSecret     string
	ResyncConnections func() ([]string, func())
}

func apiCapabilities(opts Options) []string {
	capabilities := proofCapabilities(opts)
	if opts.ServiceDirectory != nil || NewServiceDirectoryService(opts) != nil {
		capabilities = append(capabilities, serviceDirectoryCapability)
	}
	if opts.Relationships != nil {
		capabilities = append(capabilities, serviceRelationshipsCapability)
	}
	if NewContractCatalogService(opts) != nil {
		capabilities = append(capabilities, contractCatalogCapability)
	}
	if opts.CallerMap != nil || NewCallerMapService(opts) != nil {
		capabilities = append(capabilities, callerMapCapability)
	}
	if opts.CallerComparison != nil || NewCallerComparisonService(opts) != nil {
		capabilities = append(capabilities, callerComparisonCapability)
	}
	if opts.OperationImpact != nil {
		capabilities = append(capabilities, operationImpactCapability)
	}
	if opts.WireCompatibility != nil {
		capabilities = append(capabilities, "wire-compatibility")
	}
	slices.Sort(capabilities)
	return capabilities
}

// New builds the /api/* handler: health, version, repos, plus the OpenAPI
// document at /api/openapi.json and docs UI at /api/docs.
func New(opts Options) http.Handler {
	scopedSearch := opts.ScopedSearch
	if scopedSearch == nil && opts.Search != nil {
		scopedSearch = opts.Search
	}
	if opts.ServiceDirectory == nil {
		opts.ServiceDirectory = NewServiceDirectoryService(opts)
	}
	// Construct the exact caller engine once so Caller Map, comparison,
	// citations, HTTP, and capability discovery share one HMAC secret and one
	// bounded reverse-index/binding cache. Production supplies these instances
	// explicitly; this normalization keeps embedders and tests equally safe.
	if opts.CallerMap == nil {
		opts.CallerMap = NewCallerMapService(opts)
	}
	if opts.CallerComparison == nil {
		opts.CallerComparison = NewCallerComparisonService(opts)
	}
	if opts.OperationImpact == nil {
		opts.OperationImpact = NewOperationImpactService(opts)
	}
	mux := http.NewServeMux()
	cfg := huma.DefaultConfig("phebs", opts.Version)
	cfg.OpenAPIPath = "/api/openapi"
	cfg.DocsPath = "/api/docs"
	api := humago.New(mux, cfg)

	api.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		if opts.APIKey == "" || openPath(ctx.URL().Path) || bearerOK(ctx, opts.APIKey) {
			next(ctx)
			return
		}
		_ = huma.WriteErr(api, ctx, http.StatusUnauthorized, "invalid or missing bearer token")
	})
	registerAuditMiddleware(api, opts)

	type healthOut struct {
		Body struct {
			Status string `json:"status" example:"ok"`
		}
	}
	huma.Get(api, "/api/health", func(context.Context, *struct{}) (*healthOut, error) {
		out := &healthOut{}
		out.Body.Status = "ok"
		return out, nil
	})

	type versionOut struct {
		Body struct {
			Version      string   `json:"version" example:"0.2.1-dev"`
			Capabilities []string `json:"capabilities,omitempty"`
		}
	}
	huma.Get(api, "/api/version", func(ctx context.Context, _ *struct{}) (*versionOut, error) {
		out := &versionOut{}
		out.Body.Version = opts.Version
		if opts.Principal != nil && strings.TrimSpace(opts.Principal(ctx)) != "" {
			out.Body.Capabilities = apiCapabilities(opts)
			if opts.ConnectionAdmin != nil && opts.IsAdmin != nil && opts.IsAdmin(ctx) {
				out.Body.Capabilities = append(out.Body.Capabilities, "managed_connections")
				slices.Sort(out.Body.Capabilities)
			}
		}
		return out, nil
	})

	type reposOut struct {
		Body []store.Repo
	}
	huma.Get(api, "/api/repos", func(ctx context.Context, _ *struct{}) (*reposOut, error) {
		repos, err := opts.Store.ListRepos(ctx)
		if err != nil {
			return nil, huma.Error500InternalServerError("list repos", err)
		}
		allow := repoFilter(ctx, opts)
		visible := repos[:0]
		for _, repo := range repos {
			if !repo.Deleting && (allow == nil || allow(repo)) {
				visible = append(visible, sanitizeRepo(repo))
			}
		}
		return &reposOut{Body: visible}, nil
	})

	type searchIn struct {
		Q            string `query:"q" required:"true" example:"phebsNeedle repo:foo lang:go"`
		MaxMatches   int    `query:"max_matches" doc:"documents shown, default 50, cap 500"`
		ContextLines int    `query:"context_lines" doc:"context lines per match, cap 10"`
		Scope        string `query:"scope" enum:"all_code,service" default:"all_code" doc:"shared search scope"`
		Repository   string `query:"repository" doc:"required only for service scope"`
		ServiceKey   string `query:"service_key" doc:"required only for service scope"`
	}
	type searchOut struct {
		Body *search.Result
	}
	huma.Get(api, SearchPath, func(ctx context.Context, in *searchIn) (*searchOut, error) {
		if scopedSearch == nil {
			return nil, huma.Error503ServiceUnavailable("search unavailable")
		}
		res, err := scopedSearch.SearchScoped(ctx, search.ScopeSelector{
			Kind: in.Scope, Repository: in.Repository, ServiceKey: in.ServiceKey,
		}, in.Q,
			search.Options{MaxMatches: in.MaxMatches, ContextLines: in.ContextLines})
		if err != nil {
			return nil, searchHTTPError(err)
		}
		return &searchOut{Body: res}, nil
	})

	type streamErr struct {
		Message string `json:"message"`
	}
	sse.Register(api, huma.Operation{
		OperationID: "stream-search",
		Method:      http.MethodGet,
		Path:        "/api/stream_search",
		Summary:     "Streamed search (SSE): `results` events per shard batch, then `done` with aggregate stats",
	}, map[string]any{
		"results": &search.Result{},
		"scope":   &search.ScopeReceipt{},
		"done":    &search.Stats{},
		"error":   &streamErr{},
	}, func(ctx context.Context, in *searchIn, send sse.Sender) {
		if scopedSearch == nil {
			_ = send(sse.Message{Data: &streamErr{Message: "search unavailable"}})
			return
		}
		stats, scope, err := scopedSearch.StreamScoped(ctx, search.ScopeSelector{
			Kind: in.Scope, Repository: in.Repository, ServiceKey: in.ServiceKey,
		}, in.Q,
			search.Options{MaxMatches: in.MaxMatches, ContextLines: in.ContextLines},
			func(r *search.Result) { _ = send(sse.Message{Data: r}) })
		if err != nil {
			message := err.Error()
			if search.RetryGeneration(err) {
				message = SearchGenerationWarmingDetail
			}
			_ = send(sse.Message{Data: &streamErr{Message: message}})
			return
		}
		_ = send(sse.Message{Data: scope})
		_ = send(sse.Message{Data: stats})
	})

	// --- file serving (T4.4): git plumbing over bare mirrors ---

	type repoRefIn struct {
		Repo string `query:"repo" required:"true" example:"github.com/foo/bar"`
		Ref  string `query:"ref" doc:"commit-ish; default HEAD"`
	}
	// no struct embedding: huma resolves query params on flat fields only
	type sourceIn struct {
		Repo string `query:"repo" required:"true" example:"github.com/foo/bar"`
		Ref  string `query:"ref" doc:"commit-ish; default HEAD"`
		Path string `query:"path" required:"true"`
	}
	type sourceOut struct {
		Body struct {
			Content  string `json:"content"`
			Encoding string `json:"encoding" enum:"utf8,base64"`
			Size     int    `json:"size"`
		}
	}
	huma.Get(api, "/api/source", func(ctx context.Context, in *sourceIn) (*sourceOut, error) {
		if err := requireReadableRepo(ctx, opts, in.Repo); err != nil {
			return nil, gitErr(err)
		}
		content, err := phebssync.CatFile(ctx, opts.DataDir, in.Repo, in.Ref, in.Path)
		if err != nil {
			return nil, gitErr(err)
		}
		out := &sourceOut{}
		out.Body.Size = len(content)
		if utf8.Valid(content) {
			out.Body.Content, out.Body.Encoding = string(content), "utf8"
		} else {
			out.Body.Content, out.Body.Encoding = base64.StdEncoding.EncodeToString(content), "base64"
		}
		return out, nil
	})

	type folderIn struct {
		Repo string `query:"repo" required:"true" example:"github.com/foo/bar"`
		Ref  string `query:"ref" doc:"commit-ish; default HEAD"`
		Path string `query:"path" doc:"directory; default repo root"`
	}
	type folderOut struct {
		Body struct {
			Entries []phebssync.TreeEntry `json:"entries"`
		}
	}
	huma.Get(api, "/api/folder_contents", func(ctx context.Context, in *folderIn) (*folderOut, error) {
		if err := requireReadableRepo(ctx, opts, in.Repo); err != nil {
			return nil, gitErr(err)
		}
		entries, err := phebssync.FolderContents(ctx, opts.DataDir, in.Repo, in.Ref, in.Path)
		if err != nil {
			return nil, gitErr(err)
		}
		out := &folderOut{}
		out.Body.Entries = entries
		return out, nil
	})

	type treeOut struct {
		Body struct {
			Paths []string `json:"paths"`
		}
	}
	huma.Get(api, "/api/tree", func(ctx context.Context, in *repoRefIn) (*treeOut, error) {
		if err := requireReadableRepo(ctx, opts, in.Repo); err != nil {
			return nil, gitErr(err)
		}
		paths, err := phebssync.TreePaths(ctx, opts.DataDir, in.Repo, in.Ref)
		if err != nil {
			return nil, gitErr(err)
		}
		out := &treeOut{}
		out.Body.Paths = paths
		return out, nil
	})

	type reindexIn struct {
		Body struct {
			Repo  string `json:"repo" required:"true" example:"github.com/foo/bar"`
			Force bool   `json:"force,omitempty" doc:"rebuild even when HEAD is already indexed"`
		}
	}
	type reindexOut struct {
		Body struct {
			Enqueued bool `json:"enqueued"`
		}
	}
	huma.Post(api, "/api/reindex", func(ctx context.Context, in *reindexIn) (*reindexOut, error) {
		if opts.IsAdmin != nil && !opts.IsAdmin(ctx) {
			return nil, huma.Error403Forbidden("administrator access required")
		}
		if err := phebssync.ValidateRepoName(in.Body.Repo); err != nil {
			return nil, huma.Error400BadRequest("invalid repository name")
		}
		setAuditTarget(ctx, in.Body.Repo)
		repo, err := opts.Store.GetRepo(ctx, in.Body.Repo)
		if err != nil {
			return nil, reindexErr(in.Body.Repo, err)
		}
		if repo.Deleting {
			return nil, huma.Error409Conflict("repository is being deleted")
		}
		if err := store.EnqueuePending(ctx, opts.Store, store.JobIndex, in.Body.Repo, in.Body.Force); err != nil {
			return nil, huma.Error500InternalServerError("enqueue", err)
		}
		out := &reindexOut{}
		out.Body.Enqueued = true
		return out, nil
	})

	type repoStatusOut struct {
		Body []store.RepoStatus
	}
	huma.Get(api, "/api/repo-status", func(ctx context.Context, _ *struct{}) (*repoStatusOut, error) {
		statuses, err := opts.Store.RepoStatuses(ctx)
		if err != nil {
			return nil, huma.Error500InternalServerError("repo statuses", err)
		}
		allow := repoFilter(ctx, opts)
		visible := statuses[:0]
		for _, status := range statuses {
			if !status.Deleting && (allow == nil || allow(status.Repo)) {
				status.Repo = sanitizeRepo(status.Repo)
				visible = append(visible, status)
			}
		}
		return &repoStatusOut{Body: visible}, nil
	})

	registerHistory(api, opts)
	registerCodeNavigation(api, opts)
	registerTypedIndex(api, opts)
	registerAudit(api, opts)
	registerAnalytics(api, opts)
	registerRetentionStatus(api, opts)
	registerLifecycleStatus(api, opts)
	registerReloadStatus(api, opts)
	registerRepoRevisions(api, opts)
	registerConnections(api, opts)
	registerEvidence(api, opts)
	registerContractCatalogAPI(api, opts)
	registerCallerMapAPI(api, opts)
	registerCallerComparisonAPI(api, opts)
	registerOperationImpactAPI(api, opts)
	registerServiceDirectoryAPI(api, opts)
	registerObservationProgressAPI(api, opts)
	registerExtractionProgressAPI(api, opts)
	registerRelationshipAPI(api, opts)
	registerWireCompatibilityAPI(api, opts)

	// raw handler, not huma: HMAC over the exact body bytes is the auth
	if opts.WebhookSecret != "" {
		mux.HandleFunc("POST /api/webhook", webhookHandler(opts))
	}

	return WithRetentionStatusWarning(mux)
}

func requireReadableRepo(ctx context.Context, opts Options, name string) error {
	// T10.3: a permission denial is indistinguishable from a missing repo —
	// disclosing existence would itself be a leak. The predicate resolves
	// before the existence check so both paths cost the same work.
	allow := repoFilter(ctx, opts)
	repo, err := opts.Store.GetRepo(ctx, name)
	if err != nil {
		return err
	}
	if repo == nil || repo.Name != name || repo.Deleting {
		return fmt.Errorf("repo %q: %w", name, store.ErrNotFound)
	}
	if allow != nil && !allow(*repo) {
		return fmt.Errorf("repo %q: %w", name, store.ErrNotFound)
	}
	return nil
}

// repoFilter resolves the request's visibility predicate; nil = everything.
func repoFilter(ctx context.Context, opts Options) func(store.Repo) bool {
	if opts.Visible == nil {
		return nil
	}
	return opts.Visible(ctx)
}

func sanitizeRepo(repo store.Repo) store.Repo {
	// Internal committed state is projected deliberately on /api/repo-status;
	// /api/repos retains its historical shape.
	repo.IndexedAnalysisUnit = nil
	safe, err := phebssync.SanitizeURL(repo.CloneURL)
	if err != nil {
		// A legacy malformed URL may contain credentials but cannot be parsed
		// safely enough to retain any portion in an API response.
		repo.CloneURL = ""
	} else {
		repo.CloneURL = safe
	}
	if repo.WebURL, err = phebssync.SanitizeHTTPURL(repo.WebURL); err != nil {
		repo.WebURL = ""
	}
	if repo.ExternalHostURL, err = phebssync.SanitizeHTTPURL(repo.ExternalHostURL); err != nil {
		repo.ExternalHostURL = ""
	}
	return repo
}

// gitErr maps read-path failures onto HTTP: bad input 400, missing
// repo/ref/path 404, the rest 500.
func gitErr(err error) error {
	switch {
	case errors.Is(err, phebssync.ErrBadInput):
		return huma.Error400BadRequest(err.Error())
	case errors.Is(err, store.ErrNotFound):
		return huma.Error404NotFound(err.Error())
	case errors.Is(err, phebssync.ErrTooLarge):
		return huma.Error413RequestEntityTooLarge(err.Error())
	default:
		return huma.Error500InternalServerError("git read", err)
	}
}

func reindexErr(repo string, err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return huma.Error404NotFound("unknown repo " + repo)
	}
	return huma.Error500InternalServerError("reindex", err)
}

// openPath: liveness and API discovery stay unauthenticated.
func openPath(p string) bool {
	return p == "/api/health" || p == "/api/version" ||
		strings.HasPrefix(p, "/api/openapi") || strings.HasPrefix(p, "/api/docs")
}

// IsAuthenticationExempt reports paths whose own trust boundary does not use
// user/session authentication. Webhooks verify the provider signature over
// their raw body; liveness and API discovery remain public.
func IsAuthenticationExempt(p string) bool {
	return openPath(p) || p == "/api/webhook"
}

func bearerOK(ctx huma.Context, key string) bool {
	tok, ok := strings.CutPrefix(ctx.Header("Authorization"), "Bearer ")
	return ok && subtle.ConstantTimeCompare([]byte(tok), []byte(key)) == 1
}
