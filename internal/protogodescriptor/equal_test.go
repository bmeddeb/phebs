package protogodescriptor

import (
	"context"
	"testing"
)

// TestLocalProtoNamesResolveByScope pins the scoping rule: a written name
// resolves from the innermost scope outward, a name the file declares
// shadows outer and imported names, and an imported name is accepted only
// when the file declares no type of that name.
func TestLocalProtoNamesResolveByScope(t *testing.T) {
	declared, err := ParseDeclared(context.Background(), "a.proto", `syntax = "proto3";
package a.b;
message Empty {}
message Outer { message Empty {} Empty inner = 1; }
`)
	if err != nil {
		t.Fatal(err)
	}
	local := newLocalProtoNames(declared)
	for _, test := range []struct {
		qualified, written, scope string
		want                      bool
	}{
		{".a.b.Outer.Empty", "Empty", ".a.b.Outer", true},
		{".a.b.Empty", "Empty", ".a.b.Outer", false},
		{".a.b.Empty", "Empty", ".a.b", true},
		{".google.protobuf.Empty", "Empty", ".a.b", false},
		{".google.protobuf.Empty", "google.protobuf.Empty", ".a.b", true},
		{".a.b.Empty", "b.Empty", ".a.b", true},
		{".a.b.Empty", ".a.b.Empty", ".a.b.Outer", true},
		{".x.Empty", ".a.b.Empty", ".a.b", false},
		{"", "Empty", ".a.b", false},
	} {
		if got := local.resolves(test.qualified, test.written, test.scope); got != test.want {
			t.Errorf("resolves(%q, %q, %q) = %v, want %v", test.qualified, test.written, test.scope, got, test.want)
		}
	}
}
