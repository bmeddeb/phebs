package protodecl

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/bmeddeb/phebs/internal/extract/sdk"
	"github.com/bmeddeb/phebs/internal/protogodescriptor"
)

// PHEBS-50: a protoc-gen-go descriptor embedded in a *.pb.go is a declaration
// source when no committed .proto at its name S (or ending in /S) parses,
// unlinked, to an equivalent descriptor: when the .proto is not committed, or
// when every committed copy disagrees (stale generated code). The facts use
// the file-scoped provisional lineage of the *.pb.go itself (the PHEBS-47
// precedent), cite the descriptor literal's bytes, and use the same
// predicates, objects and detail schemas as a committed .proto, under
// descriptor-specific rule identifiers.

const (
	descriptorServiceRule   = "proto-descriptor-service-v1"
	descriptorOperationRule = "proto-descriptor-rpc-v1"
	descriptorMessageRule   = "proto-descriptor-message-v1"
	descriptorFieldRule     = "proto-descriptor-field-v1"
	descriptorExtensionRule = "proto-descriptor-extension-v1"

	gapDescriptorUnreadable = "embedded_descriptor_unreadable"
)

// IsEmbeddedDescriptorCandidate pre-filters protoc-gen-go output by name.
// protoc-gen-go-grpc's *_grpc.pb.go never embeds a descriptor; the literal
// itself decides for every other *.pb.go.
func IsEmbeddedDescriptorCandidate(filePath string) bool {
	return strings.HasSuffix(filePath, ".pb.go") && !strings.HasSuffix(filePath, "_grpc.pb.go")
}

// committedProtos parses committed .proto files on demand for the governance
// check; a file that does not parse governs (the generated copy is then not
// declared, and the resolver abstains on it as before).
type committedProtos struct {
	paths  []string
	parsed map[string]*descriptorpb.FileDescriptorProto
	failed map[string]bool
	// read records that a governance check read a committed file, which
	// moves the corpus's current read away from the generated file.
	read bool
}

func (committed *committedProtos) governs(
	ctx context.Context, corpus sdk.Corpus, generated *descriptorpb.FileDescriptorProto,
) (bool, error) {
	for _, protoPath := range committed.paths {
		if !protogodescriptor.Names(protoPath, generated.GetName()) {
			continue
		}
		if committed.failed[protoPath] {
			return true, nil
		}
		declared, ok := committed.parsed[protoPath]
		if !ok {
			blob, err := corpus.Read(ctx, protoPath)
			if err != nil {
				return false, fmt.Errorf("%s: read: %w", protoPath, err)
			}
			committed.read = true
			declared, err = protogodescriptor.ParseDeclared(ctx, protoPath, blob.Content)
			if err != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return false, ctxErr
				}
				committed.failed[protoPath] = true
				return true, nil
			}
			committed.parsed[protoPath] = declared
		}
		if protogodescriptor.Equivalent(generated, declared) {
			return true, nil
		}
	}
	return false, nil
}

