package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/callerexecute"
	"github.com/bmeddeb/phebs/internal/callerpublication"
	"github.com/bmeddeb/phebs/internal/compat"
	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/dispatchadmission"
	"github.com/bmeddeb/phebs/internal/extract"
	"github.com/bmeddeb/phebs/internal/extract/extractors/gocaller"
	"github.com/bmeddeb/phebs/internal/extract/extractors/kafkago"
	"github.com/bmeddeb/phebs/internal/extract/extractors/protodecl"
	"github.com/bmeddeb/phebs/internal/extract/extractors/scipfield"
	"github.com/bmeddeb/phebs/internal/extract/extractors/thriftdecl"
	"github.com/bmeddeb/phebs/internal/extract/extractors/thriftfield"
	"github.com/bmeddeb/phebs/internal/packrelease"
	"github.com/bmeddeb/phebs/internal/resolvermaterialize"
)

// serveExactMode reads the exact-report and exact-read mode switches.
func serveExactMode() (exactReports, exactReads bool, err error) {
	exactReports, err = t4013ExactReportsEnabled()
	if err != nil {
		return false, false, err
	}
	exactReads, err = t421ExactReadsEnabled()
	if err != nil {
		return false, false, err
	}
	return exactReports, exactReads, nil
}

// readServeSemanticLaunch reads the admitted semantic launch request and
// validates the serve selection against the exact modes.
func readServeSemanticLaunch(flags *serveFlags, exactReads, exactReports bool) (*t422SemanticLaunch, error) {
	semanticLaunch, err := readT422SemanticLaunch(dispatchadmission.ProcessContext(), os.Stdin)
	if err != nil {
		return nil, err
	}
	if err := semanticLaunch.validateServeSelection(flags.addr, flags.positional, exactReads, exactReports); err != nil {
		return nil, err
	}
	return semanticLaunch, nil
}

// loadServeConfig loads the server config for the admitted launch and binds
// the synthetic demo fixtures selected by environment.
func loadServeConfig(semanticLaunch *t422SemanticLaunch, flags *serveFlags) (*config.Config, []byte, error) {
	if semanticLaunch == nil {
		cfg, rawConfig, err := newServeConfigSource(flags).load()
		if err == nil {
			reportT4013Startup("config_loaded")
		}
		return cfg, rawConfig, err
	}
	cfg, rawConfig, err := semanticLaunch.loadConfig(flags.configPath, flags.allowInsecurePerms)
	if err != nil {
		return nil, nil, err
	}
	reportT4013Startup("config_loaded")
	if err := applyServeConfigOverrides(cfg, flags.addr); err != nil {
		return nil, nil, err
	}
	return cfg, rawConfig, nil
}

// serveConfigSource produces the running serve configuration from its
// original file: the same permission policy, strict parse and the same
// environment-driven fixture bindings and -addr override as startup. A
// candidate loaded this way is comparable with the running configuration.
// Exact-mode semantic launch is not file-backed and stays outside.
type serveConfigSource struct {
	path               string
	allowInsecurePerms bool
	addr               string
}

func newServeConfigSource(flags *serveFlags) serveConfigSource {
	return serveConfigSource{
		path:               flags.configPath,
		allowInsecurePerms: flags.allowInsecurePerms,
		addr:               flags.addr,
	}
}

func (s serveConfigSource) load() (*config.Config, []byte, error) {
	cfg, rawConfig, err := loadServerConfig(s.path, s.allowInsecurePerms)
	if err != nil {
		return nil, nil, err
	}
	if err := applyServeConfigOverrides(cfg, s.addr); err != nil {
		return nil, nil, err
	}
	return cfg, rawConfig, nil
}

