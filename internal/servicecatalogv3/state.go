package servicecatalogv3

import (
	"context"
	"fmt"
	"slices"

	"github.com/bmeddeb/phebs/internal/servicecatalog"
)

// PHEBS-62 schemas. A v2 service row binds only service-local identity: its
// desired generation excludes the repository-wide source generation, and it
// carries no repository search generation. The v2 repository summary carries
// the activated repository-wide epoch. Legacy (T41.5) rows and summaries stay
// readable under their original digests until the next reconcile rewrites
// them; new writes always use the v2 schemas.
const (
	ServiceStateSchema          = "phebs-service-state-v3-shadow-v2"
	RepositoryStateSchema       = "phebs-service-state-repository-v3-shadow-v2"
	LegacyServiceStateSchema    = "phebs-service-state-v3-shadow"
	LegacyRepositoryStateSchema = "phebs-service-state-repository-v3-shadow"

	desiredServiceSchema          = "phebs-service-desired-v3-shadow-v2"
	desiredGenerationSchema       = "phebs-service-desired-generation-v3-shadow-v2"
	legacyDesiredServiceSchema    = "phebs-service-desired-v3-shadow"
	legacyDesiredGenerationSchema = "phebs-service-desired-generation-v3-shadow"
	sourceGenerationSchema        = "phebs-service-source-generation-v3-shadow"
	sourceGenerationSchemaV2      = "phebs-service-source-generation-v3-shadow-v2"
	serviceStateDigestDomain      = "phebs-service-state-v3-shadow-v2\x00"
	repositoryDigestDomain        = "phebs-service-state-repository-v3-shadow-v2\x00"
	legacyServiceDigestDomain     = "phebs-service-state-v3-shadow\x00"
	legacyRepositoryDigestDomain  = "phebs-service-state-repository-v3-shadow\x00"
)

// StatePolicy is the PHEBS-62 v2 policy used for every new write.
func StatePolicy() servicecatalog.StatePolicy {
	return servicecatalog.StatePolicy{
		ServiceSchema: ServiceStateSchema, RepositorySchema: RepositoryStateSchema,
		ServiceDigestDomain:    serviceStateDigestDomain,
		RepositoryDigestDomain: repositoryDigestDomain,
		MaxServices:            MaxTotalServices, MaxSuccessors: MaxServiceSuccessors,
		RepositoryEpoch: true,
	}
}

// LegacyStatePolicy validates T41.5 rows and summaries retained across the
// PHEBS-62 upgrade, in backups, and in selected preimages.
func LegacyStatePolicy() servicecatalog.StatePolicy {
	return servicecatalog.StatePolicy{
		ServiceSchema: LegacyServiceStateSchema, RepositorySchema: LegacyRepositoryStateSchema,
		ServiceDigestDomain:    legacyServiceDigestDomain,
		RepositoryDigestDomain: legacyRepositoryDigestDomain,
		MaxServices:            MaxTotalServices, MaxSuccessors: MaxServiceSuccessors,
	}
}

// IsLegacyServiceState reports a T41.5 row whose desired identity still binds
// the repository-wide source generation and whose row carries the search.
func IsLegacyServiceState(state servicecatalog.ServiceState) bool {
	return state.Schema == LegacyServiceStateSchema
}

// IsLegacyRepositoryState reports a T41.5 summary without an activated epoch.
func IsLegacyRepositoryState(state servicecatalog.RepositoryState) bool {
	return state.Schema == LegacyRepositoryStateSchema
}

func servicePolicy(schema string) servicecatalog.StatePolicy {
	if schema == LegacyServiceStateSchema {
		return LegacyStatePolicy()
	}
	return StatePolicy()
}

func repositoryPolicy(schema string) servicecatalog.StatePolicy {
	if schema == LegacyRepositoryStateSchema {
		return LegacyStatePolicy()
	}
	return StatePolicy()
}

func ValidateServiceState(state servicecatalog.ServiceState, persisted bool) error {
	return servicecatalog.ValidateServiceStateWithPolicy(state, persisted, servicePolicy(state.Schema))
}

func SetServiceStateDigest(state *servicecatalog.ServiceState) error {
	if state == nil {
		return servicecatalog.SetServiceStateDigestWithPolicy(state, StatePolicy())
	}
	return servicecatalog.SetServiceStateDigestWithPolicy(state, servicePolicy(state.Schema))
}

func ValidateRepositoryState(state servicecatalog.RepositoryState, persisted bool) error {
	return servicecatalog.ValidateRepositoryStateWithPolicy(state, persisted, repositoryPolicy(state.Schema))
}