// descriptorFacts declares the ungoverned descriptors one *.pb.go embeds. It
// returns the number of unresolved (gap) facts emitted.
func descriptorFacts(
	ctx context.Context,
	corpus sdk.Corpus,
	relPath string,
	committed *committedProtos,
	emit sdk.Emit,
) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	blob, err := corpus.Read(ctx, relPath)
	if err != nil {
		return 0, fmt.Errorf("read: %w", err)
	}
	content := []byte(blob.Content)
	if !protogodescriptor.MayEmbed(content) {
		return 0, nil
	}
	role := roleFor(relPath)
	_, embedded, decodeErr := protogodescriptor.Decode(relPath, content)
	if decodeErr != nil {
		end := strings.IndexByte(blob.Content, '\n')
		if end <= 0 {
			end = len(blob.Content)
		}
		return 1, emitDescriptorGap(relPath, blob, role, gapDescriptorUnreadable, 0, end, 1, 1, emit)
	}
	builder := &descriptorFactBuilder{
		relPath: relPath, blob: blob, role: role,
		lineage: lineageID(corpus.RepoName(), relPath),
	}
	// The run sink accepts a fact only for the file read last. A governance
	// check may read a committed .proto in between, so the generated file is
	// read again (same bytes, or the run fails) before anything is emitted.
	committed.read = false
	emitCurrent := func(fact sdk.Fact) error {
		if committed.read {
			again, err := corpus.Read(ctx, relPath)
			if err != nil {
				return fmt.Errorf("read: %w", err)
			}
			if again.Digest != blob.Digest {
				return errors.New("generated file changed during extraction")
			}
			committed.read = false
		}
		return emit(fact)
	}
	for _, entry := range embedded {
		governed, err := committed.governs(ctx, corpus, entry.Descriptor)
		if err != nil {
			return 0, err
		}
		if governed {
			continue
		}
		builder.entry = entry
		if err := builder.file(entry.Descriptor); err != nil {
			// A decoded descriptor phebs cannot state (an extension group, or
			// an inconsistent index) is one file gap, never a run refusal.
			reason := gapDescriptorUnreadable
			if errors.Is(err, errDescriptorExtensionGroup) {
				reason = gapExtensionGroup
			}
			return 1, emitDescriptorGap(relPath, blob, role, reason,
				entry.StartByte, entry.EndByte, entry.StartLine, entry.EndLine, emitCurrent)
		}
	}
	if reason, at, conflict := findDeclarationConflict(builder.pending); conflict {
		return 1, emitDescriptorGap(relPath, blob, role, reason,
			at.Atom.StartByte, at.Atom.EndByte, at.StartLine, at.EndLine, emitCurrent)
	}
	for _, fact := range builder.pending {
		if err := emitCurrent(fact); err != nil {
			return 0, err
		}
	}
	return 0, nil
}

func emitDescriptorGap(
	relPath string, blob sdk.Blob, role, reason string,
	startByte, endByte, startLine, endLine int,
	emit sdk.Emit,
) error {
	detail, err := detailJSON(gapDetail{Schema: gapSchema, Reason: reason})
	if err != nil {
		return err
	}
	return emit(sdk.Fact{
		Atom: sdk.AtomInput{
			SchemaVersion: schemaVersion, BlobDigest: blob.Digest,
			StartByte: startByte, EndByte: endByte, RuleID: gapRule,
			AdapterConfigDigest: adapterConfigDigest,
			FactFingerprint:     gapPredicate + "|" + reason,
		},
		Path: relPath, StartLine: startLine, EndLine: endLine,
		Assertion: sdk.AssertionInput{
			Predicate: gapPredicate, Subject: relPath, Object: reason,
			Tier: "unresolved", CodeRole: role, Detail: detail,
		},
	})
}

// errDescriptorExtensionGroup mirrors extensionGroupGap: an extension
// group's synthetic message and extendee position stay outside the claim.
var errDescriptorExtensionGroup = errors.New("extension group in embedded descriptor")

type descriptorFactBuilder struct {
	relPath, role, lineage string
	blob                   sdk.Blob
	entry                  protogodescriptor.Embedded
	pending                []sdk.Fact

	// Per descriptor.
	syntax  string
	local   map[string]declarationKind
	entries map[string]*descriptorpb.DescriptorProto
	imports importContextDetail
}

func (builder *descriptorFactBuilder) add(predicate, object, rule string, detail any) error {
	encoded, err := detailJSON(detail)
	if err != nil {
		return err
	}
	builder.pending = append(builder.pending, sdk.Fact{
		Atom: sdk.AtomInput{
			SchemaVersion: schemaVersion, BlobDigest: builder.blob.Digest,
			StartByte: builder.entry.StartByte, EndByte: builder.entry.EndByte, RuleID: rule,
			AdapterConfigDigest: adapterConfigDigest,
			FactFingerprint:     predicate + "|" + object,
		},
		Path: builder.relPath, StartLine: builder.entry.StartLine, EndLine: builder.entry.EndLine,
		Assertion: sdk.AssertionInput{
			Predicate: predicate, Subject: builder.relPath, Object: object,
			Lineage: builder.lineage, Tier: "exact", CodeRole: builder.role, Detail: encoded,
		},
	})
	return nil
}

