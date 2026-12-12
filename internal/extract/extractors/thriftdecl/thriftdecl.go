// Package thriftdecl extracts source-declared Thrift services, operations,
// and message shapes. It parses each bounded regular .thrift blob
// independently and performs no include resolution or cross-file linking.
// Operation request/response shapes are modeled wire-honestly as the implicit
// argument and result structs Thrift serializes (result field 0 is the
// success slot, throws clauses are result fields), emitted as synthetic
// same-file message declarations. Rule decisions D1-D9 are recorded in
// spike/t191/README.md (T19.1).
package thriftdecl

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"

	"go.uber.org/thriftrw/ast"
	"go.uber.org/thriftrw/idl"

	"github.com/bmeddeb/phebs/internal/extract/sdk"
	"github.com/bmeddeb/phebs/internal/idlpreflight"
	"github.com/bmeddeb/phebs/internal/thriftrwmodule"
)

const (
	domain        = "thrift-contract"
	version       = "1.2.0"
	schemaVersion = "t19-v1"

	// idl.Parse is in-process and does not accept a context. Preflight the
	// source with conservative size, token, and structural-depth ceilings so
	// a single candidate cannot hand it an unbounded working set.
	maxThriftSourceBytes   = idlpreflight.MaxFileBytes
	maxIncludeContextPaths = 64
	maxIncludeContextBytes = 4 << 10
	// Same-file typedef chains resolve through at most this many hops before
	// abstaining; cycles abstain immediately.
	maxTypedefChase = 16
	// Explicit Thrift field identifiers are positive i16 values.
	maxThriftFieldID = 32767

	// SHA-256 of the empty adapter configuration, matching protodecl.
	adapterConfigDigest = "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
)

// New returns the stateless extractor.
func New() sdk.Extractor { return thriftDecl{} }

type thriftDecl struct{}

func (thriftDecl) PartitionReplayable() bool { return true }

func (thriftDecl) Domain() string  { return domain }
func (thriftDecl) Version() string { return version }
func (thriftDecl) Candidate(filePath string) bool {
	return strings.HasSuffix(filePath, ".thrift") || IsEmbeddedModuleCandidate(filePath)
}

// IsEmbeddedModuleCandidate pre-filters thriftrw module sources by the
// generator's output name, <dir>/<dir>.go (PHEBS-47). The header, the
// ThriftModule descriptor and its SHA-1 decide; this only bounds the reads.
func IsEmbeddedModuleCandidate(filePath string) bool {
	if !strings.HasSuffix(filePath, ".go") || strings.HasSuffix(filePath, "_test.go") {
		return false
	}
	directory := path.Base(path.Dir(filePath))
	return directory != "." && directory != "/" && path.Base(filePath) == directory+".go"
}

// ImplementationRevision records behaviour changes that keep the signed
// reader version (PHEBS-37). Revision 1 is PHEBS-39: a file that declares one
// identity twice with different attributes becomes one structured gap instead
// of refusing the repository's whole run, so a refusal recorded at an
// unchanged head is re-extracted once. Revision 2 is PHEBS-52: an implicit or
// out-of-range identifier in a function's parameters or throws clause gaps
// that one operation instead of the whole file, so a file gapped for it by
// revision 1 is re-extracted once.
func (thriftDecl) ImplementationRevision() uint32 { return 2 }

type serviceDetail struct {
	Schema  string `json:"schema"`
	Name    string `json:"name"`
	Extends string `json:"extends,omitempty"`
}

type messageDetail struct {
	Schema    string `json:"schema"`
	Name      string `json:"name"`
	Kind      string `json:"kind"` // struct | union | exception
	Synthetic bool   `json:"synthetic,omitempty"`
}

type includeContextDetail struct {
	Count     int      `json:"count"`
	Digest    string   `json:"digest"`
	Paths     []string `json:"paths,omitempty"`
	Truncated bool     `json:"truncated"`
}

type typeReferenceDetail struct {
	Raw         string                `json:"raw"`
	Kind        string                `json:"kind,omitempty"`
	Resolution  string                `json:"resolution"`
	Declaration string                `json:"declaration,omitempty"`
	Reason      string                `json:"reason,omitempty"`
	Imports     *includeContextDetail `json:"imports,omitempty"`
}

type operationDetail struct {
	Schema   string              `json:"schema"`
	Request  typeReferenceDetail `json:"request"`
	Response typeReferenceDetail `json:"response"`
	OneWay   bool                `json:"oneway"`
}

type mapShapeDetail struct {
	Key   typeReferenceDetail `json:"key"`
	Value typeReferenceDetail `json:"value"`
}