func SetRepositoryStateDigest(state *servicecatalog.RepositoryState) error {
	if state == nil {
		return servicecatalog.SetRepositoryStateDigestWithPolicy(state, StatePolicy())
	}
	return servicecatalog.SetRepositoryStateDigestWithPolicy(state, repositoryPolicy(state.Schema))
}

// RepositoryEpoch returns the activated repository-wide epoch of a v2
// summary. A legacy summary or a v2 summary before its first completed
// activation has none.
func RepositoryEpoch(state servicecatalog.RepositoryState) (catalog, source, search string, ok bool) {
	if IsLegacyRepositoryState(state) || state.ActiveCatalogGeneration == "" {
		return "", "", "", false
	}
	return state.ActiveCatalogGeneration, state.ActiveSourceGeneration,
		state.ActiveSearchGeneration, true
}

// SourceGenerationDigest binds state to the exact v3 source census without
// importing the segmented catalog's member layout into every service row.
func SourceGenerationDigest(root Root) (string, error) {
	if err := ValidateRoot(root); err != nil {
		return "", err
	}
	return sourceGenerationDigest(root)
}

func sourceGenerationDigest(root Root) (string, error) {
	if root.Schema == RootSchemaV2 {
		binding := struct {
			Schema             string `json:"schema"`
			Repository         string `json:"repository"`
			SourceCommit       string `json:"source_commit"`
			SourceCensusDigest string `json:"source_census_digest"`
			SourceFileCount    int    `json:"source_file_count"`
		}{
			Schema: sourceGenerationSchemaV2, Repository: root.Binding.Repository,
			SourceCommit:       root.Binding.Source.Commit,
			SourceCensusDigest: root.Binding.Source.CensusDigest,
			SourceFileCount:    root.Binding.Source.FileCount,
		}
		raw, err := canonical(binding)
		if err != nil {
			return "", err
		}
		return digest(sourceGenerationSchemaV2+"\x00", raw), nil
	}
	binding := struct {
		Schema     string `json:"schema"`
		Repository string `json:"repository"`
		Source     Source `json:"source"`
	}{
		Schema: sourceGenerationSchema, Repository: root.Binding.Repository,
		Source: root.Binding.Source,
	}
	raw, err := canonical(binding)
	if err != nil {
		return "", err
	}
	return digest(sourceGenerationSchema+"\x00", raw), nil
}

// ProjectServiceMember returns the independently digestible state inputs for
// one strict-opened at-most-512-service member.
func ProjectServiceMember(
	root Root,
	descriptor MemberDescriptor,
	raw []byte,
) ([]servicecatalog.ServiceProjection, error) {
	sourceGeneration, err := SourceGenerationDigest(root)
	if err != nil {
		return nil, err
	}
	return projectServiceMember(
		context.Background(), root, descriptor, raw, sourceGeneration,
	)
}

