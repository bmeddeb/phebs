package gocaller

import (
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// LocalInterfaceRule names the PHEBS-56 (option B) rule: a call through a
// local interface whose every method signature equals that of exactly one
// generated client type resolves as a call on that client. The resolver
// materialization policy carries it so a change forces a rescan.
const LocalInterfaceRule = "local-interface-unique-satisfaction-v1"

// MaxMethodSignatureBytes bounds one canonical signature in a catalog row.
const MaxMethodSignatureBytes = 4096

var (
	versionElement = regexp.MustCompile(`^v[0-9]+$`)
	predeclared    = map[string]struct{}{
		"any": {}, "bool": {}, "byte": {}, "comparable": {}, "complex64": {},
		"complex128": {}, "error": {}, "float32": {}, "float64": {}, "int": {},
		"int8": {}, "int16": {}, "int32": {}, "int64": {}, "rune": {},
		"string": {}, "uint": {}, "uint8": {}, "uint16": {}, "uint32": {},
		"uint64": {}, "uintptr": {},
	}
)

// importTable spells types by import path, so a generated client and a
// caller's interface compare equal only when they name the same types.
// self is the file's own import path; empty for caller files, whose own
// types can never equal a generated type.
type importTable struct {
	aliases map[string]string
	self    string
	dot     bool
}

// newImportTable maps each import's package name to its path. An unnamed
// import uses a known package name, else a last element that is a plain
// identifier; anything else (vN, dots, dashes) is left unresolvable, so a
// signature using it never compares equal.
func newImportTable(file *ast.File, self string, known map[string]string) importTable {
	table := importTable{aliases: make(map[string]string), self: self}
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := ""
		switch {
		case spec.Name != nil && spec.Name.Name == ".":
			table.dot = true
			continue
		case spec.Name != nil:
			name = spec.Name.Name
		case known[importPath] != "":
			name = known[importPath]
		default:
			base := path.Base(importPath)
			if token.IsIdentifier(base) && !versionElement.MatchString(base) {
				name = base
			}
		}
		if name == "" || name == "_" {
			continue
		}
		if prior, present := table.aliases[name]; present && prior != importPath {
			table.aliases[name] = "" // two imports claim the name: unresolvable
			continue
		}
		table.aliases[name] = importPath
	}
	return table
}

func (table importTable) render(expression ast.Expr) (string, bool) {
	switch typed := expression.(type) {
	case *ast.Ident:
		if _, builtin := predeclared[typed.Name]; builtin {
			return typed.Name, true
		}
		if table.dot {
			return "", false
		}
		if table.self == "" {
			return "local." + typed.Name, true
		}
		return table.self + "." + typed.Name, true
	case *ast.SelectorExpr:
		alias, ok := typed.X.(*ast.Ident)
		if !ok || table.aliases[alias.Name] == "" {
			return "", false
		}
		return table.aliases[alias.Name] + "." + typed.Sel.Name, true
	case *ast.StarExpr:
		inner, ok := table.render(typed.X)
		return "*" + inner, ok
	case *ast.ParenExpr:
		return table.render(typed.X)
	case *ast.Ellipsis:
		inner, ok := table.render(typed.Elt)
		return "..." + inner, ok
	case *ast.ArrayType:
		inner, ok := table.render(typed.Elt)
		if typed.Len == nil {
			return "[]" + inner, ok
		}
		length, isLiteral := typed.Len.(*ast.BasicLit)
		if !isLiteral || length.Kind != token.INT {
			return "", false
		}
		return "[" + length.Value + "]" + inner, ok
	case *ast.MapType:
		key, keyOK := table.render(typed.Key)
		value, valueOK := table.render(typed.Value)
		return "map[" + key + "]" + value, keyOK && valueOK
	case *ast.ChanType:
		inner, ok := table.render(typed.Value)
		prefix := map[ast.ChanDir]string{
			ast.SEND: "chan<- ", ast.RECV: "<-chan ", ast.SEND | ast.RECV: "chan ",
		}[typed.Dir]
		return prefix + inner, ok
	case *ast.FuncType:
		return table.signature(typed)
	case *ast.InterfaceType:
		if typed.Methods == nil || len(typed.Methods.List) == 0 {
			return "interface{}", true
		}
	case *ast.StructType:
		if typed.Fields == nil || len(typed.Fields.List) == 0 {
			return "struct{}", true
		}
	}
	// ponytail: non-empty inline interfaces/structs and generics never
	// compare equal; generated client methods do not use them.
	return "", false
}