// applyServeConfigOverrides applies the environment-driven fixture bindings
// and the -addr override to a freshly loaded configuration. Startup and a
// future file reload must run the same post-processing, so the running
// configuration and a candidate stay comparable.
func applyServeConfigOverrides(cfg *config.Config, addr string) error {
	cohortValue, cohortPresent := os.LookupEnv("PHEBS_DEV_COHORT")
	cohort, err := parseDevCohort(cohortValue, cohortPresent)
	if err != nil {
		return err
	}
	if fixture := os.Getenv("PHEBS_T307_NEUTRAL_SERVICE_REPO"); fixture != "" {
		if err := bindT307NeutralServiceDemo(cfg, fixture, cohort); err != nil {
			return err
		}
		log.Printf(
			"WARNING: neutral T30.7 %s demo enabled from %s; provisional evidence remains validation-gated",
			cohort, fixture,
		)
	}
	if catalog := os.Getenv("PHEBS_T335_SERVICE_CATALOG"); catalog != "" {
		fixture := os.Getenv("PHEBS_T307_NEUTRAL_SERVICE_REPO")
		if err := bindT335ServiceDirectoryDemo(cfg, fixture, catalog, cohort); err != nil {
			return err
		}
		log.Printf(
			"WARNING: neutral T33.5 multi-service directory enabled from %s; catalog metadata establishes no relationship or accuracy claim",
			catalog,
		)
	}
	if fixture, catalog := os.Getenv("PHEBS_T344_SERVICE_SEARCH_REPO"),
		os.Getenv("PHEBS_T344_SERVICE_SEARCH_CATALOG"); fixture != "" || catalog != "" {
		if err := bindT344ServiceSearchDemo(cfg, fixture, catalog); err != nil {
			return err
		}
		log.Printf(
			"WARNING: neutral T34.4 whole-repository service-search demo enabled; scope receipts establish no evidence, accuracy, or release claim",
		)
	}
	if fixture := os.Getenv("PHEBS_THRIFT_FIELD_DEMO_REPO"); fixture != "" {
		if err := bindSyntheticThriftFieldDemo(cfg, fixture); err != nil {
			return err
		}
		log.Printf(
			"WARNING: synthetic Thrift field-zero repository enabled from %s; not production evidence",
			fixture,
		)
	}
	if addr != "" {
		cfg.Server.Addr = addr
	}
	return nil
}

// newServeExtractionRegistries wires the extractor set and the resolver,
// caller-leaf, and caller-publication registries. The extractor set is the union
// of the provisional-dark admission (unchanged, gated by the experimental
// switches) and the ordinary/released admission computed solely from verified
// signed PackRelease records. Registration into the released set is never
// obtained by toggling a provisional extraction switch.
func newServeExtractionRegistries(d *serveDeps) error {
	cfg := d.cfg
	dark := evidenceExtractors(
		cfg.Experimental.ProvisionalProtoExtraction,
		cfg.Experimental.ProvisionalThriftExtraction,
		cfg.Experimental.ProvisionalThriftFieldExtraction,
		cfg.Experimental.ProvisionalKafkaExtraction,
	)
	released, claims, err := releasedExtractors(d.ctx, cfg)
	if err != nil {
		return err
	}
	d.releasedClaims = claims
	d.releasedDomains = make(map[string]bool, len(released))
	for _, extractor := range released {
		d.releasedDomains[extractor.Domain()] = true
	}
	d.exs = mergeExtractors(dark, released)
	resolverRegistry, err := resolvermaterialize.NewRegistry(d.exs)
	if err != nil {
		return err
	}
	d.resolverRegistry = resolverRegistry
	callerRegistry, err := callerexecute.NewRegistry(d.exs)
	if err != nil {
		return err
	}
	d.callerRegistry = callerRegistry
	d.callerPublications = callerpublication.NewRegistry(
		callerexecute.Root(cfg.Server.DataDir),
	)
	return nil
}

// packRecipes is the fixed in-tree registry mapping a canonical pack identifier
// to the extractors that implement it. Binding a recipe permits a verified
// signed selection to admit it; registration alone admits nothing. There is no
// third-party loader and no manifest-selected arbitrary code: a released pack
// resolves only through this exact in-tree registry.
var packRecipes = map[string]func() []extract.Extractor{
	protobufFieldPackID:     protobufFieldRecipe, // T51.2: exact committed Open API recipe; signature still required
	apacheThriftFieldPackID: apacheThriftFieldRecipe,
	thriftRWFieldPackID:     thriftRWFieldRecipe,
	callerMapPackID:         callerMapRecipe,        // T47.5: signed integration-test qualification
	protobufContractPackID:  protobufContractRecipe, // T49.3: independent declaration-only admission
	kafkaProducerPackID:     kafkaProducerRecipe,    // T55.3: bound beside its first signed record
	kafkaConsumerPackID:     kafkaConsumerRecipe,    // T56.3: bound beside its first signed record
	thriftContractPackID:    thriftContractRecipe,   // T49.3: bound beside its first signed record
	thriftCallerMapPackID:   thriftCallerMapRecipe,  // PHEBS-42: bound beside its first signed record
}

