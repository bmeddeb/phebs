package kafkago

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/bmeddeb/phebs/internal/extract/sdk"
	"github.com/bmeddeb/phebs/internal/resolverinput"
)

// PHEBS-57 (option A): a Topic written as pkg.Name resolves when pkg is an
// import of a Go package in the importing file's own module (or in a module
// the importing go.mod replaces with a local directory), and that package
// declares Name exactly once at package level as a const with a string
// literal initializer. The lookup is by import path, module root and package
// clause, never by name across the repository. Only the files of the current
// extraction partition are visible; anything else stays a selector-expr
// abstention.

const bindingModuleConst = "module-const"

// moduleIndex is per-Extract state. Its maps are built from the partition's
// path list (no reads) and filled lazily: go.mod files are read the first
// time any selector topic needs them, and a package directory is parsed the
// first time a selector names one of its imports.
type moduleIndex struct {
	goFiles   map[string][]string // directory -> non-test .go files, sorted
	modFiles  []string            // go.mod paths, sorted
	loaded    bool                // go.mod files have been read
	modules   map[string]string   // module root directory -> module path
	replaces  map[string][]localReplace
	packages  map[string]*constPackage
	readCount int
}

type localReplace struct {
	modulePath string
	rootDir    string
}

// constPackage is one directory's package-level string constants. usable is
// false when any non-test file is oversized, unparsable, or declares a
// different package clause: a constant could then hide in what was not read.
type constPackage struct {
	usable bool
	name   string
	values map[string]string
	refuse map[string]struct{}
}

