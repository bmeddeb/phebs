package resolvermaterialize

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/bmeddeb/phebs/internal/extract/extractors/gocaller"
	"github.com/bmeddeb/phebs/internal/resolvercatalog"
	"github.com/bmeddeb/phebs/internal/store"
)

// ambiguousExtends marks a service name one lineage declares twice with
// different extends clauses. It cannot collide with a Thrift identifier.
const ambiguousExtends = "\x00ambiguous"

// childEmbedding is one embedding of a resolved Apache Thrift generated file:
// the file maps to exactly one declaration lineage.
type childEmbedding struct {
	generatedPath      string
	importPath         string
	pkg                string
	declarationPath    string
	declarationLineage string
	embedding          gocaller.GeneratedEmbedding
}

type thriftServiceDetail struct {
	Schema  string `json:"schema"`
	Name    string `json:"name"`
	Extends string `json:"extends,omitempty"`
}

// readThriftServices loads every DECLARES_SERVICE fact of the Thrift
// declaration run: the only IDL evidence an inherited operation may cite.
func readThriftServices(
	ctx context.Context,
	request BuildRequest,
	input *DeclarationInput,
	listAssertions func(context.Context, store.AssertionQuery) ([]store.Assertion, error),
	targets *declarationTargets,
	budget *materializationBudget,
) error {
	var after *store.AssertionCursor
	for {
		rows, err := listAssertions(ctx, store.AssertionQuery{
			Repo: request.Identity.Repository, RunID: input.RunID,
			Predicate: "DECLARES_SERVICE", Limit: assertionPageSize,
			After: after, AllowTruncate: true,
		})
		if err != nil {
			return fmt.Errorf("read declaration services: %w", err)
		}
		hasMore := len(rows) > assertionPageSize
		if hasMore {
			rows = rows[:assertionPageSize]
		}
		for _, assertion := range rows {
			if assertion.RunID != input.RunID ||
				assertion.Repo != request.Identity.Repository ||
				assertion.Predicate != "DECLARES_SERVICE" ||
				assertion.Tier != "exact" || assertion.Lineage == "" {
				return errors.New("published declaration service is malformed")
			}
			var detail thriftServiceDetail
			if err := json.Unmarshal([]byte(assertion.Detail), &detail); err != nil ||
				detail.Schema != "thrift-service-detail-v1" || detail.Name == "" ||
				!strings.HasSuffix(assertion.Object, "."+detail.Name) {
				return errors.New("published declaration service detail is malformed")
			}
			budget.declarationServices++
			if budget.declarationServices > MaxDeclarationServices {
				return resolvercatalog.ErrLimit
			}
			services := targets.services[assertion.Lineage]
			if services == nil {
				services = make(map[string]string)
				targets.services[assertion.Lineage] = services
			}
			if prior, present := services[detail.Name]; present && prior != detail.Extends {
				services[detail.Name] = ambiguousExtends
			} else if !present {
				services[detail.Name] = detail.Extends
			}
		}
		if !hasMore {
			return nil
		}
		last := rows[len(rows)-1]
		after = &store.AssertionCursor{
			Predicate: last.Predicate, Subject: last.Subject,
			Object: last.Object, ID: last.ID, RunID: last.RunID,
		}
	}
}

// emitInheritedClients applies InheritedClientRule. A generated child client
// inherits a parent's resolved operations only when both hold:
//
//   - the child service's declaration says `extends Parent` or
//     `extends scope.Parent`, where scope is the basename of the declaration
//     file the parent's generated client maps to (an unscoped parent must be
//     declared in the child's own file); and
//   - the generated child client has exactly one field, an embedded pointer
//     to that parent generated client, whose package the import proves.
//
// Each embedding writes one inherited_client row; when admitted, the
// parent's resolved operations follow as generated_symbol rows on the child
// client, keeping the parent's operation, lineage and generated source.
// Methods the child client declares itself are not inherited. Only one
// level is followed: a parent's own inherited rows are not inherited again.
func emitInheritedClients(
	ctx context.Context,
	current adapter,
	targets *declarationTargets,
	budget *materializationBudget,
	write func(json.RawMessage) error,
) error {
	if current.protocol != ProtocolThrift || len(budget.thriftEmbeddings) == 0 {
		return nil
	}
	children := slices.Clone(budget.thriftEmbeddings)
	sort.Slice(children, func(i, j int) bool {
		if children[i].generatedPath != children[j].generatedPath {
			return children[i].generatedPath < children[j].generatedPath
		}
		return children[i].embedding.ClientType < children[j].embedding.ClientType
	})
	// Snapshot the parents before writing: inherited rows are themselves
	// resolved generated_symbol rows and must not feed another level.
	resolved := make(map[string][]generatedSymbolRecord, len(budget.thriftResolved))
	for key, records := range budget.thriftResolved {
		resolved[key] = slices.Clone(records)
	}
	for _, child := range children {
		if err := ctx.Err(); err != nil {
			return err
		}
		status, inherited := admitInheritedClient(child, targets, resolved)
		status.Schema = resolvercatalog.RecordSchema
		status.RecordSchema = InheritedClientRecordSchema
		status.Pack, status.PackVersion = current.pack.Name, current.pack.Version
		status.Protocol = current.protocol
		for _, record := range inherited {
			status.Methods = append(status.Methods, record.Method)
		}
		if err := writeJSON(write, status); err != nil {
			return err
		}
		for _, record := range inherited {
			if err := writeGeneratedSymbol(write, budget, record); err != nil {
				return err
			}
		}
	}
	return nil
}