// releasedClaims is the fixed in-tree registry of released product claims that
// are verdict services rather than extractor recipes, mapping each pack
// identifier to the implementation identity a release binds. Like packRecipes
// it is the sole path a verified record admits a claim through: the Buf WIRE
// claim (T53.3) is bound here in the same change as its first signed record.
var releasedClaims = map[string]string{
	wireCompatibilityPackID: "check_wire_compatibility@buf-" + compat.Version + "-" + compat.Policy,
	kafkaTopicsPackID:       "list_kafka_topics@" + api.TopicInventorySchemaVersion, // T57.3
	callerComparisonPackID:  "compare_operation_callers@" + api.CallerComparisonSchemaVersion,
	// PHEBS-45: the same operation report, admitted for Thrift endpoints.
	thriftOperationImpactPackID: "build_operation_impact_report@" + api.OperationImpactSchemaVersion + "+thrift",
	// PHEBS-44: the same exact comparison service, admitted for Thrift pairs.
	thriftCallerComparisonPackID: "compare_operation_callers@" + api.CallerComparisonSchemaVersion + "+thrift-pairs",
	operationImpactPackID:        "build_operation_impact_report@" + api.OperationImpactSchemaVersion,
	changeImpactPackID: "build_contract_change_impact@" + api.ContractImpactReportSchemaVersion +
		"+buf-" + compat.Version + "-" + compat.Policy, // PHEBS-41
}

// callerComparisonPackID is the protobuf caller comparison. Claim 1.1.0
// (PHEBS-49) inherits the Caller Map's embedded-descriptor attribution, and
// claim 1.2.0 (PHEBS-50) its declared-descriptor attribution.
const (
	callerComparisonPackID       = "phebs.grpc.caller.comparison"
	callerComparisonClaimVersion = "1.4.0"
)

// thriftCallerComparisonPackID is the PHEBS-44 claim: caller comparison for
// Thrift-to-Thrift endpoint pairs, admitted only beside the released Thrift
// Caller Map recipe (see releasedThriftCallerComparison). Mixed protobuf and
// Thrift pairs stay unreleased.
const (
	thriftCallerComparisonPackID       = "phebs.thrift.caller.comparison"
	thriftCallerComparisonClaimVersion = "1.6.0"
)
const operationImpactPackID = "phebs.contract.impact.operation"
const operationImpactClaimVersion = "1.4.0" // PHEBS-51

// thriftOperationImpactPackID is the PHEBS-45 claim: the operation Impact
// report for exact Thrift endpoints, admitted only beside the released Thrift
// Caller Map recipe (see releasedThriftOperationImpact).
const (
	thriftOperationImpactPackID       = "phebs.thrift.impact.operation"
	thriftOperationImpactClaimVersion = "1.6.0"
)

// changeImpactPackID is the PHEBS-41 composed change-impact claim: the
// released Buf WIRE verdict enriched only by released field references, as
// proof-enriched compatibility and field/change Contract Impact reports. It
// admits nothing alone; see releasedChangeImpact.
const changeImpactPackID = "phebs.protobuf.change-impact"
const changeImpactClaimVersion = "1.0.0"

// kafkaProducerPackID is the T55.1 site-coverage card
// (docs/KAFKA_PRODUCER_QUALITY_PROTOCOL.md): the kafka-producer plane alone.
// T55.3 bound kafkaProducerRecipe into packRecipes with its first signed record.
const kafkaProducerPackID = "phebs.kafka.producer"

// kafkaProducerRecipe is the producer plane only. It never brings the
// kafka-consumer extractor, which the shared provisional Kafka switch admits
// together with it; Epic 56 releases the consumer plane on its own result.
func kafkaProducerRecipe() []extract.Extractor {
	return []extract.Extractor{kafkago.NewProducer()}
}

// kafkaConsumerPackID is the T56.1 site-coverage card
// (docs/KAFKA_CONSUMER_QUALITY_PROTOCOL.md): the kafka-consumer plane alone.
// T56.3 bound kafkaConsumerRecipe into packRecipes with its first signed record.
const kafkaConsumerPackID = "phebs.kafka.consumer"