func newModuleIndex(ctx context.Context, corpus sdk.Corpus) (*moduleIndex, error) {
	index := &moduleIndex{
		goFiles:  make(map[string][]string),
		packages: make(map[string]*constPackage),
	}
	err := corpus.WalkFiles(ctx, func(relPath string) error {
		switch {
		case relPath == "go.mod" || strings.HasSuffix(relPath, "/go.mod"):
			index.modFiles = append(index.modFiles, relPath)
		case strings.HasSuffix(relPath, ".go") && !strings.HasSuffix(relPath, "_test.go"):
			directory := path.Dir(relPath)
			index.goFiles[directory] = append(index.goFiles[directory], relPath)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(index.modFiles)
	for directory := range index.goFiles {
		sort.Strings(index.goFiles[directory])
	}
	return index, nil
}

// loadModules reads every go.mod in the partition once.
func (index *moduleIndex) loadModules(ctx context.Context, corpus sdk.Corpus) error {
	if index.loaded {
		return nil
	}
	index.loaded = true
	index.modules = make(map[string]string, len(index.modFiles))
	index.replaces = make(map[string][]localReplace)
	for _, modFile := range index.modFiles {
		blob, err := corpus.Read(ctx, modFile)
		if err != nil {
			return fmt.Errorf("read %s: %w", modFile, err)
		}
		index.readCount++
		modulePath, ok := resolverinput.ParseGoModulePath(blob.Content)
		if !ok {
			continue
		}
		root := path.Dir(modFile)
		index.modules[root] = modulePath
		index.replaces[root] = parseLocalReplaces(root, blob.Content)
	}
	return nil
}

// parseLocalReplaces reads unversioned replace directives whose target is a
// relative directory ("./x" or "../x"). Versioned replaces, module-path
// targets and absolute paths are ignored, so their imports stay unresolved.
func parseLocalReplaces(root, content string) []localReplace {
	var out []localReplace
	inBlock := false
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(strings.TrimSpace(strings.SplitN(line, "//", 2)[0]))
		if len(fields) == 0 {
			continue
		}
		if inBlock {
			if fields[0] == ")" {
				inBlock = false
				continue
			}
		} else {
			if fields[0] != "replace" {
				continue
			}
			if len(fields) == 2 && fields[1] == "(" {
				inBlock = true
				continue
			}
			fields = fields[1:]
		}
		// Unversioned form only: <module> => <dir>.
		if len(fields) != 3 || fields[1] != "=>" {
			continue
		}
		target := fields[2]
		if !strings.HasPrefix(target, "./") && !strings.HasPrefix(target, "../") {
			continue
		}
		rootDir := path.Clean(path.Join(root, target))
		if rootDir == ".." || strings.HasPrefix(rootDir, "../") {
			continue
		}
		out = append(out, localReplace{modulePath: fields[0], rootDir: rootDir})
	}
	return out
}

// importDir maps an import path seen in importingFile to a repository
// directory, or "" when Go would not build it from this repository's copy.
func (index *moduleIndex) importDir(importingFile, importPath string) string {
	if pathHasSegment(importingFile, "vendor") {
		return ""
	}
	root, modulePath, ok := resolverinput.FindGoModule(index.modules, importingFile)
	if !ok {
		return ""
	}
	if directory, ok := index.dirWithin(root, modulePath, importPath); ok {
		return directory
	}
	best := -1
	var chosen localReplace
	for _, replace := range index.replaces[root] {
		if (importPath == replace.modulePath || strings.HasPrefix(importPath, replace.modulePath+"/")) &&
			len(replace.modulePath) > best {
			best = len(replace.modulePath)
			chosen = replace
		}
	}
	if best < 0 || index.modules[chosen.rootDir] != chosen.modulePath {
		return ""
	}
	if directory, ok := index.dirWithin(chosen.rootDir, chosen.modulePath, importPath); ok {
		return directory
	}
	return ""
}

// dirWithin returns the directory importPath names inside the module rooted
// at root, provided no nested module owns that directory instead.
func (index *moduleIndex) dirWithin(root, modulePath, importPath string) (string, bool) {
	var rest string
	switch {
	case importPath == modulePath:
	case strings.HasPrefix(importPath, modulePath+"/"):
		rest = importPath[len(modulePath)+1:]
	default:
		return "", false
	}
	directory := path.Clean(path.Join(root, rest))
	if directory == ".." || strings.HasPrefix(directory, "../") || pathHasSegment(directory, "vendor") {
		return "", false
	}
	owner, _, ok := resolverinput.FindGoModule(index.modules, directory+"/x.go")
	if !ok || owner != root {
		return "", false
	}
	return directory, true
}

// loadPackage parses one directory's non-test Go files, at most once.
func (index *moduleIndex) loadPackage(ctx context.Context, corpus sdk.Corpus, directory string) (*constPackage, error) {
	if pkg, ok := index.packages[directory]; ok {
		return pkg, nil
	}
	pkg := &constPackage{usable: true, values: make(map[string]string), refuse: make(map[string]struct{})}
	index.packages[directory] = pkg
	files := index.goFiles[directory]
	if len(files) == 0 {
		pkg.usable = false
		return pkg, nil
	}
	for _, filePath := range files {
		blob, err := corpus.Read(ctx, filePath)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", filePath, err)
		}
		index.readCount++
		if !pkg.usable {
			continue
		}
		if len(blob.Content) > maxGoSourceBytes {
			pkg.usable = false
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), filePath, blob.Content, parser.SkipObjectResolution)
		if err != nil {
			pkg.usable = false
			continue
		}
		if pkg.name == "" {
			pkg.name = file.Name.Name
		} else if pkg.name != file.Name.Name {
			pkg.usable = false
			continue
		}
		pkg.addConstants(file)
	}
	return pkg, nil
}

// addConstants records exported package-level consts whose own initializer
// is a string literal. A name declared twice with different values, or once
// without a literal initializer (iota repetition, expressions, other
// consts), is refused.
func (pkg *constPackage) addConstants(file *ast.File) {
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range value.Names {
				if !name.IsExported() {
					continue
				}
				resolved, literal := "", false
				if i < len(value.Values) {
					if lit, ok := value.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if unquoted, err := strconv.Unquote(lit.Value); err == nil {
							resolved, literal = unquoted, true
						}
					}
				}
				if !literal {
					pkg.refuse[name.Name] = struct{}{}
					continue
				}
				if prior, seen := pkg.values[name.Name]; seen && prior != resolved {
					pkg.refuse[name.Name] = struct{}{}
					continue
				}
				pkg.values[name.Name] = resolved
			}
		}
	}
}

