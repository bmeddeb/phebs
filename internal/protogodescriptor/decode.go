package protogodescriptor

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"go/ast"
	goparser "go/parser"
	"go/token"
	"io"
	"regexp"
	"strconv"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

// MaxDescriptorBytes bounds one decoded (and, for the legacy form,
// decompressed) FileDescriptorProto.
const MaxDescriptorBytes = 4 << 20

var (
	rawDescriptorName    = regexp.MustCompile(`^file_[A-Za-z0-9_]+_rawDesc$`)
	legacyDescriptorName = regexp.MustCompile(`^fileDescriptor(?:_[0-9a-f]+|[0-9]+)$`)
)

// Embedded is one descriptor literal and its place in the Go file.
type Embedded struct {
	// Variable is the literal's Go name (file_*_rawDesc or fileDescriptor_*).
	Variable   string
	Descriptor *descriptorpb.FileDescriptorProto
	// StartByte and EndByte are the half-open byte span of the literal's
	// value spec; StartLine and EndLine are its 1-based lines.
	StartByte, EndByte int
	StartLine, EndLine int
}

// MayEmbed is a cheap pre-filter: content without either literal name form
// embeds no descriptor.
func MayEmbed(content []byte) bool {
	return bytes.Contains(content, []byte("_rawDesc")) || bytes.Contains(content, []byte("fileDescriptor"))
}

// Decode returns the package clause and the protoc-gen-go
// FileDescriptorProtos a Go file embeds as top-level literals. A file with no
// such literal returns none; a literal that does not decode is an error.
func Decode(filePath string, content []byte) (string, []Embedded, error) {
	if !MayEmbed(content) {
		return "", nil, nil
	}
	fileSet := token.NewFileSet()
	file, err := goparser.ParseFile(fileSet, filePath, content, goparser.SkipObjectResolution)
	if err != nil {
		return "", nil, err
	}
	var result []Embedded
	for _, declaration := range file.Decls {
		gen, ok := declaration.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR && gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok || len(value.Names) != 1 || len(value.Values) != 1 {
				continue
			}
			name := value.Names[0].Name
			legacy := legacyDescriptorName.MatchString(name)
			if !legacy && !rawDescriptorName.MatchString(name) {
				continue
			}
			raw, err := literalBytes(value.Values[0])
			if err != nil {
				return "", nil, fmt.Errorf("descriptor %s: %w", name, err)
			}
			if legacy {
				raw, err = gunzip(raw)
				if err != nil {
					return "", nil, fmt.Errorf("descriptor %s: %w", name, err)
				}
			}
			descriptor := &descriptorpb.FileDescriptorProto{}
			if err := proto.Unmarshal(raw, descriptor); err != nil {
				return "", nil, fmt.Errorf("descriptor %s: %w", name, err)
			}
			if descriptor.GetName() == "" {
				return "", nil, fmt.Errorf("descriptor %s has no name", name)
			}
			start, end := fileSet.Position(value.Pos()), fileSet.Position(value.End())
			if start.Offset < 0 || end.Offset > len(content) || end.Offset <= start.Offset {
				return "", nil, fmt.Errorf("descriptor %s has an invalid span", name)
			}
			endLine := start.Line + bytes.Count(content[start.Offset:end.Offset-1], []byte("\n"))
			result = append(result, Embedded{
				Variable: name, Descriptor: descriptor,
				StartByte: start.Offset, EndByte: end.Offset,
				StartLine: start.Line, EndLine: endLine,
			})
		}
	}
	return file.Name.Name, result, nil
}

// literalBytes evaluates the literal forms protoc-gen-go emits:
// []byte{0x0a, ...}, a string literal, a concatenation of string literals,
// and string([]byte{...}) or []byte("...") conversions.
func literalBytes(expression ast.Expr) ([]byte, error) {
	var out []byte
	pending := []ast.Expr{expression}
	for len(pending) > 0 {
		current := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		switch value := current.(type) {
		case *ast.ParenExpr:
			pending = append(pending, value.X)
		case *ast.BinaryExpr:
			if value.Op != token.ADD {
				return nil, errors.New("unsupported descriptor expression")
			}
			pending = append(pending, value.Y, value.X)
		case *ast.CallExpr:
			if len(value.Args) != 1 || !conversion(value.Fun) {
				return nil, errors.New("unsupported descriptor conversion")
			}
			pending = append(pending, value.Args[0])
		case *ast.BasicLit:
			if value.Kind != token.STRING {
				return nil, errors.New("unsupported descriptor literal")
			}
			text, err := strconv.Unquote(value.Value)
			if err != nil {
				return nil, err
			}
			out = append(out, text...)
		case *ast.CompositeLit:
			for _, element := range value.Elts {
				literal, ok := element.(*ast.BasicLit)
				if !ok || literal.Kind != token.INT {
					return nil, errors.New("unsupported descriptor byte")
				}
				number, err := strconv.ParseUint(literal.Value, 0, 8)
				if err != nil {
					return nil, err
				}
				out = append(out, byte(number))
			}
		default:
			return nil, errors.New("unsupported descriptor expression")
		}
		if len(out) > MaxDescriptorBytes {
			return nil, errors.New("descriptor exceeds bound")
		}
	}
	return out, nil
}

func conversion(function ast.Expr) bool {
	switch value := function.(type) {
	case *ast.Ident:
		return value.Name == "string"
	case *ast.ArrayType:
		element, ok := value.Elt.(*ast.Ident)
		return ok && value.Len == nil && element.Name == "byte"
	}
	return false
}

func gunzip(compressed []byte) ([]byte, error) {
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(reader, MaxDescriptorBytes+1))
	if closeErr := reader.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxDescriptorBytes {
		return nil, errors.New("descriptor exceeds bound")
	}
	return raw, nil
}

// Names reports whether a declared .proto path is the descriptor's name S or
// ends in /S, the PHEBS-49 source-path rule.
func Names(declarationPath, descriptorName string) bool {
	return declarationPath == descriptorName || strings.HasSuffix(declarationPath, "/"+descriptorName)
}