func (builder *descriptorFactBuilder) file(file *descriptorpb.FileDescriptorProto) error {
	pkg := file.GetPackage()
	builder.syntax = file.GetSyntax()
	builder.imports = importContext(file.GetDependency())
	builder.local = make(map[string]declarationKind)
	builder.entries = make(map[string]*descriptorpb.DescriptorProto)
	var index func(scope string, messages []*descriptorpb.DescriptorProto, enums []*descriptorpb.EnumDescriptorProto)
	index = func(scope string, messages []*descriptorpb.DescriptorProto, enums []*descriptorpb.EnumDescriptorProto) {
		for _, enum := range enums {
			builder.local[joinFullName(scope, enum.GetName())] = declarationEnum
		}
		for _, message := range messages {
			fullName := joinFullName(scope, message.GetName())
			if message.GetOptions().GetMapEntry() {
				// Map entries are synthetic: a .proto never names them.
				builder.entries[fullName] = message
				continue
			}
			builder.local[fullName] = declarationMessage
			index(fullName, message.GetNestedType(), message.GetEnumType())
		}
	}
	index(pkg, file.GetMessageType(), file.GetEnumType())

	for _, service := range file.GetService() {
		serviceName := joinFullName(pkg, service.GetName())
		if err := builder.add("DECLARES_SERVICE", serviceName, descriptorServiceRule,
			declarationDetail{Schema: "proto-service-detail-v1", Name: service.GetName()}); err != nil {
			return err
		}
		for _, method := range service.GetMethod() {
			if err := builder.add("DECLARES_OPERATION", serviceName+"/"+method.GetName(),
				descriptorOperationRule, operationDetail{
					Schema:          "proto-operation-detail-v1",
					Request:         builder.reference(method.GetInputType(), true),
					Response:        builder.reference(method.GetOutputType(), true),
					ClientStreaming: method.GetClientStreaming(),
					ServerStreaming: method.GetServerStreaming(),
				}); err != nil {
				return err
			}
		}
	}
	for _, message := range file.GetMessageType() {
		if err := builder.message(pkg, message); err != nil {
			return err
		}
	}
	return builder.extensions(pkg, file.GetExtension())
}

func (builder *descriptorFactBuilder) message(scope string, message *descriptorpb.DescriptorProto) error {
	if message.GetOptions().GetMapEntry() {
		return nil
	}
	fullName := joinFullName(scope, message.GetName())
	if err := builder.add("DECLARES_MESSAGE", fullName, descriptorMessageRule,
		declarationDetail{Schema: "proto-message-detail-v1", Name: message.GetName()}); err != nil {
		return err
	}
	for _, field := range message.GetField() {
		detail := fieldDetail{Schema: "proto-field-detail-v2", Name: field.GetName()}
		if entry := builder.mapEntry(field); entry != nil {
			detail.Cardinality = "repeated"
			detail.Map = &mapShapeDetail{
				Key:   builder.fieldReference(entry.GetField()[0]),
				Value: builder.fieldReference(entry.GetField()[1]),
			}
		} else {
			reference := builder.fieldReference(field)
			detail.Type = &reference
			detail.Cardinality = builder.cardinality(field)
			if field.OneofIndex != nil && !field.GetProto3Optional() {
				oneof := int(field.GetOneofIndex())
				if oneof < 0 || oneof >= len(message.GetOneofDecl()) {
					return fmt.Errorf("field %s.%s has an invalid oneof index", fullName, field.GetName())
				}
				detail.Oneof = message.GetOneofDecl()[oneof].GetName()
				detail.Cardinality = "singular"
			}
		}
		if err := builder.add("DECLARES_FIELD", fmt.Sprintf("%s#%d", fullName, field.GetNumber()),
			descriptorFieldRule, detail); err != nil {
			return err
		}
	}
	for _, nested := range message.GetNestedType() {
		if err := builder.message(fullName, nested); err != nil {
			return err
		}
	}
	return builder.extensions(fullName, message.GetExtension())
}

func (builder *descriptorFactBuilder) extensions(scope string, fields []*descriptorpb.FieldDescriptorProto) error {
	for _, field := range fields {
		if field.GetType() == descriptorpb.FieldDescriptorProto_TYPE_GROUP {
			return errDescriptorExtensionGroup
		}
		if err := builder.add("DECLARES_EXTENSION",
			fmt.Sprintf("%s#%d", joinFullName(scope, field.GetName()), field.GetNumber()),
			descriptorExtensionRule, extensionDetail{
				Schema:      "proto-extension-detail-v1",
				Name:        field.GetName(),
				Extendee:    builder.reference(field.GetExtendee(), true),
				Type:        builder.fieldReference(field),
				Cardinality: builder.cardinality(field),
			}); err != nil {
			return err
		}
	}
	return nil
}