// fieldDetail reuses the shared "cardinality" detail key to carry Thrift
// requiredness (required | optional | default) so the catalog's generic
// field projection renders without a parallel schema.
type fieldDetail struct {
	Schema      string               `json:"schema"`
	Name        string               `json:"name"`
	Type        *typeReferenceDetail `json:"type,omitempty"`
	Cardinality string               `json:"cardinality"`
	Map         *mapShapeDetail      `json:"map,omitempty"`
}

type gapDetail struct {
	Schema string `json:"schema"`
	Reason string `json:"reason"`
	// Scope is "operation" for a PHEBS-52 operation gap; a file gap omits it.
	Scope string `json:"scope,omitempty"`
}

// lineageID is explicitly provisional and file-scoped, byte-identical to the
// protodecl and grpcgo recipes so all provisional lineages share semantics.
func lineageID(repo, thriftPath string) string {
	h := sha256.Sum256([]byte(repo + "\x00" + thriftPath))
	return "provisional_repo_path_v1_" + hex.EncodeToString(h[:])
}

// roleFor is the T11.1 classifier reduced to source paths, matching protodecl.
func roleFor(relPath string) string {
	segments := strings.Split(path.Clean(relPath), "/")
	for _, segment := range segments {
		if segment == "vendor" {
			return "vendor"
		}
	}
	for _, segment := range segments {
		if segment == "tests" || segment == "testdata" {
			return "test"
		}
	}
	return "production"
}

func detailJSON(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("marshal fact detail: %w", err)
	}
	return string(encoded), nil
}

