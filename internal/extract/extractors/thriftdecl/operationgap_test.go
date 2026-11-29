package thriftdecl_test

import (
	"strings"
	"testing"

	"github.com/bmeddeb/phebs/internal/extract/sdk"
)

type operationGapDetail struct {
	Schema string `json:"schema"`
	Reason string `json:"reason"`
	Scope  string `json:"scope"`
}

// TestParameterFieldIDGapsOneOperation pins PHEBS-52: Apache Hive's
// drop_dataconnector(1: string name, bool ifNotExists, bool checkReferences)
// gapped the whole hive_metastore.thrift, withholding all 261 operations of
// ThriftHiveMetastore and its extends clause. An inadmissible identifier in a
// function's parameters or throws clause now withholds that operation alone.
func TestParameterFieldIDGapsOneOperation(t *testing.T) {
	source := `namespace go acme.meta
include "fb303.thrift"
exception Failed { 1: string message }
service Meta extends fb303.FacebookService {
  string name(1: i64 id)
  void drop(1: string name, bool ifNotExists, bool checkReferences)
  void wipe(1: string name) throws (0: Failed failed)
}
`
	facts, coverage := mustExtract(t, singleFileCorpus(source))
	if coverage.UnresolvedCount != 2 {
		t.Fatalf("unresolved = %d, want 2", coverage.UnresolvedCount)
	}
	for _, want := range []struct {
		object, reason, prefix string
		line                   int
	}{
		{"meta.Meta/drop", "implicit_field_id", "bool ifNotExists", 6},
		{"meta.Meta/wipe", "invalid_field_id", "0: Failed failed", 7},
	} {
		gap := findPredicateFact(t, facts, "THRIFT_EXTRACTION_GAP", want.object)
		if gap.Assertion.Tier != "unresolved" || gap.Assertion.Lineage != "" ||
			gap.Atom.RuleID != "thrift-operation-gap-v1" {
			t.Fatalf("gap = %+v rule %s", gap.Assertion, gap.Atom.RuleID)
		}
		detail := decodeDetail[operationGapDetail](t, gap)
		if detail != (operationGapDetail{
			Schema: "thrift-gap-detail-v1", Reason: want.reason, Scope: "operation",
		}) {
			t.Fatalf("%s detail = %+v", want.object, detail)
		}
		assertLineSpan(t, source, gap, want.line, want.prefix)
		if hasFact(facts, "DECLARES_OPERATION", want.object) {
			t.Fatalf("gapped operation %s was declared", want.object)
		}
		name := strings.TrimPrefix(strings.Replace(want.object, "/", ".", 1), "meta.")
		for _, synthetic := range []string{"meta." + name + "_args", "meta." + name + "_result"} {
			if hasFact(facts, "DECLARES_MESSAGE", synthetic) {
				t.Fatalf("gapped operation synthetic %s was declared", synthetic)
			}
			for _, fact := range facts {
				if fact.Assertion.Predicate == "DECLARES_FIELD" &&
					strings.HasPrefix(fact.Assertion.Object, synthetic+"#") {
					t.Fatalf("gapped operation field %s was declared", fact.Assertion.Object)
				}
			}
		}
	}
	service := findPredicateFact(t, facts, "DECLARES_SERVICE", "meta.Meta")
	if detail := decodeDetail[map[string]string](t, service); detail["extends"] != "fb303.FacebookService" {
		t.Fatalf("service detail = %+v", detail)
	}
	if !hasFact(facts, "DECLARES_OPERATION", "meta.Meta/name") ||
		!hasFact(facts, "DECLARES_MESSAGE", "meta.Meta.name_args") ||
		!hasFact(facts, "DECLARES_FIELD", "meta.Meta.name_args#1") ||
		!hasFact(facts, "DECLARES_MESSAGE", "meta.Failed") {
		t.Fatalf("admissible declarations missing: %+v", facts)
	}
}

// A struct field's identifier still gaps the whole file, before any
// operation gap: other declarations may reference the type.
func TestStructFieldIDStillGapsTheFile(t *testing.T) {
	source := `struct Loose { string name }
service S { void f(bool flag) }
`
	facts, coverage := mustExtract(t, singleFileCorpus(source))
	if len(facts) != 1 || coverage.UnresolvedCount != 1 ||
		facts[0].Assertion.Object != "implicit_field_id" ||
		facts[0].Atom.RuleID != "thrift-file-gap-v1" ||
		facts[0].Assertion.Detail != `{"schema":"thrift-gap-detail-v1","reason":"implicit_field_id"}` {
		t.Fatalf("facts = %+v, unresolved = %d", facts, coverage.UnresolvedCount)
	}
	assertLineSpan(t, source, facts[0], 1, "string name")
}

// A function declared twice conflicts whether or not either copy is gapped,
// as it did before PHEBS-52 (the reference compiler rejects the file).
func TestGappedOperationDeclaredTwiceGapsTheFile(t *testing.T) {
	for name, source := range map[string]string{
		"gapped and declared": `service S {
  void f(1: i32 x)
  void f(i32 x)
}
`,
		"gapped twice differently": `service S {
  void f(i32 x)
  void f(0: i32 x)
}
`,
	} {
		t.Run(name, func(t *testing.T) {
			facts, coverage := mustExtract(t, singleFileCorpus(source))
			if len(facts) != 1 || coverage.UnresolvedCount != 1 ||
				facts[0].Assertion.Object != "conflicting_declaration" ||
				facts[0].Atom.RuleID != "thrift-file-gap-v1" {
				t.Fatalf("facts = %+v, unresolved = %d", facts, coverage.UnresolvedCount)
			}
		})
	}
}

// An identical gapped function repeated in one file is one assertion, so the
// reported unresolved count matches what the store admits.
func TestIdenticalGappedOperationCountsOnce(t *testing.T) {
	source := `service S {
  void f(i32 x)
  void f(i32 x)
}
`
	facts, coverage := mustExtract(t, singleFileCorpus(source))
	var gaps []sdk.Fact
	for _, fact := range facts {
		if fact.Assertion.Predicate == "THRIFT_EXTRACTION_GAP" {
			gaps = append(gaps, fact)
		}
	}
	if len(gaps) != 2 || coverage.UnresolvedCount != 1 ||
		gaps[0].Assertion.Object != "svc.S/f" || gaps[1].Assertion.Object != "svc.S/f" {
		t.Fatalf("gaps = %+v, unresolved = %d", gaps, coverage.UnresolvedCount)
	}
}