// signature renders a method's parameter and result types, ignoring names.
func (table importTable) signature(function *ast.FuncType) (string, bool) {
	if function.TypeParams != nil {
		return "", false
	}
	params, paramsOK := table.fieldTypes(function.Params)
	results, resultsOK := table.fieldTypes(function.Results)
	value := "func(" + params + ")(" + results + ")"
	return value, paramsOK && resultsOK && len(value) <= MaxMethodSignatureBytes
}

func (table importTable) fieldTypes(fields *ast.FieldList) (string, bool) {
	if fields == nil {
		return "", true
	}
	var parts []string
	for _, field := range fields.List {
		rendered, ok := table.render(field.Type)
		if !ok {
			return "", false
		}
		for count := max(len(field.Names), 1); count > 0; count-- {
			parts = append(parts, rendered)
		}
	}
	return strings.Join(parts, ","), true
}

// interfaceSignatures returns a local interface's method signatures, or
// false when any method cannot be compared or the interface embeds another.
func interfaceSignatures(value *ast.InterfaceType, table importTable) (map[string]string, bool) {
	if value.Methods == nil || len(value.Methods.List) == 0 {
		return nil, false
	}
	result := make(map[string]string)
	for _, field := range value.Methods.List {
		function, isFunc := field.Type.(*ast.FuncType)
		if !isFunc || len(field.Names) != 1 {
			return nil, false
		}
		signature, ok := table.signature(function)
		if !ok {
			return nil, false
		}
		result[field.Names[0].Name] = signature
	}
	return result, true
}

func satisfierKey(method, signature string) string {
	return method + "\x00" + signature
}

// addSatisfier records that a generated client type declares the method
// with this signature (direct resolver only).
func (index *generatedSyntaxIndex) addSatisfier(method generatedMethod) {
	if method.signature == "" {
		return
	}
	if index.satisfiers == nil {
		index.satisfiers = make(map[string][]sourceType)
	}
	key := satisfierKey(method.method, method.signature)
	index.satisfiers[key] = appendTypeUnique(index.satisfiers[key], sourceType{
		importPath: method.importPath, clientType: method.clientType,
	})
}

// uniqueSatisfier returns the one generated client type that declares every
// method of the interface with an equal signature. None or several: false.
func (index generatedSyntaxIndex) uniqueSatisfier(methods map[string]string) (sourceType, bool) {
	var candidates []sourceType
	first := true
	for method, signature := range methods {
		declared := index.satisfiers[satisfierKey(method, signature)]
		if first {
			candidates, first = append([]sourceType(nil), declared...), false
			continue
		}
		kept := candidates[:0]
		for _, candidate := range candidates {
			for _, value := range declared {
				if value == candidate {
					kept = append(kept, candidate)
					break
				}
			}
		}
		candidates = kept
	}
	if len(candidates) != 1 {
		return sourceType{}, false
	}
	return candidates[0], true
}

// localInterfaceClients (PHEBS-56 option B) maps each interface the file
// declares to the one generated client type satisfying it. It runs before
// the file's structs are modelled, so declaration order does not matter. A
// name declared more than once in the file is left out.
func localInterfaceClients(file *ast.File, index generatedSyntaxIndex) map[string]sourceType {
	result := make(map[string]sourceType)
	if len(index.satisfiers) == 0 {
		return result
	}
	table := newImportTable(file, "", index.packageNames)
	declared := make(map[string]int)
	for _, name := range declaredTypeNames(file) {
		declared[name]++
	}
	for _, declaration := range file.Decls {
		gen, ok := declaration.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			typeSpec, ok := spec.(*ast.TypeSpec)
			if !ok || typeSpec.Assign.IsValid() || typeSpec.TypeParams != nil ||
				declared[typeSpec.Name.Name] != 1 {
				continue
			}
			value, ok := typeSpec.Type.(*ast.InterfaceType)
			if !ok {
				continue
			}
			methods, ok := interfaceSignatures(value, table)
			if !ok {
				continue
			}
			if client, unique := index.uniqueSatisfier(methods); unique {
				result[typeSpec.Name.Name] = client
			}
		}
	}
	return result
}