func projectServiceMember(
	ctx context.Context,
	root Root,
	descriptor MemberDescriptor,
	raw []byte,
	sourceGeneration string,
) ([]servicecatalog.ServiceProjection, error) {
	if ctx == nil {
		return nil, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if descriptor.Kind != "service" || len(raw) != descriptor.ContentBytes ||
		rawDigest(raw) != descriptor.Digest {
		return nil, ErrInvalid
	}
	var member ServiceMember
	if err := decodeCanonicalMember(
		ctx, raw, &member,
		func() int { return len(member.Services) + len(member.Memberships) },
	); err != nil {
		return nil, err
	}
	if err := validateServiceMember(root, descriptor, member); err != nil {
		return nil, err
	}
	projections := make([]servicecatalog.ServiceProjection, 0, len(member.Services))
	membershipOffset := 0
	for _, service := range member.Services {
		start := membershipOffset
		for membershipOffset < len(member.Memberships) &&
			member.Memberships[membershipOffset].ServiceKey == service.Key {
			membershipOffset++
		}
		memberships := slices.Clone(member.Memberships[start:membershipOffset])
		projection, projectErr := ProjectService(root, sourceGeneration, service, memberships)
		if projectErr != nil {
			return nil, projectErr
		}
		projections = append(projections, projection)
	}
	if membershipOffset != len(member.Memberships) {
		return nil, ErrInvalid
	}
	return projections, nil
}

// ProjectService derives one service projection from an already validated
// root. Its GenerationDigest binds only {repository, service, memberships}:
// the repository-wide source generation stays a root-level attribute of the
// projection so a commit that leaves a service's record and placement
// unchanged leaves its desired identity unchanged (PHEBS-62).
func ProjectService(
	root Root,
	sourceGeneration string,
	service servicecatalog.Service,
	memberships []servicecatalog.Membership,
) (servicecatalog.ServiceProjection, error) {
	service.Successors = slices.Clone(service.Successors)
	projection := servicecatalog.ServiceProjection{
		Repository: root.Binding.Repository, Service: service,
		Memberships: memberships, SourceGeneration: sourceGeneration,
		CatalogGeneration: root.Digest,
		Removed:           service.Disposition == servicecatalog.DispositionRejected,
	}
	generation, err := projectionDigest(projection)
	if err != nil {
		return servicecatalog.ServiceProjection{}, err
	}
	projection.GenerationDigest = generation
	return projection, nil
}

func projectionDigest(projection servicecatalog.ServiceProjection) (string, error) {
	binding := struct {
		Schema      string                      `json:"schema"`
		Repository  string                      `json:"repository"`
		Service     servicecatalog.Service      `json:"service"`
		Memberships []servicecatalog.Membership `json:"memberships"`
	}{
		Schema: desiredServiceSchema, Repository: projection.Repository,
		Service: projection.Service, Memberships: projection.Memberships,
	}
	raw, err := canonical(binding)
	if err != nil {
		return "", err
	}
	return digest(desiredServiceSchema+"\x00", raw), nil
}

// legacyProjectionDigest recomputes the T41.5 projection digest, which also
// bound the repository-wide source generation. It is used only to validate
// retained legacy rows and legacy active identities.
func legacyProjectionDigest(projection servicecatalog.ServiceProjection) (string, error) {
	binding := struct {
		Schema           string                      `json:"schema"`
		Repository       string                      `json:"repository"`
		SourceGeneration string                      `json:"source_generation"`
		Service          servicecatalog.Service      `json:"service"`
		Memberships      []servicecatalog.Membership `json:"memberships"`
	}{
		Schema: legacyDesiredServiceSchema, Repository: projection.Repository,
		SourceGeneration: projection.SourceGeneration,
		Service:          projection.Service, Memberships: projection.Memberships,
	}
	raw, err := canonical(binding)
	if err != nil {
		return "", err
	}
	return digest(legacyDesiredServiceSchema+"\x00", raw), nil
}

func validDesiredGenerationInput(
	projection servicecatalog.ServiceProjection,
	incarnation uint64,
) bool {
	return incarnation != 0 && validDigest(projection.GenerationDigest) &&
		validDigest(projection.SourceGeneration) &&
		validDigest(projection.CatalogGeneration) && projection.Repository != "" &&
		projection.Service.Key != ""
}

func desiredGenerationDigest(
	schema string,
	projection servicecatalog.ServiceProjection,
	incarnation uint64,
	projectionDigest string,
) (string, error) {
	binding := struct {
		Schema           string `json:"schema"`
		Repository       string `json:"repository"`
		ServiceKey       string `json:"service_key"`
		Incarnation      uint64 `json:"incarnation"`
		ProjectionDigest string `json:"projection_digest"`
	}{
		Schema: schema, Repository: projection.Repository,
		ServiceKey: projection.Service.Key, Incarnation: incarnation,
		ProjectionDigest: projectionDigest,
	}
	raw, err := canonical(binding)
	if err != nil {
		return "", err
	}
	return digest(schema+"\x00", raw), nil
}

// ServiceDesiredGeneration is the v2 service-local desired identity: the
// projection digest (repository, service record, memberships) plus the
// store-minted incarnation.
func ServiceDesiredGeneration(
	projection servicecatalog.ServiceProjection,
	incarnation uint64,
) (string, error) {
	if !validDesiredGenerationInput(projection, incarnation) {
		return "", fmt.Errorf("%w: desired generation input", ErrInvalid)
	}
	return desiredGenerationDigest(
		desiredGenerationSchema, projection, incarnation, projection.GenerationDigest,
	)
}

// LegacyServiceDesiredGeneration recomputes the T41.5 desired identity of the
// same projection, which also bound its root's source generation.
func LegacyServiceDesiredGeneration(
	projection servicecatalog.ServiceProjection,
	incarnation uint64,
) (string, error) {
	if !validDesiredGenerationInput(projection, incarnation) {
		return "", fmt.Errorf("%w: desired generation input", ErrInvalid)
	}
	legacy, err := legacyProjectionDigest(projection)
	if err != nil {
		return "", err
	}
	return desiredGenerationDigest(
		legacyDesiredGenerationSchema, projection, incarnation, legacy,
	)
}

// ValidateStateProjection proves that one persisted v3 state row still binds
// either its desired projection or its independently active projection.
//
// For a v2 row the desired and active generations are service-local, and the
// source/catalog generations on the row are provenance: the immutable root
// where that identity last changed. A desired projection from a later root
// that carries the same service-local identity therefore validates; when the
// projection comes from the provenance root itself, its source generation
// must also be exact. Active validation stays root-exact: it is for a
// projection opened from the row's pinned active root. A current row served
// from a later root uses ValidateCurrentStateProjection instead.
func ValidateStateProjection(
	state servicecatalog.ServiceState,
	projection servicecatalog.ServiceProjection,
	active bool,
) error {
	if err := ValidateServiceState(state, true); err != nil {
		return err
	}
	if IsLegacyServiceState(state) {
		return validateLegacyStateProjection(state, projection, active)
	}
	desired, err := ServiceDesiredGeneration(projection, state.Incarnation)
	if err != nil {
		return err
	}
	if active {
		if state.ActiveCatalogGeneration != projection.CatalogGeneration ||
			state.ActiveSourceGeneration != projection.SourceGeneration {
			return fmt.Errorf("%w: active projection identity", ErrInvalid)
		}
		if state.ActiveDesiredGeneration == desired {
			return nil
		}
		// A v2 row rewritten during the PHEBS-62 upgrade may retain the legacy
		// active identity of its exact pinned root until it is activated.
		legacy, legacyErr := LegacyServiceDesiredGeneration(projection, state.Incarnation)
		if legacyErr != nil || state.ActiveDesiredGeneration != legacy {
			return fmt.Errorf("%w: active projection identity", ErrInvalid)
		}
		return nil
	}
	if state.DesiredCatalogGeneration == projection.CatalogGeneration &&
		state.DesiredSourceGeneration != projection.SourceGeneration {
		return fmt.Errorf("%w: desired projection identity", ErrInvalid)
	}
	return validateDesiredProjectionRecord(state, projection, desired)
}

// ValidateCurrentStateProjection proves that a v2 row's active identity is
// its desired identity and that the projection (from any root, typically the
// selected root) carries exactly that service-local identity. The row's older
// pinned provenance root then need not be opened to serve it.
func ValidateCurrentStateProjection(
	state servicecatalog.ServiceState,
	projection servicecatalog.ServiceProjection,
) error {
	if IsLegacyServiceState(state) || state.ActiveDesiredGeneration == "" ||
		state.ActiveDesiredGeneration != state.DesiredGeneration {
		return fmt.Errorf("%w: current projection identity", ErrInvalid)
	}
	return ValidateStateProjection(state, projection, false)
}

func validateLegacyStateProjection(
	state servicecatalog.ServiceState,
	projection servicecatalog.ServiceProjection,
	active bool,
) error {
	desired, err := LegacyServiceDesiredGeneration(projection, state.Incarnation)
	if err != nil {
		return err
	}
	if active {
		if state.ActiveDesiredGeneration != desired ||
			state.ActiveSourceGeneration != projection.SourceGeneration ||
			state.ActiveCatalogGeneration != projection.CatalogGeneration {
			return fmt.Errorf("%w: active projection identity", ErrInvalid)
		}
		return nil
	}
	// DesiredCatalogGeneration records the immutable root where this
	// service-local desired identity last changed. A sibling-only catalog
	// successor therefore keeps the older provenance while the desired digest,
	// source generation, and complete service projection remain exact. Active
	// validation above stays root-exact because it opens that historical root.
	if state.DesiredSourceGeneration != projection.SourceGeneration {
		return fmt.Errorf("%w: desired projection identity", ErrInvalid)
	}
	return validateDesiredProjectionRecord(state, projection, desired)
}

func validateDesiredProjectionRecord(
	state servicecatalog.ServiceState,
	projection servicecatalog.ServiceProjection,
	desired string,
) error {
	service := projection.Service
	if state.DesiredGeneration != desired ||
		state.ServiceKey != service.Key || state.DisplayName != service.DisplayName ||
		state.Disposition != service.Disposition || state.Origin != service.Origin ||
		state.Reason != service.Reason ||
		!slices.Equal(state.Successors, service.Successors) ||
		state.Removed != projection.Removed {
		return fmt.Errorf("%w: desired projection identity", ErrInvalid)
	}
	return nil
}
