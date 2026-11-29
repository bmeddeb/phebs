package gocaller

import (
	"go/ast"
	"go/token"
	"sort"
	"strconv"
	"strings"
)

// GeneratedImport is one import of a generated Thrift Go file that could
// name an embedded parent client's package. Named is true when the import's
// local name was written explicitly (or the parent is in the same package),
// so the qualifier is proven; an unnamed import still needs the parent's
// recorded package clause to equal the qualifier.
type GeneratedImport struct {
	Path  string
	Named bool
}

// GeneratedEmbedding (PHEBS-51) is the Apache Thrift Go generator's spelling
// of `service Child extends Parent`: the generated child client struct has
// exactly one field, the embedded pointer to the parent's generated client.
// It is syntax only; the resolver materializer pairs it with the child
// declaration's extends clause before any call binds through it.
type GeneratedEmbedding struct {
	ClientType       string
	ParentClientType string
	// ParentPackage is the selector qualifier, empty for a parent generated
	// in the same package.
	ParentPackage string
	ParentImports []GeneratedImport
}

// thriftClientEmbeddings reads the embeddings of one parsed generated
// Thrift file. Only admitted client types (ones that own wire methods in
// this file) are considered, and only the exact generator shape counts.
func thriftClientEmbeddings(
	file *ast.File,
	importPath string,
	methods []generatedMethod,
) []GeneratedEmbedding {
	clients := make(map[string]struct{}, len(methods))
	for _, method := range methods {
		clients[method.clientType] = struct{}{}
	}
	var result []GeneratedEmbedding
	for _, declaration := range file.Decls {
		gen, ok := declaration.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			typeSpec, ok := spec.(*ast.TypeSpec)
			if !ok || typeSpec.TypeParams != nil {
				continue
			}
			if _, admitted := clients[typeSpec.Name.Name]; !admitted {
				continue
			}
			structType, ok := typeSpec.Type.(*ast.StructType)
			if !ok || structType.Fields == nil || len(structType.Fields.List) != 1 {
				continue
			}
			field := structType.Fields.List[0]
			star, ok := field.Type.(*ast.StarExpr)
			if len(field.Names) != 0 || !ok {
				continue
			}
			embedding := GeneratedEmbedding{ClientType: typeSpec.Name.Name}
			switch parent := star.X.(type) {
			case *ast.Ident:
				embedding.ParentClientType = parent.Name
				embedding.ParentImports = []GeneratedImport{{Path: importPath, Named: true}}
			case *ast.SelectorExpr:
				qualifier, ok := parent.X.(*ast.Ident)
				if !ok {
					continue
				}
				embedding.ParentClientType = parent.Sel.Name
				embedding.ParentPackage = qualifier.Name
				embedding.ParentImports = qualifierImports(file, qualifier.Name)
			default:
				continue
			}
			if embedding.ParentClientType == embedding.ClientType ||
				!strings.HasSuffix(embedding.ParentClientType, "Client") ||
				embedding.ParentClientType == "Client" ||
				len(embedding.ParentImports) == 0 {
				continue
			}
			result = append(result, embedding)
		}
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].ClientType < result[j].ClientType
	})
	return result
}

// qualifierImports returns every import that could bind qualifier: one
// written with that explicit name, or any unnamed import (its package clause
// is checked later against the parent's recorded package).
func qualifierImports(file *ast.File, qualifier string) []GeneratedImport {
	var result []GeneratedImport
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil || importPath == "" {
			continue
		}
		switch {
		case spec.Name == nil:
			result = append(result, GeneratedImport{Path: importPath})
		case spec.Name.Name == qualifier:
			result = append(result, GeneratedImport{Path: importPath, Named: true})
		}
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Path != result[j].Path {
			return result[i].Path < result[j].Path
		}
		return !result[i].Named && result[j].Named
	})
	return result
}