func (thriftDecl) Extract(ctx context.Context, corpus sdk.Corpus, emit sdk.Emit) (sdk.Coverage, error) {
	coverage := sdk.Coverage{Protocols: []string{
		"lineage-provisional-repo-path-v1", "thrift",
	}}
	var committed []string
	var modules []string
	err := corpus.WalkFiles(ctx, func(relPath string) error {
		if IsEmbeddedModuleCandidate(relPath) {
			modules = append(modules, relPath)
			return nil
		}
		if !strings.HasSuffix(relPath, ".thrift") {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		committed = append(committed, relPath)
		blob, err := corpus.Read(ctx, relPath)
		if err != nil {
			return fmt.Errorf("%s: read: %w", relPath, err)
		}
		unresolved, err := fileFacts(ctx, corpus, relPath, blob, nil, emit)
		if err != nil {
			return fmt.Errorf("%s: %w", relPath, err)
		}
		coverage.UnresolvedCount += unresolved
		return nil
	})
	if err == nil {
		// PHEBS-47: embedded IDL is a declaration source only after every
		// committed .thrift is known, because a committed file governs.
		sort.Strings(modules)
		for _, relPath := range modules {
			unresolved, embeddedErr := embeddedFacts(ctx, corpus, relPath, committed, emit)
			if embeddedErr != nil {
				err = fmt.Errorf("%s: %w", relPath, embeddedErr)
				break
			}
			coverage.UnresolvedCount += unresolved
		}
	}
	if err != nil {
		// Candidate read/parse failures fail the whole staged run. Returning
		// successful partial coverage would replace known evidence with a
		// subset.
		return sdk.Coverage{}, err
	}
	return coverage, nil
}

// declaredType is one same-file type declaration usable for resolution.
// Enums and typedefs are indexed for resolution but never emitted as
// declarations, matching protodecl's enum posture.
type declaredType struct {
	kind    string // message | enum | typedef
	typedef ast.Type
	count   int
}

// fileState carries the per-file context every emission needs.
type fileState struct {
	relPath  string
	blob     sdk.Blob
	scope    string
	lineage  string
	role     string
	includes includeContextDetail
	types    map[string]*declaredType
	lines    []int // byte offset of each line start
	emit     sdk.Emit
	// operationGaps holds the functions withheld for an inadmissible
	// parameter or throws identifier (PHEBS-52).
	operationGaps map[*ast.Function]*fieldIDGap
}

// fileFacts extracts one .thrift blob. The returned count is the number of
// tier-unresolved facts emitted (file-level gaps), which the worker
// reconciles against the coverage manifest.
func fileFacts(ctx context.Context, corpus sdk.Corpus, relPath string, blob sdk.Blob, source *embeddedSource, emit sdk.Emit) (int, error) {
	scopePath := relPath
	if source != nil {
		// Embedded IDL: blob carries the decoded IDL text under the Go file's
		// digest; facts are remapped onto the Go file's bytes as they leave.
		scopePath = source.filePath
		emit = source.remap(emit)
	}
	if err := validateThriftComplexity(ctx, blob.Content); err != nil {
		return 0, err
	}
	program, err := idl.Parse([]byte(blob.Content))
	if err != nil {
		// T49.2: a file thriftrw cannot parse (for example a reserved word
		// used as an identifier, or a namespace annotation, both valid Apache
		// Thrift) becomes one named file gap rather than failing the whole
		// repository's run, so the rest of its evidence still publishes.
		return emitParseGap(corpus, relPath, blob, emit)
	}
	if program == nil {
		return 0, errors.New("parse returned no program")
	}

	state := &fileState{
		relPath: relPath,
		blob:    blob,
		scope:   scopeFor(program, scopePath),
		lineage: lineageID(corpus.RepoName(), relPath),
		role:    roleFor(relPath),
		lines:   lineStarts(blob.Content),
		emit:    emit,
	}
	state.includes = collectIncludeContext(program)
	if err := buildTypeIndex(program, state); err != nil {
		return 0, err
	}

	// A struct, union or exception field with an inadmissible identifier
	// makes a type other declarations may reference unstatable without
	// fabricating identity, so the whole file becomes a single structured gap
	// (D2). One in a function's parameters or throws clause only touches that
	// function's synthetic argument and result structs, which nothing else
	// references, so since PHEBS-52 that operation alone is withheld.
	if gap := findFieldIDGap(program); gap != nil {
		if err := emitFileGap(state, gap.reason, gap.line, gap.column); err != nil {
			return 0, err
		}
		return 1, nil
	}
	state.operationGaps = findOperationFieldIDGaps(program)

	// Declarations are held until the whole file is known (PHEBS-39). Two
	// declarations with one identity but different attributes cannot both be
	// stated, and the evidence store would refuse the repository's whole run.
	// The reference compiler rejects such a file, so it is outside the claim
	// and becomes one structured gap like an inadmissible field ID.
	var pending []sdk.Fact
	state.emit = func(fact sdk.Fact) error {
		pending = append(pending, fact)
		return nil
	}
	for _, definition := range program.Definitions {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		switch node := definition.(type) {
		case *ast.Service:
			if err := emitService(state, node); err != nil {
				return 0, err
			}
		case *ast.Struct:
			if err := emitStructMessage(state, node); err != nil {
				return 0, err
			}
		}
	}
	state.emit = emit
	if gap := findDeclarationConflict(state, pending); gap != nil {
		if err := emitFileGap(state, gap.reason, gap.line, gap.column); err != nil {
			return 0, err
		}
		return 1, nil
	}
	// Operation gaps are distinct unresolved assertions unless one file
	// repeats an identical function, which the store merges into one.
	unresolved := make(map[string]struct{})
	for _, fact := range pending {
		if fact.Assertion.Tier == "unresolved" {
			unresolved[fact.Assertion.Object] = struct{}{}
		}
		if err := emit(fact); err != nil {
			return 0, err
		}
	}
	return len(unresolved), nil
}

// findDeclarationConflict returns the first declaration whose identity
// (predicate and object within this file) was already declared with different
// attributes. Identical repeats are kept, as before: the store merges their
// evidence. The gap names the first conflict in emission order:
// duplicate_field_id when it is a field, otherwise conflicting_declaration
// (a type, service or function declared twice differently).
func findDeclarationConflict(state *fileState, facts []sdk.Fact) *fieldIDGap {
	seen := make(map[string]string, len(facts))
	for _, fact := range facts {
		predicate := fact.Assertion.Predicate
		if predicate == "THRIFT_EXTRACTION_GAP" {
			// An operation gap stands in for the operation it withholds, so a
			// function declared twice conflicts whether or not either is gapped.
			predicate = "DECLARES_OPERATION"
		}
		key := predicate + "\x00" + fact.Assertion.Object
		attributes := fact.Assertion.Tier + "\x00" + fact.Assertion.CodeRole + "\x00" +
			fact.Assertion.Detail
		previous, ok := seen[key]
		if !ok {
			seen[key] = attributes
			continue
		}
		if previous == attributes {
			continue
		}
		reason := "conflicting_declaration"
		if fact.Assertion.Predicate == "DECLARES_FIELD" {
			reason = "duplicate_field_id"
		}
		return &fieldIDGap{
			reason: reason,
			line:   fact.StartLine,
			column: fact.Atom.StartByte - state.lines[fact.StartLine-1] + 1,
		}
	}
	return nil
}

// scopeFor is decision D1: the last dot-segment of `namespace go` when
// present, then `namespace *`, otherwise the file basename. Thrift defines the
// wildcard namespace as applying to every target language, so treating it as
// absent would give declarations a different scope from generated Go.
func scopeFor(program *ast.Program, relPath string) string {
	wildcard := ""
	for _, header := range program.Headers {
		namespace, ok := header.(*ast.Namespace)
		if !ok || namespace.Name == "" {
			continue
		}
		switch namespace.Scope {
		case "go":
			return lastNamespaceSegment(namespace.Name)
		case "*":
			if wildcard == "" {
				wildcard = namespace.Name
			}
		}
	}
	if wildcard != "" {
		return lastNamespaceSegment(wildcard)
	}
	base := path.Base(relPath)
	return strings.TrimSuffix(base, ".thrift")
}

func lastNamespaceSegment(namespace string) string {
	segments := strings.Split(namespace, ".")
	return segments[len(segments)-1]
}

func collectIncludeContext(program *ast.Program) includeContextDetail {
	var includes []string
	for _, header := range program.Headers {
		if include, ok := header.(*ast.Include); ok {
			includes = append(includes, include.Path)
		}
	}
	sort.Strings(includes)
	hash := sha256.New()
	for _, includePath := range includes {
		_, _ = fmt.Fprintf(hash, "%d:", len(includePath))
		_, _ = hash.Write([]byte(includePath))
	}
	context := includeContextDetail{
		Count:  len(includes),
		Digest: "sha256:" + hex.EncodeToString(hash.Sum(nil)),
	}
	totalBytes := 0
	for _, includePath := range includes {
		if len(context.Paths) >= maxIncludeContextPaths ||
			totalBytes+len(includePath) > maxIncludeContextBytes {
			context.Truncated = true
			break
		}
		context.Paths = append(context.Paths, includePath)
		totalBytes += len(includePath)
	}
	return context
}

func buildTypeIndex(program *ast.Program, state *fileState) error {
	state.types = map[string]*declaredType{}
	add := func(name, kind string, typedef ast.Type) error {
		if name == "" {
			return fmt.Errorf("%s declaration is missing name", kind)
		}
		if existing, ok := state.types[name]; ok {
			existing.count++
			return nil
		}
		state.types[name] = &declaredType{kind: kind, typedef: typedef, count: 1}
		return nil
	}
	for _, definition := range program.Definitions {
		var err error
		switch node := definition.(type) {
		case *ast.Struct:
			err = add(node.Name, "message", nil)
		case *ast.Enum:
			err = add(node.Name, "enum", nil)
		case *ast.Typedef:
			err = add(node.Name, "typedef", node.Type)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

type fieldIDGap struct {
	reason string
	line   int
	column int
}

// checkFieldIDs returns the first field whose identifier the pack refuses to
// model: an implicit ID (Thrift assigns negative wire IDs; emitting a guess
// would fabricate identity) or an out-of-range explicit ID.
func checkFieldIDs(fields []*ast.Field) *fieldIDGap {
	for _, field := range fields {
		if field.IDUnset {
			return &fieldIDGap{reason: "implicit_field_id", line: field.Line, column: field.Column}
		}
		if field.ID < 1 || field.ID > maxThriftFieldID {
			return &fieldIDGap{reason: "invalid_field_id", line: field.Line, column: field.Column}
		}
	}
	return nil
}

// findFieldIDGap scans the struct, union and exception fields of the file:
// the positions whose inadmissible identifier gaps the whole file.
func findFieldIDGap(program *ast.Program) *fieldIDGap {
	for _, definition := range program.Definitions {
		if node, ok := definition.(*ast.Struct); ok {
			if gap := checkFieldIDs(node.Fields); gap != nil {
				return gap
			}
		}
	}
	return nil
}

// findOperationFieldIDGaps scans every function's parameters, then its throws
// clause, and returns the first inadmissible identifier of each function that
// has one (PHEBS-52).
func findOperationFieldIDGaps(program *ast.Program) map[*ast.Function]*fieldIDGap {
	var gaps map[*ast.Function]*fieldIDGap
	for _, definition := range program.Definitions {
		service, ok := definition.(*ast.Service)
		if !ok {
			continue
		}
		for _, function := range service.Functions {
			gap := checkFieldIDs(function.Parameters)
			if gap == nil {
				gap = checkFieldIDs(function.Exceptions)
			}
			if gap == nil {
				continue
			}
			if gaps == nil {
				gaps = make(map[*ast.Function]*fieldIDGap)
			}
			gaps[function] = gap
		}
	}
	return gaps
}

// span converts a 1-based thriftrw position into the byte span from the node
// start to the end of its source line. thriftrw records no end positions or
// raw text, so the declaration-start line is the exact, verifiable locator
// this pack cites (multi-line declarations cite their first line).
func (s *fileState) span(line, column int) (startByte, endByte, startLine int, err error) {
	if line < 1 || line > len(s.lines) || column < 1 {
		return 0, 0, 0, fmt.Errorf("invalid parser position %d:%d", line, column)
	}
	lineStart := s.lines[line-1]
	lineEnd := len(s.blob.Content)
	if line < len(s.lines) {
		lineEnd = s.lines[line] - 1 // exclude the newline itself
	}
	startByte = lineStart + column - 1
	if startByte >= lineEnd {
		return 0, 0, 0, fmt.Errorf("parser position %d:%d beyond line end", line, column)
	}
	return startByte, lineEnd, line, nil
}

func (s *fileState) emitFact(predicate, object, rule, detail string, line, column int) error {
	startByte, endByte, startLine, err := s.span(line, column)
	if err != nil {
		return fmt.Errorf("span for %s: %w", object, err)
	}
	tier, lineage := "exact", s.lineage
	if predicate == "THRIFT_EXTRACTION_GAP" {
		tier, lineage = "unresolved", ""
	}
	return s.emit(sdk.Fact{
		Atom: sdk.AtomInput{
			SchemaVersion: schemaVersion, BlobDigest: s.blob.Digest,
			StartByte: startByte, EndByte: endByte, RuleID: rule,
			AdapterConfigDigest: adapterConfigDigest,
			// Lineage is placement-derived and must not enter content
			// identity: identical vendored blobs share atoms across repos.
			FactFingerprint: predicate + "|" + object,
		},
		Path: s.relPath, StartLine: startLine, EndLine: startLine,
		Assertion: sdk.AssertionInput{
			Predicate: predicate, Subject: s.relPath, Object: object,
			Lineage: lineage, Tier: tier, CodeRole: s.role, Detail: detail,
		},
	})
}

func emitFileGap(state *fileState, reason string, line, column int) error {
	detail, err := detailJSON(gapDetail{Schema: "thrift-gap-detail-v1", Reason: reason})
	if err != nil {
		return err
	}
	return state.emitFact("THRIFT_EXTRACTION_GAP", reason, "thrift-file-gap-v1", detail, line, column)
}

// emitOperationGap records one function withheld for an inadmissible
// parameter or throws identifier (PHEBS-52): one tier-unresolved assertion
// whose object is the operation identity DECLARES_OPERATION would have used,
// cited at the offending field, and none of the function's declarations.
func emitOperationGap(state *fileState, service *ast.Service, function *ast.Function, gap *fieldIDGap) error {
	detail, err := detailJSON(gapDetail{
		Schema: "thrift-gap-detail-v1", Reason: gap.reason, Scope: "operation",
	})
	if err != nil {
		return err
	}
	return state.emitFact(
		"THRIFT_EXTRACTION_GAP", state.scope+"."+service.Name+"/"+function.Name,
		"thrift-operation-gap-v1", detail, gap.line, gap.column,
	)
}

// emitParseGap records an unparseable file as a single parse_error gap, cited
// at its first non-blank line. No declaration of the file is emitted.
func emitParseGap(corpus sdk.Corpus, relPath string, blob sdk.Blob, emit sdk.Emit) (int, error) {
	state := &fileState{
		relPath: relPath, blob: blob, role: roleFor(relPath),
		lines: lineStarts(blob.Content), emit: emit,
	}
	for index, start := range state.lines {
		end := len(blob.Content)
		if index+1 < len(state.lines) {
			end = state.lines[index+1] - 1
		}
		if line := blob.Content[start:end]; strings.TrimSpace(line) != "" {
			column := len(line) - len(strings.TrimLeft(line, " \t\r")) + 1
			if err := emitFileGap(state, "parse_error", index+1, column); err != nil {
				return 0, err
			}
			return 1, nil
		}
	}
	return 0, errors.New("parse failed on a blank file")
}

func emitService(state *fileState, service *ast.Service) error {
	if service.Name == "" {
		return errors.New("service is missing name")
	}
	serviceObject := state.scope + "." + service.Name
	detail := serviceDetail{Schema: "thrift-service-detail-v1", Name: service.Name}
	if service.Parent != nil {
		detail.Extends = service.Parent.Name
	}
	encoded, err := detailJSON(detail)
	if err != nil {
		return err
	}
	if err := state.emitFact(
		"DECLARES_SERVICE", serviceObject, "thrift-service-v1", encoded,
		service.Line, service.Column,
	); err != nil {
		return err
	}
	for _, function := range service.Functions {
		if gap := state.operationGaps[function]; gap != nil {
			if err := emitOperationGap(state, service, function, gap); err != nil {
				return err
			}
			continue
		}
		if err := emitOperation(state, service, function); err != nil {
			return err
		}
	}
	return nil
}

func emitOperation(state *fileState, service *ast.Service, function *ast.Function) error {
	if function.Name == "" {
		return fmt.Errorf("service %s function is missing name", service.Name)
	}
	argsName := service.Name + "." + function.Name + "_args"
	request := typeReferenceDetail{
		Raw: argsName, Kind: "message", Resolution: "same_file",
		Declaration: state.scope + "." + argsName,
	}
	if err := emitSyntheticMessage(
		state, request.Declaration, function.Name+"_args", function,
	); err != nil {
		return err
	}
	for _, parameter := range function.Parameters {
		if err := emitField(state, request.Declaration, parameter); err != nil {
			return err
		}
	}

	response := typeReferenceDetail{Raw: "void", Kind: "scalar", Resolution: "intrinsic"}
	if !function.OneWay {
		resultName := service.Name + "." + function.Name + "_result"
		response = typeReferenceDetail{
			Raw: resultName, Kind: "message", Resolution: "same_file",
			Declaration: state.scope + "." + resultName,
		}
		if err := emitSyntheticMessage(
			state, response.Declaration, function.Name+"_result", function,
		); err != nil {
			return err
		}
		if function.ReturnType != nil {
			success := fieldDetail{
				Schema: "thrift-field-detail-v1", Name: "success", Cardinality: "default",
			}
			resolveInto(state, &success, function.ReturnType)
			encoded, err := detailJSON(success)
			if err != nil {
				return err
			}
			if err := state.emitFact(
				"DECLARES_FIELD", response.Declaration+"#0", "thrift-field-v1",
				encoded, function.Line, function.Column,
			); err != nil {
				return err
			}
		}
		for _, exception := range function.Exceptions {
			if err := emitField(state, response.Declaration, exception); err != nil {
				return err
			}
		}
	}

	operation := operationDetail{
		Schema: "thrift-operation-detail-v1", Request: request,
		Response: response, OneWay: function.OneWay,
	}
	encoded, err := detailJSON(operation)
	if err != nil {
		return err
	}
	return state.emitFact(
		"DECLARES_OPERATION",
		state.scope+"."+service.Name+"/"+function.Name,
		"thrift-rpc-v1", encoded, function.Line, function.Column,
	)
}

// emitSyntheticMessage declares the wire-implicit argument or result struct
// of one function, spanned to the declaring function line.
func emitSyntheticMessage(state *fileState, object, shortName string, function *ast.Function) error {
	encoded, err := detailJSON(messageDetail{
		Schema: "thrift-message-detail-v1", Name: shortName,
		Kind: "struct", Synthetic: true,
	})
	if err != nil {
		return err
	}
	return state.emitFact(
		"DECLARES_MESSAGE", object, "thrift-message-v1", encoded,
		function.Line, function.Column,
	)
}

func emitStructMessage(state *fileState, node *ast.Struct) error {
	kind := "struct"
	switch node.Type {
	case ast.UnionType:
		kind = "union"
	case ast.ExceptionType:
		kind = "exception"
	}
	object := state.scope + "." + node.Name
	encoded, err := detailJSON(messageDetail{
		Schema: "thrift-message-detail-v1", Name: node.Name, Kind: kind,
	})
	if err != nil {
		return err
	}
	if err := state.emitFact(
		"DECLARES_MESSAGE", object, "thrift-message-v1", encoded,
		node.Line, node.Column,
	); err != nil {
		return err
	}
	for _, field := range node.Fields {
		if err := emitMember(state, object, field, node.Type == ast.UnionType); err != nil {
			return err
		}
	}
	return nil
}

func emitField(state *fileState, messageObject string, field *ast.Field) error {
	return emitMember(state, messageObject, field, false)
}

// emitMember declares one field. Union members are implicitly optional in
// Thrift (the reference compiler reports them so), so an unspecified union
// member is optional, never default (T49.2).
func emitMember(state *fileState, messageObject string, field *ast.Field, union bool) error {
	if field.Name == "" {
		return fmt.Errorf("field %d in %s is missing name", field.ID, messageObject)
	}
	cardinality := requirednessLabel(field.Requiredness)
	if union && field.Requiredness == ast.Unspecified {
		cardinality = "optional"
	}
	detail := fieldDetail{
		Schema: "thrift-field-detail-v1", Name: field.Name,
		Cardinality: cardinality,
	}
	resolveInto(state, &detail, field.Type)
	encoded, err := detailJSON(detail)
	if err != nil {
		return err
	}
	return state.emitFact(
		"DECLARES_FIELD",
		fmt.Sprintf("%s#%d", messageObject, field.ID),
		"thrift-field-v1", encoded, field.Line, field.Column,
	)
}

func requirednessLabel(requiredness ast.Requiredness) string {
	switch requiredness {
	case ast.Required:
		return "required"
	case ast.Optional:
		return "optional"
	default:
		return "default"
	}
}

// resolveInto fills the field detail's Type or Map from an AST type. Maps use
// the shared map shape; list/set references resolve their element type while
// Raw preserves the container form as written.
func resolveInto(state *fileState, detail *fieldDetail, fieldType ast.Type) {
	if mapType, ok := topLevelMap(state, fieldType); ok {
		detail.Map = &mapShapeDetail{
			Key:   resolveType(state, mapType.KeyType, 0),
			Value: resolveType(state, mapType.ValueType, 0),
		}
		return
	}
	reference := resolveType(state, fieldType, 0)
	detail.Type = &reference
}

// typedefTarget follows unique same-file typedefs within the D8 chase bound
// and returns the type they denote, or the input when it is not such a typedef.
func typedefTarget(state *fileState, fieldType ast.Type) ast.Type {
	for depth := 0; depth <= maxTypedefChase; depth++ {
		reference, ok := fieldType.(ast.TypeReference)
		if !ok {
			return fieldType
		}
		declared, ok := state.types[reference.Name]
		if !ok || declared.count > 1 || declared.kind != "typedef" {
			return fieldType
		}
		fieldType = declared.typedef
	}
	return fieldType
}

// topLevelMap reports the map a field's type denotes, following unique
// same-file typedefs within the D8 chase bound. A typedef of a map at field
// level is a top-level map, not a nested container (T49.2 round 2).
func topLevelMap(state *fileState, fieldType ast.Type) (ast.MapType, bool) {
	mapType, ok := typedefTarget(state, fieldType).(ast.MapType)
	return mapType, ok
}

// resolveType is decision D8: same-file resolution only. Base types are
// intrinsic; unqualified names bind same-file structs/unions/exceptions and
// enums, chasing same-file typedefs to a bounded depth; include-qualified
// names stay unresolved with the include context attached; containers
// resolve their element type with the container form preserved in Raw.
func resolveType(state *fileState, fieldType ast.Type, typedefDepth int) typeReferenceDetail {
	switch node := fieldType.(type) {
	case ast.BaseType:
		return typeReferenceDetail{Raw: node.String(), Kind: "scalar", Resolution: "intrinsic"}
	case ast.ListType:
		return containerReference(state, "list", node.ValueType, typedefDepth)
	case ast.SetType:
		return containerReference(state, "set", node.ValueType, typedefDepth)
	case ast.MapType:
		// Reached only for nested containers (map<k, list<...>> handles its
		// own elements; a map directly under a container abstains).
		return typeReferenceDetail{
			Raw: node.String(), Kind: "container", Resolution: "unresolved",
			Reason: "NESTED_CONTAINER_SHAPE",
		}
	case ast.TypeReference:
		return referenceByName(state, node.Name, typedefDepth)
	}
	return typeReferenceDetail{
		Raw: fmt.Sprintf("%v", fieldType), Resolution: "unresolved",
		Reason: "UNSUPPORTED_TYPE_FORM",
	}
}

func containerReference(state *fileState, form string, element ast.Type, typedefDepth int) typeReferenceDetail {
	// A same-file typedef of a container is still a container: list<Alias>
	// with typedef list<i64> Alias is list<list<i64>> and abstains (T49.2
	// round 3 found it resolved through to the inner element).
	switch typedefTarget(state, element).(type) {
	case ast.ListType, ast.SetType, ast.MapType:
		// Single-level unwrap only; deeper nesting abstains (known ceiling,
		// D8). The raw form still records what was written.
		return typeReferenceDetail{
			Raw: form + "<" + element.String() + ">", Kind: "container",
			Resolution: "unresolved", Reason: "NESTED_CONTAINER_SHAPE",
		}
	}
	reference := resolveType(state, element, typedefDepth)
	reference.Raw = form + "<" + reference.Raw + ">"
	return reference
}

func referenceByName(state *fileState, name string, typedefDepth int) typeReferenceDetail {
	reference := typeReferenceDetail{Raw: name}
	if strings.Contains(name, ".") {
		reference.Resolution = "unresolved"
		reference.Reason = "IMPORT_LINKING_UNAVAILABLE"
		includes := state.includes
		reference.Imports = &includes
		return reference
	}
	declared, ok := state.types[name]
	if !ok {
		reference.Resolution = "unresolved"
		reference.Reason = "DECLARATION_NOT_FOUND"
		return reference
	}
	if declared.count > 1 {
		reference.Resolution = "unresolved"
		reference.Reason = "AMBIGUOUS_SAME_FILE_DECLARATION"
		return reference
	}
	if declared.kind == "typedef" {
		if typedefDepth >= maxTypedefChase {
			reference.Resolution = "unresolved"
			reference.Reason = "TYPEDEF_CHAIN_LIMIT"
			return reference
		}
		resolved := resolveType(state, declared.typedef, typedefDepth+1)
		resolved.Raw = name
		return resolved
	}
	reference.Kind = declared.kind
	reference.Resolution = "same_file"
	reference.Declaration = state.scope + "." + name
	return reference
}

// validateThriftComplexity preflights source before the context-free
// idl.Parse call, mirroring protodecl's posture: bounded bytes, bounded token
// count, bounded structural depth, and rejection of unterminated block
// comments and string literals. Thrift adds '#' line comments and
// single-quoted strings to the protobuf lexical shape.
func validateThriftComplexity(ctx context.Context, source string) error {
	return idlpreflight.Validate(ctx, idlpreflight.Thrift, source)
}

func lineStarts(content string) []int {
	starts := []int{0}
	for offset := 0; offset < len(content); offset++ {
		if content[offset] == '\n' {
			starts = append(starts, offset+1)
		}
	}
	return starts
}

// embeddedSource carries one thriftrw module's decoded IDL back to the Go file
// it is embedded in (PHEBS-47).
type embeddedSource struct {
	filePath string // ThriftModule.FilePath, for the scope rule
	goBlob   sdk.Blob
	offsets  []int // decoded IDL byte -> Go file byte
	goLines  []int // Go file line starts
}

// remap rewrites a fact's byte span and line from decoded-IDL coordinates to
// the Go file's own bytes.
func (source *embeddedSource) remap(emit sdk.Emit) sdk.Emit {
	return func(fact sdk.Fact) error {
		if fact.Atom.StartByte < 0 || fact.Atom.EndByte > len(source.offsets)-1 ||
			fact.Atom.StartByte > fact.Atom.EndByte {
			return fmt.Errorf("embedded span %d..%d is outside the IDL", fact.Atom.StartByte, fact.Atom.EndByte)
		}
		start, end := source.offsets[fact.Atom.StartByte], source.offsets[fact.Atom.EndByte]
		line := sort.Search(len(source.goLines), func(index int) bool { return source.goLines[index] > start })
		fact.Atom.BlobDigest = source.goBlob.Digest
		fact.Atom.StartByte, fact.Atom.EndByte = start, end
		fact.StartLine, fact.EndLine = line, line
		return emit(fact)
	}
}

// embeddedFacts declares a thriftrw module's embedded IDL when its SHA-1 is
// valid and no committed .thrift file sits at its FilePath. A non-module file
// is skipped; an unreadable descriptor or a SHA-1 mismatch is one file gap.
func embeddedFacts(ctx context.Context, corpus sdk.Corpus, relPath string, committed []string, emit sdk.Emit) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	blob, err := corpus.Read(ctx, relPath)
	if err != nil {
		return 0, fmt.Errorf("read: %w", err)
	}
	if !thriftrwmodule.IsModuleSource(blob.Content) {
		return 0, nil
	}
	module, ok, parseErr := thriftrwmodule.ParseEmbedded(relPath, blob.Content)
	gap := func(reason string) (int, error) {
		state := &fileState{
			relPath: relPath, blob: blob, role: roleFor(relPath),
			lines: lineStarts(blob.Content), emit: emit,
		}
		if err := emitFileGap(state, reason, 1, 1); err != nil {
			return 0, err
		}
		return 1, nil
	}
	switch {
	case parseErr != nil:
		return gap("embedded_idl_unreadable")
	case !ok:
		return 0, nil
	case !module.DigestValid():
		return gap("embedded_idl_digest_mismatch")
	}
	for _, thriftPath := range committed {
		if thriftPath == module.FilePath || strings.HasSuffix(thriftPath, "/"+module.FilePath) {
			return 0, nil // the committed IDL governs
		}
	}
	source := &embeddedSource{
		filePath: module.FilePath, goBlob: blob,
		offsets: module.Offsets, goLines: lineStarts(blob.Content),
	}
	idlBlob := sdk.Blob{Content: module.Raw, Digest: blob.Digest}
	return fileFacts(ctx, corpus, relPath, idlBlob, source, emit)
}
