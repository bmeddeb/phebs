// Package sdk is the capability-neutral API exposed to evidence extractors.
//
// It intentionally imports only context. In particular it does not expose the
// extraction worker, Git harness, filesystem paths, network clients, process
// execution, or the persistence layer. The architecture test in the parent
// package keeps both this package and extractor implementations on explicit
// import allowlists.
package sdk

import "context"

// SourceOutcome records processing, independently of whether any fact matched.
type SourceOutcome struct {
	Path       string `json:"path"`
	State      string `json:"state"`
	Reason     string `json:"reason"`
	BlobDigest string `json:"blob_digest"`
}

type sourceOutcomeContextKey struct{}

// WithSourceOutcomes enables an optional, fail-closed receipt sink.
func WithSourceOutcomes(ctx context.Context, sink func(SourceOutcome) error) context.Context {
	return context.WithValue(ctx, sourceOutcomeContextKey{}, sink)
}

func SourceOutcomesEnabled(ctx context.Context) bool {
	sink, _ := ctx.Value(sourceOutcomeContextKey{}).(func(SourceOutcome) error)
	return sink != nil
}

func ReportSourceOutcome(ctx context.Context, outcome SourceOutcome) error {
	sink, _ := ctx.Value(sourceOutcomeContextKey{}).(func(SourceOutcome) error)
	if sink == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return sink(outcome)
}

type diagnosticContextKey struct{}

// WithDiagnosticCounters asks an extractor to return its fixed aggregate
// operational counters. The default context keeps that accounting disabled.
func WithDiagnosticCounters(ctx context.Context) context.Context {
	return context.WithValue(ctx, diagnosticContextKey{}, true)
}

func DiagnosticCountersEnabled(ctx context.Context) bool {
	enabled, _ := ctx.Value(diagnosticContextKey{}).(bool)
	return enabled
}

// Corpus is the only input capability given to an extractor. Implementations
// enumerate regular files at one immutable repository commit and return
// individually bounded blobs. Extraction is deliberately streaming: after a
// successful Read, the extractor must emit every fact citing that blob before
// it reads another file. This lets the trusted worker validate exact spans
// while retaining at most one source blob at a time.
type Corpus interface {
	RepoName() string
	Commit() string
	WalkFiles(ctx context.Context, visit func(path string) error) error
	Read(ctx context.Context, path string) (Blob, error)
}

// SCIPCorpus is the optional, narrowly bounded capability for reading the
// manifest-selected SCIP blob. SCIP indexes have an independent, larger byte
// limit than source files; keeping this separate prevents an extractor from
// using that allowance for arbitrary repository content. Implementations must
// apply the same immutable-commit and digest guarantees as Corpus.Read.
// The index is parser input only: facts must continue to cite a subsequent
// source Corpus.Read under the one-blob streaming contract.
type SCIPCorpus interface {
	ReadSCIPIndex(ctx context.Context) (SCIPInput, error)
}

// SCIPDocumentScope is the trusted path-admission capability paired with a
// scoped SCIP input. Built-in readers call it for every parsed document before
// retaining occurrences. Whole-repository legacy corpora may omit it.
type SCIPDocumentScope interface {
	SCIPDocumentInScope(path string) bool
}

// SCIPTypedPartition identifies a corpus whose enumeration is the source
// scope paired with one typed input. Built-in extractors use it to avoid
// repeating ordinary syntax fallback already owned by member partitions.
type SCIPTypedPartition interface {
	SCIPTypedPartition() bool
}

// SCIPTypedDomain identifies a corpus whose domain also owns a typed-input
// partition. Built-in extractors use it to suppress ordinary syntax fallback
// in member partitions: the typed partition enumerates the same source scope
// and owns every claim once, so member fallback would only duplicate it.
type SCIPTypedDomain interface {
	SCIPTypedDomain() bool
}

// SCIPDocumentFilter is the optional focused-evidence lane filter paired with
// SCIPDocumentScope. Built-in SCIP readers first validate that every canonical
// document is in scope and globally safety-account its occurrences, then call
// this method before retaining any document semantics. Whole-repository
// corpora may omit it; their shipped behavior includes every in-scope
// document.
type SCIPDocumentFilter interface {
	SCIPDocumentIncluded(path string) bool
}

// SCIPInput preserves the real committed provenance of typed parser input.
// Present=false is a supported absence; Path may be empty when a configured
// unit deliberately has no typed-index designation.
type SCIPInput struct {
	Path string
	Blob
	Present bool
}