// kafkaConsumerRecipe is the consumer plane only; it never brings the
// producer extractor, which has its own release (T55.3).
func kafkaConsumerRecipe() []extract.Extractor {
	return []extract.Extractor{kafkago.NewConsumer()}
}

// thriftContractPackID is the T49.2 Thrift declaration card
// (docs/THRIFT_DECLARATION_QUALITY_PROTOCOL.md): thrift-contract alone, served
// through Contract Atlas. T49.3 bound thriftContractRecipe with its first
// signed record.
const thriftContractPackID = "phebs.thrift.contract"

// thriftContractRecipe is the declaration domain only; it never brings the
// Thrift consumer or caller extractors, whose sections Atlas then names
// unavailable.
func thriftContractRecipe() []extract.Extractor {
	return []extract.Extractor{thriftdecl.New()}
}

// protobufContractPackID names the declaration-only Atlas pack; Caller Map
// separately carries the same declaration extractor for its discovery.
const protobufContractPackID = "phebs.protobuf.contract"

func protobufContractRecipe() []extract.Extractor {
	return []extract.Extractor{protodecl.New()}
}

// The first stable field recipe is independent of declaration discovery,
// callers, consumer syntax, compatibility and Impact. Source proto bytes are
// read by its exact field join; this does not publish an Atlas declaration bridge.
const protobufFieldPackID = "phebs.protobuf.field.go"
const protobufFieldClaimVersion = "1.0.0"

func protobufFieldRecipe() []extract.Extractor {
	return []extract.Extractor{scipfield.NewCommittedOpenAPI()}
}

const (
	apacheThriftFieldPackID = "phebs.thrift.field.apache"
	thriftRWFieldPackID     = "phebs.thrift.field.thriftrw"
	thriftFieldClaimVersion = "1.0.0"
)

func apacheThriftFieldRecipe() []extract.Extractor {
	return []extract.Extractor{thriftfield.NewCommittedApache()}
}

func thriftRWFieldRecipe() []extract.Extractor {
	return []extract.Extractor{thriftfield.NewCommittedThriftRW()}
}

// wireCompatibilityPackID is the T53.3 claim card in
// docs/WIRE_COMPATIBILITY_PROTOCOL.md §9: never report a wire-breaking change
// as compatible, conservative only in the two disclosed classes.
const wireCompatibilityPackID = "phebs.protobuf.wire.buf"

// kafkaTopicsPackID is the T57.3 combined Topics claim
// (docs/TOPICS_QUALITY_PROTOCOL.md): the composed inventory over both released
// Kafka planes. It admits nothing alone; see releasedKafkaTopics.
const kafkaTopicsPackID = "phebs.kafka.topics"

// releaseLoadBindings supplies what a released record must match before it may
// load: the artifact resolver, the running implementation identity and the
// present referenced-artifacts root. Production derives all three from present
// fact (release_identity.go): the running binary, toolchain and
// pack-implementation identity are machine-derived, and the
// referenced-artifacts root and resolver come from one census of the configured
// artifact directory. It stays a variable only so tests can substitute a
// fixture build's bindings. With no artifacts directory configured it returns
// unbound options, so a governing released record refuses startup
// (unresolved_reference) instead of loading without a binding.
var releaseLoadBindings = deriveReleaseLoadBindings