func (builder *descriptorFactBuilder) mapEntry(field *descriptorpb.FieldDescriptorProto) *descriptorpb.DescriptorProto {
	if field.GetLabel() != descriptorpb.FieldDescriptorProto_LABEL_REPEATED ||
		field.GetType() != descriptorpb.FieldDescriptorProto_TYPE_MESSAGE {
		return nil
	}
	entry := builder.entries[strings.TrimPrefix(field.GetTypeName(), ".")]
	if entry == nil || len(entry.GetField()) != 2 {
		return nil
	}
	return entry
}

// cardinality follows the committed-source rule: an explicit label (proto2,
// or proto3 `optional`) is stated; proto3 and editions fields without one are
// singular.
func (builder *descriptorFactBuilder) cardinality(field *descriptorpb.FieldDescriptorProto) string {
	switch field.GetLabel() {
	case descriptorpb.FieldDescriptorProto_LABEL_REPEATED:
		return "repeated"
	case descriptorpb.FieldDescriptorProto_LABEL_REQUIRED:
		return "required"
	}
	if field.GetProto3Optional() || builder.syntax == "" || builder.syntax == "proto2" {
		return "optional"
	}
	return "singular"
}

var descriptorScalars = map[descriptorpb.FieldDescriptorProto_Type]string{
	descriptorpb.FieldDescriptorProto_TYPE_DOUBLE:   "double",
	descriptorpb.FieldDescriptorProto_TYPE_FLOAT:    "float",
	descriptorpb.FieldDescriptorProto_TYPE_INT64:    "int64",
	descriptorpb.FieldDescriptorProto_TYPE_UINT64:   "uint64",
	descriptorpb.FieldDescriptorProto_TYPE_INT32:    "int32",
	descriptorpb.FieldDescriptorProto_TYPE_FIXED64:  "fixed64",
	descriptorpb.FieldDescriptorProto_TYPE_FIXED32:  "fixed32",
	descriptorpb.FieldDescriptorProto_TYPE_BOOL:     "bool",
	descriptorpb.FieldDescriptorProto_TYPE_STRING:   "string",
	descriptorpb.FieldDescriptorProto_TYPE_BYTES:    "bytes",
	descriptorpb.FieldDescriptorProto_TYPE_UINT32:   "uint32",
	descriptorpb.FieldDescriptorProto_TYPE_SFIXED32: "sfixed32",
	descriptorpb.FieldDescriptorProto_TYPE_SFIXED64: "sfixed64",
	descriptorpb.FieldDescriptorProto_TYPE_SINT32:   "sint32",
	descriptorpb.FieldDescriptorProto_TYPE_SINT64:   "sint64",
}

func (builder *descriptorFactBuilder) fieldReference(field *descriptorpb.FieldDescriptorProto) typeReferenceDetail {
	if scalar, ok := descriptorScalars[field.GetType()]; ok {
		return typeReferenceDetail{Raw: scalar, Kind: "scalar", Resolution: "intrinsic"}
	}
	return builder.reference(field.GetTypeName(), false)
}

// reference states a linked type name. A name this descriptor declares is
// same_file; any other is left unresolved exactly as a committed file's
// imported reference is, because no linked import set is claimed.
func (builder *descriptorFactBuilder) reference(qualified string, messageOnly bool) typeReferenceDetail {
	name := strings.TrimPrefix(qualified, ".")
	if kind, ok := builder.local[name]; ok {
		if messageOnly && kind != declarationMessage {
			return typeReferenceDetail{
				Raw: qualified, Kind: string(kind), Resolution: "unresolved",
				Declaration: name, Reason: "INVALID_DECLARATION_KIND",
			}
		}
		return typeReferenceDetail{
			Raw: qualified, Kind: string(kind), Resolution: "same_file", Declaration: name,
		}
	}
	reason := "DECLARATION_NOT_FOUND"
	if builder.imports.Count > 0 {
		reason = "IMPORT_LINKING_UNAVAILABLE"
	}
	imports := builder.imports
	return typeReferenceDetail{Raw: qualified, Resolution: "unresolved", Reason: reason, Imports: &imports}
}

// importContext is the import-context detail over a file's import paths.
func importContext(paths []string) importContextDetail {
	imports := append([]string(nil), paths...)
	sort.Strings(imports)
	return importContextOfSorted(imports)
}
