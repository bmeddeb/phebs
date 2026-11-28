package extract

import (
	"strings"
	"testing"

	"github.com/bmeddeb/phebs/internal/analysisunit"
	"github.com/bmeddeb/phebs/internal/candidate"
	"github.com/bmeddeb/phebs/internal/extract/scipsource"
)

func TestCandidatePoliciesFreezeEnumerationAndRequiredSeparation(t *testing.T) {
	tests := []struct {
		domain              string
		enumeration         string
		plane               candidate.Plane
		maxRecords          int
		executionMaxRecords int
		typed               bool
		yes                 []string
		no                  []string
	}{
		{
			domain: "proto-contract", enumeration: protoContractEnumeration,
			plane:               candidate.PlaneLocal,
			maxRecords:          contractMaxRecords,
			executionMaxRecords: contractMaxRecords,
			yes:                 []string{"api.proto", "api.pb.go", "gen/echo/echo.pb.go"},
			no:                  []string{"api.go", "api_grpc.pb.go", "api.pb.gw.go"},
		},
		{
			domain: "grpc-consumer", enumeration: grpcConsumerEnumeration,
			plane: candidate.PlaneLocal,
			yes:   []string{"api.go"}, no: []string{"api.proto"},
		},
		{
			domain: "thrift-contract", enumeration: thriftContractEnumeration,
			plane:               candidate.PlaneLocal,
			maxRecords:          contractMaxRecords,
			executionMaxRecords: contractMaxRecords,
			yes:                 []string{"api.thrift", ".gen/go/cadence/cadence.go", "echo/echo.go"},
			no:                  []string{"api.go", "echo/client.go", "echo/echo_test.go", "echo.go"},
		},
		{
			domain: "thrift-consumer", enumeration: thriftConsumerEnumeration,
			plane: candidate.PlaneLocal,
			yes:   []string{"api.go"}, no: []string{"api.thrift"},
		},
		{
			domain: "scip-proto-field", enumeration: scipProtoEnumeration,
			plane: candidate.PlaneLocal,
			yes: []string{
				"api.go", "api.proto", "nested/buf.yaml",
			},
			no:    []string{"index.scip", "buf.yaml.lock", "api.thrift"},
			typed: true,
		},
		{
			domain: "scip-thrift-field", enumeration: scipThriftEnumeration,
			plane: candidate.PlaneLocal,
			yes:   []string{"api.go"},
			no:    []string{"index.scip", "api.proto", "api.thrift"},
			typed: true,
		},
		{
			domain: "grpc-caller", enumeration: goCallerEnumeration,
			plane: candidate.PlaneCaller,
			yes: []string{
				"api.go", "go.mod", "nested/go.mod",
				layoutSnapshotPath, unitSnapshotPath,
				generatedFromSnapshotPath,
			},
			no:    []string{"index.scip", "nested/index.scip", "api.proto"},
			typed: true,
		},
		{
			domain: "thrift-caller", enumeration: goCallerEnumeration,
			plane: candidate.PlaneCaller,
			yes: []string{
				"api.go", "go.mod", "nested/go.mod",
				layoutSnapshotPath, unitSnapshotPath,
				generatedFromSnapshotPath,
			},
			no:    []string{"index.scip", "nested/index.scip", "api.thrift"},
			typed: true,
		},
		{
			domain: "kafka-producer", enumeration: kafkaGoEnumeration,
			plane: candidate.PlaneLocal,
			yes:   []string{"api.go"}, no: []string{"api.proto"},
		},
		{
			domain: "kafka-consumer", enumeration: kafkaGoEnumeration,
			plane: candidate.PlaneLocal,
			yes:   []string{"api.go"}, no: []string{"api.proto"},
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.domain, func(t *testing.T) {
			extractor := unitExtractor{
				domain: testCase.domain, version: "test-v1",
				candidate: func(filePath string) bool {
					return filePath == "index.scip"
				},
			}
			policies, err := CandidatePolicies([]Extractor{extractor})
			if err != nil {
				t.Fatal(err)
			}
			if len(policies) != 1 ||
				policies[0].Plane != testCase.plane ||
				policies[0].MaxRecords != testCase.maxRecords ||
				policies[0].ExecutionMaxRecords != testCase.executionMaxRecords ||
				((testCase.executionMaxRecords > 0) !=
					(policies[0].ExecutionPartitionPolicy == candidate.WholeRepositoryExecutionSubrangePolicy)) ||
				policies[0].EnumerationPolicy != testCase.enumeration ||
				policies[0].SymlinkPolicy != fixedRootSymlinkPolicy ||
				policies[0].RejectSymlink == nil {
				t.Fatalf("policy = %+v", policies)
			}
			if got := policies[0].TypedInputs; testCase.typed !=
				(len(got) == 1 && got[0] == analysisunit.TypedIndexKindSCIP) {
				t.Fatalf("typed inputs = %v, typed domain = %t", got, testCase.typed)
			}
			for _, filePath := range testCase.yes {
				if !policies[0].Enumerate(filePath) {
					t.Errorf("Enumerate(%q) = false", filePath)
				}
			}
			for _, filePath := range testCase.no {
				if policies[0].Enumerate(filePath) {
					t.Errorf("Enumerate(%q) = true", filePath)
				}
			}
			if !policies[0].Required("index.scip") ||
				policies[0].Required("not-required.go") {
				t.Fatal("planner widened or narrowed extractor Candidate")
			}
			if policies[0].RejectSymlink("index.scip") ||
				!policies[0].RejectSymlink(layoutSnapshotPath) ||
				policies[0].RejectSymlink("api.go") {
				t.Fatal("planner changed fixed-root symlink posture")
			}
		})
	}
}