// releasedExtractors computes the ordinary/released admission set from the
// verified signed PackRelease records named by cfg.ReleaseSelection. It is the
// sole path into that set and is read once at this admitted startup boundary,
// never on a request, sync, or per-query path:
//
//   - The effective selection comes from resolveReleaseSelection: a
//     configured Path, else the release package layout beside the running
//     executable verified against the in-tree anchor (T48.6), else none. No
//     selection admits nothing and adds no pack work; a build without a
//     package layout costs one directory stat, and package_default: off
//     performs no read at all.
//   - A selected Path whose records fail verification refuses startup, and a
//     governing released record refuses it unless releaseLoadBindings actually
//     binds it to this binary and its artifacts.
//   - A pack whose governing record is suspended, retired, design, shadow or
//     experimental-dark, has expired or is not yet approved, or whose
//     release_id the operator revoked, is withdrawn rather than refused: it is
//     not admitted and no older record replaces it.
//     Each withdrawal is named in one bounded startup log line, so suspension
//     and rollback are observable instead of only an absent pack.
//   - A verified released pack with no fixed in-tree recipe is an unresolved
//     release inconsistency and refuses startup rather than silently admitting
//     nothing, so a released authorization can never outrun its implementation.
func releasedExtractors(ctx context.Context, cfg *config.Config) ([]extract.Extractor, map[string]bool, error) {
	source, ok, err := resolveReleaseSelection(cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("pack release selection: %w", err)
	}
	if !ok {
		return nil, nil, nil
	}
	logPackageSelection(source)
	keys, err := releaseKeyRing(source.keys)
	if err != nil {
		return nil, nil, err
	}
	opts := packrelease.Options{Keys: keys, Revoked: revokedReleaseIDs(source.revoked)}
	selection, err := packrelease.LoadSelectionWithBindings(ctx, source.path, opts,
		func(ctx context.Context) (packrelease.Options, error) {
			return releaseLoadBindings(ctx, source.artifactsPath)
		})
	if err != nil {
		return nil, nil, fmt.Errorf("pack release selection: %w", err)
	}
	// Named before the empty-selection return: a directory holding only
	// suspended or revoked records admits nothing, which is exactly when the
	// operator needs to see that the withdrawal took effect.
	logWithdrawnSelection(selection.Withdrawn())
	if selection.Empty() {
		return nil, nil, nil
	}
	released := make([]extract.Extractor, 0, selection.Count())
	claims := map[string]bool{}
	var apacheFields, rwFields bool
	for _, packID := range selection.PackIDs() {
		if packID == operationImpactPackID {
			record, _ := selection.Released(packID)
			if record.PackClaimVersion != operationImpactClaimVersion {
				return nil, nil, fmt.Errorf("unsupported operation Impact claim version %q", record.PackClaimVersion)
			}
		}
		if packID == changeImpactPackID {
			record, _ := selection.Released(packID)
			if record.PackClaimVersion != changeImpactClaimVersion {
				return nil, nil, fmt.Errorf("unsupported change Impact claim version %q", record.PackClaimVersion)
			}
		}
		if packID == thriftOperationImpactPackID {
			record, _ := selection.Released(packID)
			if record.PackClaimVersion != thriftOperationImpactClaimVersion {
				return nil, nil, fmt.Errorf("unsupported Thrift operation Impact claim version %q", record.PackClaimVersion)
			}
		}
		if packID == thriftCallerComparisonPackID {
			record, _ := selection.Released(packID)
			if record.PackClaimVersion != thriftCallerComparisonClaimVersion {
				return nil, nil, fmt.Errorf("unsupported Thrift caller comparison claim version %q", record.PackClaimVersion)
			}
		}
		if packID == callerMapPackID {
			record, _ := selection.Released(packID)
			if record.PackClaimVersion != callerMapClaimVersion {
				return nil, nil, fmt.Errorf("unsupported Caller Map claim version %q", record.PackClaimVersion)
			}
		}
		if packID == callerComparisonPackID {
			record, _ := selection.Released(packID)
			if record.PackClaimVersion != callerComparisonClaimVersion {
				return nil, nil, fmt.Errorf("unsupported caller comparison claim version %q", record.PackClaimVersion)
			}
		}
		if packID == thriftCallerMapPackID {
			record, _ := selection.Released(packID)
			if record.PackClaimVersion != thriftCallerMapClaimVersion {
				return nil, nil, fmt.Errorf("unsupported Thrift Caller Map claim version %q", record.PackClaimVersion)
			}
		}
		if packID == protobufFieldPackID {
			record, _ := selection.Released(packID)
			if record.PackClaimVersion != protobufFieldClaimVersion {
				return nil, nil, fmt.Errorf("unsupported protobuf field claim version %q", record.PackClaimVersion)
			}
		}
		if packID == apacheThriftFieldPackID || packID == thriftRWFieldPackID {
			if _, ok := packRecipes[packID]; !ok {
				return nil, nil, fmt.Errorf("released Thrift field pack %q has no fixed in-tree recipe", packID)
			}
			record, _ := selection.Released(packID)
			if record.PackClaimVersion != thriftFieldClaimVersion {
				return nil, nil, fmt.Errorf("unsupported Thrift field claim version %q", record.PackClaimVersion)
			}
			apacheFields = apacheFields || packID == apacheThriftFieldPackID
			rwFields = rwFields || packID == thriftRWFieldPackID
			continue
		}
		if _, claim := releasedClaims[packID]; claim {
			claims[packID] = true
			continue
		}
		recipe, ok := packRecipes[packID]
		if !ok {
			return nil, nil, fmt.Errorf(
				"pack release selection: released pack %q has no fixed in-tree recipe; "+
					"refusing to admit an unbound release", packID,
			)
		}
		released = append(released, recipe()...)
	}
	// Compose before domain de-duplication: two independent signed recipes
	// share one domain, one input pass and an exact selected-set version.
	switch {
	case apacheFields && rwFields:
		released = append(released, thriftfield.NewCommittedApacheThriftRW())
	case apacheFields:
		released = append(released, thriftfield.NewCommittedApache())
	case rwFields:
		released = append(released, thriftfield.NewCommittedThriftRW())
	}
	return released, claims, nil
}