func (pkg *constPackage) constant(name string) (string, bool) {
	if !pkg.usable {
		return "", false
	}
	if _, refused := pkg.refuse[name]; refused {
		return "", false
	}
	value, ok := pkg.values[name]
	return value, ok
}

// fileImports is one Go file's imports relevant to selector resolution.
type fileImports struct {
	named    map[string][]string // explicit alias -> import paths
	unnamed  []string
	dotOrErr bool
}

func collectImports(file *ast.File) fileImports {
	out := fileImports{named: make(map[string][]string)}
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			out.dotOrErr = true
			continue
		}
		if spec.Name == nil {
			out.unnamed = append(out.unnamed, importPath)
			continue
		}
		switch spec.Name.Name {
		case "_":
		case ".":
			out.dotOrErr = true
		default:
			out.named[spec.Name.Name] = append(out.named[spec.Name.Name], importPath)
		}
	}
	return out
}

// selectorResolver answers pkg.Name lookups for one file. It never reads:
// a lookup that needs an unloaded package records the directory in pending
// and fails, and the caller loads pending directories, re-reads the file,
// and scans again.
type selectorResolver struct {
	index    *moduleIndex
	filePath string
	imports  fileImports
	pending  map[string]struct{}
	needsMod bool
}

func (r *selectorResolver) resolve(selector *ast.SelectorExpr) (string, bool) {
	pkgIdent, ok := selector.X.(*ast.Ident)
	if !ok || pkgIdent.Obj != nil || !selector.Sel.IsExported() || r.imports.dotOrErr {
		return "", false
	}
	if !r.index.loaded {
		r.needsMod = true
		return "", false
	}
	alias := pkgIdent.Name
	var matches []string // directories whose import binds alias
	missing := false
	for _, importPath := range r.imports.named[alias] {
		if directory := r.index.importDir(r.filePath, importPath); directory != "" {
			matches = append(matches, directory)
		} else {
			// The alias names a package outside the repository's modules.
			return "", false
		}
	}
	for _, importPath := range r.imports.unnamed {
		directory := r.index.importDir(r.filePath, importPath)
		if directory == "" {
			// An outside package's name is unknown without its source; if
			// its last element could be alias, the binding is not provable.
			if guessPackageName(importPath) == alias {
				return "", false
			}
			continue
		}
		pkg, loaded := r.index.packages[directory]
		if !loaded {
			r.pending[directory] = struct{}{}
			missing = true
			continue
		}
		if pkg.usable && pkg.name == alias {
			matches = append(matches, directory)
		} else if !pkg.usable && path.Base(directory) == alias {
			return "", false
		}
	}
	if missing {
		return "", false
	}
	if len(matches) != 1 {
		return "", false
	}
	pkg, loaded := r.index.packages[matches[0]]
	if !loaded {
		r.pending[matches[0]] = struct{}{}
		return "", false
	}
	return pkg.constant(selector.Sel.Name)
}

// guessPackageName is the conventional package name of an import path: its
// last element without a /vN major-version suffix, a "go-" prefix, or a
// ".go"/"-go" suffix.
func guessPackageName(importPath string) string {
	elements := strings.Split(importPath, "/")
	last := elements[len(elements)-1]
	if len(elements) > 1 && len(last) > 1 && last[0] == 'v' {
		if _, err := strconv.Atoi(last[1:]); err == nil {
			last = elements[len(elements)-2]
		}
	}
	last = strings.TrimPrefix(last, "go-")
	last = strings.TrimSuffix(last, ".go")
	last = strings.TrimSuffix(last, "-go")
	return strings.ReplaceAll(last, "-", "_")
}