func TestCandidatePoliciesRejectUnknownOrDuplicateDomains(t *testing.T) {
	unknown := unitExtractor{domain: "future-domain", version: "1"}
	if _, err := CandidatePolicies([]Extractor{unknown}); err == nil ||
		!strings.Contains(err.Error(), "no candidate enumeration policy") {
		t.Fatalf("unknown domain error = %v", err)
	}
	duplicate := unitExtractor{domain: "proto-contract", version: "1"}
	if _, err := CandidatePolicies([]Extractor{duplicate, duplicate}); err == nil ||
		!strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate domain error = %v", err)
	}
}

func TestCandidatePoliciesMatchSCIPSourceEligibility(t *testing.T) {
	t.Parallel()
	tests := []struct {
		domain string
		policy scipsource.Policy
	}{
		{domain: "scip-proto-field", policy: scipsource.ProtoField},
		{domain: "scip-thrift-field", policy: scipsource.Go},
		{domain: "grpc-caller", policy: scipsource.Go},
		{domain: "thrift-caller", policy: scipsource.Go},
	}
	sourcePaths := []string{
		"api/service.proto",
		"consumer/use.go",
		"consumer/Use.java",
		"consumer/use.ts",
		"consumer/use.go.bak",
	}
	for _, testCase := range tests {
		t.Run(testCase.domain, func(t *testing.T) {
			t.Parallel()
			policies, err := CandidatePolicies([]Extractor{unitExtractor{
				domain: testCase.domain, version: "test-v1",
				candidate: func(filePath string) bool {
					return filePath == scipIndexPath
				},
			}})
			if err != nil {
				t.Fatal(err)
			}
			for _, filePath := range sourcePaths {
				want := scipsource.Eligible(testCase.policy, filePath)
				if got := policies[0].Enumerate(filePath); got != want {
					t.Errorf(
						"Enumerate(%q) = %t, source eligibility = %t",
						filePath, got, want,
					)
				}
			}
		})
	}

	protoPolicies, err := CandidatePolicies([]Extractor{unitExtractor{
		domain: "scip-proto-field", version: "test-v1",
		candidate: func(filePath string) bool {
			return filePath == scipIndexPath
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, ancillary := range []string{"nested/buf.yaml"} {
		if !protoPolicies[0].Enumerate(ancillary) ||
			scipsource.Eligible(scipsource.ProtoField, ancillary) {
			t.Errorf("ancillary path %q changed source eligibility", ancillary)
		}
	}
	if protoPolicies[0].Enumerate(scipIndexPath) {
		t.Fatal("typed SCIP input leaked into ordinary source enumeration")
	}
}

type retiredEnumerationExtractor struct {
	unitExtractor
	enumeration string
}

func (value retiredEnumerationExtractor) RetiredEnumerationPolicy() string { return value.enumeration }

// TestCandidatePoliciesRetiredProtoContractEnumeration keeps the PHEBS-50
// seam narrow: only proto-contract-paths-v1 is accepted, and it restores the
// .proto-only view the retired T42 plans were frozen with.
func TestCandidatePoliciesRetiredProtoContractEnumeration(t *testing.T) {
	retired := retiredEnumerationExtractor{
		unitExtractor: unitExtractor{domain: "proto-contract", version: "1"},
		enumeration:   "proto-contract-paths-v1",
	}
	policies, err := CandidatePolicies([]Extractor{retired})
	if err != nil {
		t.Fatal(err)
	}
	if policies[0].EnumerationPolicy != "proto-contract-paths-v1" ||
		!policies[0].Enumerate("api.proto") || policies[0].Enumerate("api.pb.go") {
		t.Fatalf("retired policy = %+v", policies[0])
	}
	retired.enumeration = "proto-contract-paths-v0"
	if _, err := CandidatePolicies([]Extractor{retired}); err == nil ||
		!strings.Contains(err.Error(), "unknown retired enumeration") {
		t.Fatalf("unknown retired enumeration error = %v", err)
	}
}