// releaseKeyRing builds the operator-controlled ed25519 trust anchor from the
// configured keys. A malformed key refuses startup; the ring is never populated
// from a release record's own embedded key material.
func releaseKeyRing(keys []config.ReleaseKey) (packrelease.KeyRing, error) {
	ring := make(packrelease.KeyRing, len(keys))
	for _, key := range keys {
		public, err := packrelease.ParsePublicKey(key.PublicKey)
		if err != nil {
			return nil, fmt.Errorf("pack release key %q: %w", key.ID, err)
		}
		ring[key.ID] = public
	}
	return ring, nil
}

// revokedReleaseIDs reshapes the operator's configured revocation list into the
// lookup the selection judges a governing record against. Configuration parsing
// already proved each entry unique and within a release_id's grammar, so this
// only changes the shape. An empty list yields nil, which keeps the dark default
// allocation-free and the selection's behavior unchanged.
func revokedReleaseIDs(ids []string) map[string]struct{} {
	if len(ids) == 0 {
		return nil
	}
	revoked := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		revoked[id] = struct{}{}
	}
	return revoked
}

// maxLoggedWithdrawals bounds how much withdrawal detail one startup logs. The
// selection already bounds the governing-record count, so this caps only the
// diagnostic's own length and never the selection's contents.
const maxLoggedWithdrawals = 16

// logWithdrawnSelection names the packs a configured selection directory holds
// that are not admitted, so a suspension or a revocation has an observable
// startup effect instead of only an absent pack. It discloses a pack identifier
// taken from an authenticated record (already within the identifier grammar)
// and a bounded cause, never a record's contents, signature, artifacts or any
// repository data.
func logWithdrawnSelection(withdrawn []packrelease.Withdrawal) {
	if len(withdrawn) == 0 {
		return
	}
	detailed := withdrawn
	if len(detailed) > maxLoggedWithdrawals {
		detailed = detailed[:maxLoggedWithdrawals]
	}
	pairs := make([]string, 0, len(detailed))
	for _, entry := range detailed {
		pairs = append(pairs, entry.PackID+"="+entry.Cause)
	}
	suffix := ""
	if omitted := len(withdrawn) - len(detailed); omitted > 0 {
		suffix = fmt.Sprintf(", %d more omitted", omitted)
	}
	log.Printf("pack release selection: %d configured pack(s) not admitted: %s%s",
		len(withdrawn), strings.Join(pairs, ", "), suffix)
}

// mergeExtractors concatenates the provisional-dark and released admission sets
// so each domain registers exactly once. A released recipe governs its domain:
// a dark extractor for the same domain, at any version, is dropped rather than
// registered beside it or preferred over it. Order is dark-then-released for
// deterministic registry construction. With no released extractors it returns
// the dark set unchanged, preserving today's behavior byte for byte.
func mergeExtractors(dark, released []extract.Extractor) []extract.Extractor {
	if len(released) == 0 {
		return dark
	}
	releasedDomains := make(map[string]struct{}, len(released))
	for _, extractor := range released {
		releasedDomains[extractor.Domain()] = struct{}{}
	}
	merged := make([]extract.Extractor, 0, len(dark)+len(released))
	for _, extractor := range dark {
		if _, governed := releasedDomains[extractor.Domain()]; !governed {
			merged = append(merged, extractor)
		}
	}
	seen := make(map[string]struct{}, len(released))
	for _, extractor := range released {
		if _, duplicate := seen[extractor.Domain()]; duplicate {
			continue
		}
		seen[extractor.Domain()] = struct{}{}
		merged = append(merged, extractor)
	}
	return merged
}