// Blob is one bounded, immutable file. Digest is SHA-256 over Content and is
// supplied by the trusted corpus harness so extractor output can cite it.
type Blob struct {
	Content string
	Digest  string
}

// AtomInput is the content-derived part of an evidence atom. Repository and
// commit placement are deliberately absent; the worker supplies those trusted
// provenance fields when it stages the fact.
type AtomInput struct {
	SchemaVersion       string
	BlobDigest          string
	StartByte           int
	EndByte             int
	RuleID              string
	AdapterConfigDigest string
	FactFingerprint     string
}

// AssertionInput is a semantic claim supported by the atom in the same Fact.
// Run ids, repository placement, and supporting ids are worker-owned.
type AssertionInput struct {
	Predicate string
	Subject   string
	Object    string
	Lineage   string
	Tier      string
	CodeRole  string
	Detail    string
}

// Fact is the streaming publication unit. One source span supports one claim;
// Emit returns only after the worker has accepted it into a bounded staged
// batch. This shape prevents an extractor from spoofing repository, commit,
// visibility, run, or supporting-atom provenance.
type Fact struct {
	Atom      AtomInput
	Assertion AssertionInput
	Path      string
	StartLine int
	EndLine   int
}

// FactChunk is the trusted worker transport for a bounded, ordered slice of
// validated facts. Extractors never construct chunks: they continue to stream
// one Fact at a time through Emit so the current source blob can be verified.
// The worker assigns the sequence and content-derived ID after validation and
// before staging the chunk under one invisible run.
type FactChunk struct {
	Schema   string
	Sequence uint64
	ID       string
	Facts    []Fact
}

// Coverage records successful scope and honest abstentions. Failures are
// retained for future extractor APIs, but the worker refuses to publish any
// result that reports one: an incomplete replacement set is never visible.
type Coverage struct {
	Protocols               []string
	Failures                []string
	UnresolvedCount         int
	ExcludedSCIPDocuments   int
	ExcludedSCIPDefinitions int
	ExcludedSCIPOccurrences int
	// Diagnostics are optional fixed aggregate counters for operational
	// zero-result diagnosis. They are never persisted as coverage identity and
	// must not contain paths, samples, or arbitrary extractor text.
	Diagnostics []DiagnosticCounter
}

type DiagnosticCounter struct {
	Name  string `json:"name"`
	Value int64  `json:"value"`
}

// Emit streams one fact to the trusted worker harness. The fact must cite the
// most recent successful Corpus.Read; emit all of that blob's facts before the
// next read. Accepted facts enter a bounded, deterministic worker-owned chunk;
// Emit does not transfer chunk construction or publication authority to the
// extractor.
type Emit func(Fact) error

// ImplementationRevisioner is implemented by an extractor whose observable
// behaviour changed without a change to Version, which signed pack claims and
// qualified artifacts bind. A positive revision enters the production
// extraction policy identity (PHEBS-37), so the next start re-extracts each
// repository once instead of reusing a result, or a terminal refusal, that
// the previous implementation produced at an unchanged head. Raise it with
// any change that can alter facts or refusals for some input; zero (or not
// implementing the method) declares no revision and keeps identities exact.
type ImplementationRevisioner interface {
	ImplementationRevision() uint32
}

// PartitionReplayable opts a pure extractor into cross-commit fact replay.
// Facts, candidate requirements and coverage must depend only on repository
// identity and the complete visible path/blob/typed-input capability. Commit,
// time and diagnostic hooks must not affect them. Behaviour changes still
// require Version or ImplementationRevision changes.
type PartitionReplayable interface {
	PartitionReplayable() bool
}

// Extractor is one evidence domain. Extract must be a pure function of the
// immutable Corpus and must return every Emit error to its caller.
type Extractor interface {
	Domain() string
	Version() string
	// Candidate declares whether a regular corpus path is in this extractor's
	// mandatory input population. The trusted worker inventories this predicate
	// before extraction and refuses publication unless every candidate was read.
	// The trusted Git walker may also evaluate it on symlink paths solely to
	// decide whether that alias requires same-commit validation; extractors still
	// enumerate and read only final regular paths.
	Candidate(path string) bool
	Extract(ctx context.Context, corpus Corpus, emit Emit) (Coverage, error)
}