func admitInheritedClient(
	child childEmbedding,
	targets *declarationTargets,
	resolved map[string][]generatedSymbolRecord,
) (inheritedClientRecord, []generatedSymbolRecord) {
	embedding := child.embedding
	status := inheritedClientRecord{
		Kind: "inherited_client", GeneratedPath: child.generatedPath,
		ImportPath: child.importPath, ClientType: embedding.ClientType,
		DeclarationPath:  child.declarationPath,
		ParentClientType: embedding.ParentClientType,
	}
	refuse := func(reason string) (inheritedClientRecord, []generatedSymbolRecord) {
		status.State, status.Reason, status.Methods = StateUnsupported, reason, nil
		return status, nil
	}

	childRecords := resolved[child.importPath+"\x00"+embedding.ClientType]
	if len(childRecords) == 0 {
		return refuse("child_client_unresolved")
	}
	own := make(map[string]struct{}, len(childRecords))
	constructors := childRecords[0].Constructors
	for _, record := range childRecords {
		if record.DeclarationLineage != child.declarationLineage ||
			record.GeneratedPath != child.generatedPath ||
			!slices.Equal(record.Constructors, constructors) {
			return refuse("child_client_inconsistent")
		}
		own[record.Method] = struct{}{}
	}

	service := strings.TrimSuffix(embedding.ClientType, "Client")
	extends, declared := targets.services[child.declarationLineage][service]
	switch {
	case !declared:
		return refuse("child_service_not_declared")
	case extends == ambiguousExtends:
		return refuse("child_service_declared_ambiguously")
	case extends == "":
		return refuse("declaration_has_no_extends")
	}
	status.Extends = extends

	var parentPath string
	var parents []generatedSymbolRecord
	for _, candidate := range embedding.ParentImports {
		var matched []generatedSymbolRecord
		for _, record := range resolved[candidate.Path+"\x00"+embedding.ParentClientType] {
			if candidate.Named || record.Package == embedding.ParentPackage {
				matched = append(matched, record)
			}
		}
		if len(matched) == 0 {
			continue
		}
		if parentPath != "" && parentPath != candidate.Path {
			return refuse("parent_client_ambiguous")
		}
		parentPath, parents = candidate.Path, matched
	}
	if len(parents) == 0 {
		return refuse("parent_client_unresolved")
	}
	status.ParentImportPath = parentPath
	parentDeclaration, parentLineage := parents[0].DeclarationPath, parents[0].DeclarationLineage
	for _, record := range parents {
		if record.DeclarationPath != parentDeclaration ||
			record.DeclarationLineage != parentLineage {
			return refuse("parent_lineage_ambiguous")
		}
	}
	status.ParentDeclarationPath = parentDeclaration

	parentService := strings.TrimSuffix(embedding.ParentClientType, "Client")
	scope, name, scoped := strings.Cut(extends, ".")
	if !scoped {
		scope, name = "", extends
	}
	switch {
	case strings.Contains(name, "."), name != parentService:
		return refuse("extends_names_another_service")
	case scoped && scope != strings.TrimSuffix(path.Base(parentDeclaration), ".thrift"):
		return refuse("extends_scope_mismatch")
	case !scoped && parentLineage != child.declarationLineage:
		return refuse("extends_scope_mismatch")
	}
	if parentExtends, present := targets.services[parentLineage][parentService]; !present ||
		parentExtends == ambiguousExtends {
		return refuse("parent_service_not_declared")
	}

	sort.Slice(parents, func(i, j int) bool {
		if parents[i].Method != parents[j].Method {
			return parents[i].Method < parents[j].Method
		}
		return parents[i].Operation < parents[j].Operation
	})
	var inherited []generatedSymbolRecord
	for _, parent := range parents {
		if _, shadowed := own[parent.Method]; shadowed {
			continue
		}
		record := parent
		record.ImportPath = child.importPath
		record.Package = child.pkg
		record.ClientType = embedding.ClientType
		record.Constructors = slices.Clone(constructors)
		inherited = append(inherited, record)
	}
	status.State = StateResolved
	return status, inherited
}