// callerMapPackID is the stable pack identity of the Caller Map recipe frozen
// by T47.2a: `phebs.grpc.caller.go` in docs/PROTO_GRPC_PACK_CARDS.md ("Exact
// Go gRPC callers"), grpc-caller 1.6.0, schema t20-caller-v1. T47.5 signs the
// released record against this identity. The released recipe has a distinct
// admission version so experimental caller generations cannot be reused.
//
// Claim 1.1.0 (PHEBS-49) also relates protoc-gen-go-grpc clients to their
// committed .proto through the resolver catalog's embedded-descriptor rule
// (resolver pack 1.7.0); the extractor recipe is unchanged. Claim 1.2.0
// (PHEBS-50) binds clients whose .proto is not committed, or is stale, to the
// declaration proto-contract 5.0.0 reads from the generated descriptor
// (resolver pack 1.8.0). Claim 1.3.0 (PHEBS-56, resolver pack 1.10.0) also
// resolves calls through a local interface that exactly one generated client
// satisfies. Claim 1.4.0 (PHEBS-51, resolver pack 1.11.0) parses mapped
// generated sources up to 10 MiB (4 MiB before).
const (
	callerMapPackID       = "phebs.grpc.caller.go"
	callerMapClaimVersion = "1.4.0"
)

// callerMapRecipe is the fixed in-tree extractor set implementing the T47.2a
// frozen Go/gRPC-Protobuf recipe. The declaration extractor travels with the
// caller extractor on purpose: resolved callers are attributed through
// repository-committed declaration lineage, so the recipe names every
// extractor the product reads. A released Caller Map therefore admits its
// necessary declaration discovery because this recipe carries it, never
// because the experimental protobuf umbrella happened to be switched on.
//
// The caller admission version flows through candidate, resolver and caller
// generation identities. Existing startup reconciliation queues replacement
// before retiring incompatible experimental publications; existing read fences
// reject them before serving. The extraction algorithm and source rules match
// gocaller 1.6.0; only verified released admission constructs this recipe.
func callerMapRecipe() []extract.Extractor {
	return []extract.Extractor{
		protodecl.New(),
		releasedGRPCCaller{gocaller.NewGRPC()},
	}
}

type releasedGRPCCaller struct{ extract.Extractor }

func (releasedGRPCCaller) Version() string { return "1.6.0-released.1" }

// thriftCallerMapPackID is the PHEBS-42 Thrift Caller Map: Go callers of
// Apache-Thrift-compiler-generated clients, attributed through the released
// Thrift declaration lineage. It mirrors callerMapPackID for the Thrift lane.
// Claim 1.1.0 (PHEBS-46) adds thriftrw-plugin-yarpc clients, related through
// the resolver catalog's hash-verified thriftrw provenance (resolver pack
// 1.4.0); the extractor recipe is unchanged. Claim 1.4.0 (PHEBS-56, resolver
// pack 1.9.0) makes calls through a local client interface explicit
// abstentions when the file imports only the thriftrw module package, and
// claim 1.5.0 (PHEBS-56, resolver pack 1.10.0) resolves calls through a local
// interface that exactly one generated client satisfies. Claim 1.6.0
// (PHEBS-51, resolver pack 1.11.0) resolves methods inherited through
// extends and parses mapped generated sources up to 10 MiB. Thrift
// caller comparison is its own claim (thriftCallerComparisonPackID, PHEBS-44), and so is Thrift
// operation Impact (thriftOperationImpactPackID, PHEBS-45).
const (
	thriftCallerMapPackID       = "phebs.thrift.caller.go"
	thriftCallerMapClaimVersion = "1.6.0"
)

// thriftCallerMapRecipe carries the Thrift declaration extractor for the same
// reason callerMapRecipe carries protodecl: resolved callers need the
// repository-committed declaration lineage. The caller algorithm and source
// rules are gocaller 1.6.0 unchanged; the distinct admission version keeps
// experimental Thrift caller generations from being reused as released ones.
func thriftCallerMapRecipe() []extract.Extractor {
	return []extract.Extractor{
		thriftdecl.New(),
		releasedThriftCaller{gocaller.NewThrift()},
	}
}

type releasedThriftCaller struct{ extract.Extractor }

func (releasedThriftCaller) Version() string { return "1.6.0-released.1" }
