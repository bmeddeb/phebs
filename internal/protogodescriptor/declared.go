package protogodescriptor

import (
	"context"
	"errors"
	"strings"

	"github.com/bufbuild/protocompile/parser"
	"github.com/bufbuild/protocompile/reporter"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/bmeddeb/phebs/internal/idlpreflight"
)

// ParseDeclared parses a declared .proto without linking, after the protobuf
// preflight, into the unlinked descriptor Equivalent compares against.
func ParseDeclared(
	ctx context.Context, filePath, content string,
) (*descriptorpb.FileDescriptorProto, error) {
	if err := idlpreflight.Validate(ctx, idlpreflight.Protobuf, content); err != nil {
		return nil, err
	}
	handler := reporter.NewHandler(nil)
	node, err := parser.Parse(filePath, strings.NewReader(content), handler)
	if err != nil {
		return nil, err
	}
	result, err := parser.ResultFromAST(node, true, handler)
	if err != nil {
		return nil, err
	}
	descriptor := result.FileDescriptorProto()
	if descriptor == nil {
		return nil, errors.New("parser returned no descriptor")
	}
	return descriptor, nil
}
