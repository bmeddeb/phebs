package extract

import (
	"fmt"
	"path"
	"strings"

	"github.com/bmeddeb/phebs/internal/analysisunit"
	"github.com/bmeddeb/phebs/internal/candidate"
	"github.com/bmeddeb/phebs/internal/extract/scipsource"
)

const (
	protoContractEnumeration  = "proto-contract-paths-v2"
	grpcConsumerEnumeration   = "grpc-consumer-paths-v2"
	thriftContractEnumeration = "thrift-contract-paths-v2"
	thriftConsumerEnumeration = "thrift-consumer-paths-v2"
	scipProtoEnumeration      = "scip-proto-field-paths-v4"
	scipThriftEnumeration     = "scip-thrift-field-paths-v4"
	goCallerEnumeration       = "go-caller-paths-v3"
	kafkaGoEnumeration        = "kafka-go-paths-v3"
	fixedRootSymlinkPolicy    = "fixed-root-regular-v1"
	contractMaxRecords        = 2048
)

// CandidatePolicies is the shared, versioned path-policy registry for the
// trusted census and extraction harness. Enumerate selects the bounded
// repository view an extractor may walk; Required remains the extractor's
// narrower read-every-candidate promise. T30.4 always builds repository-view
// records even when InUnit is false. T30.5 owns unit selection.
func CandidatePolicies(extractors []Extractor) ([]candidate.Policy, error) {
	policies := make([]candidate.Policy, 0, len(extractors))
	seen := make(map[string]struct{}, len(extractors))
	for index, extractor := range extractors {
		if extractor == nil {
			return nil, fmt.Errorf("candidate policy extractor %d is nil", index)
		}
		domain, version, err := extractorMetadata(extractor)
		if err != nil {
			return nil, fmt.Errorf("candidate policy extractor %d: %w", index, err)
		}
		if !validToken(domain) || !validToken(version) {
			return nil, fmt.Errorf(
				"candidate policy extractor %d has invalid domain or version", index)
		}
		if _, duplicate := seen[domain]; duplicate {
			return nil, fmt.Errorf("duplicate candidate policy domain %q", domain)
		}
		seen[domain] = struct{}{}
		policy := candidate.Policy{
			Domain: domain, Version: version,
			Required:      extractor.Candidate,
			Plane:         candidate.PlaneLocal,
			SymlinkPolicy: fixedRootSymlinkPolicy,
			RejectSymlink: fixedRootCandidateSymlink,
		}
		switch domain {
		case "proto-contract":
			policy.EnumerationPolicy = protoContractEnumeration
			policy.MaxRecords = contractMaxRecords
			policy.ExecutionPartitionPolicy = candidate.WholeRepositoryExecutionSubrangePolicy
			policy.ExecutionMaxRecords = contractMaxRecords
			// PHEBS-50: .proto and protoc-gen-go *.pb.go (not *_grpc.pb.go).
			policy.Enumerate = func(filePath string) bool {
				return strings.HasSuffix(filePath, ".proto") || ProtoGoDescriptorCandidatePath(filePath)
			}
			if retired, ok := extractor.(RetiredEnumerationExtractor); ok {
				if retired.RetiredEnumerationPolicy() != retiredProtoContractEnumeration {
					return nil, fmt.Errorf(
						"candidate policy extractor %d requests unknown retired enumeration %q",
						index, retired.RetiredEnumerationPolicy())
				}
				policy.EnumerationPolicy = retiredProtoContractEnumeration
				policy.Enumerate = hasSuffix(".proto")
			}
		case "grpc-consumer":
			policy.EnumerationPolicy = grpcConsumerEnumeration
			policy.Enumerate = hasSuffix(".go")
		case "thrift-contract":
			policy.EnumerationPolicy = thriftContractEnumeration
			policy.MaxRecords = contractMaxRecords
			policy.ExecutionPartitionPolicy = candidate.WholeRepositoryExecutionSubrangePolicy
			policy.ExecutionMaxRecords = contractMaxRecords
			policy.Enumerate = func(filePath string) bool {
				return strings.HasSuffix(filePath, ".thrift") || ThriftRWModuleCandidatePath(filePath)
			}
		case "thrift-consumer":
			policy.EnumerationPolicy = thriftConsumerEnumeration
			policy.Enumerate = hasSuffix(".go")
		case "scip-proto-field":
			policy.EnumerationPolicy = scipProtoEnumeration
			policy.TypedInputs = []string{analysisunit.TypedIndexKindSCIP}
			policy.Enumerate = func(filePath string) bool {
				return scipsource.Eligible(scipsource.ProtoField, filePath) ||
					path.Base(filePath) == "buf.yaml"
			}
		case "scip-thrift-field":
			policy.EnumerationPolicy = scipThriftEnumeration
			policy.TypedInputs = []string{analysisunit.TypedIndexKindSCIP}
			policy.Enumerate = func(filePath string) bool {
				return scipsource.Eligible(scipsource.Go, filePath)
			}
		case "grpc-caller", "thrift-caller":
			policy.EnumerationPolicy = goCallerEnumeration
			policy.Plane = candidate.PlaneCaller
			policy.TypedInputs = []string{analysisunit.TypedIndexKindSCIP}
			policy.Enumerate = callerCandidatePath
		case "kafka-producer", "kafka-consumer":
			policy.EnumerationPolicy = kafkaGoEnumeration
			// PHEBS-57: go.mod files map an imported package to its
			// directory for module-const topic resolution.
			policy.Enumerate = func(filePath string) bool {
				return strings.HasSuffix(filePath, ".go") ||
					filePath == "go.mod" || strings.HasSuffix(filePath, "/go.mod")
			}
			if retired, ok := extractor.(RetiredEnumerationExtractor); ok {
				if retired.RetiredEnumerationPolicy() != retiredKafkaGoEnumeration {
					return nil, fmt.Errorf(
						"candidate policy extractor %d requests unknown retired enumeration %q",
						index, retired.RetiredEnumerationPolicy())
				}
				policy.EnumerationPolicy = retiredKafkaGoEnumeration
				policy.Enumerate = hasSuffix(".go")
			}
		default:
			return nil, fmt.Errorf(
				"extractor domain %q has no candidate enumeration policy", domain)
		}
		policies = append(policies, policy)
	}
	if _, err := candidate.PolicyIdentities(policies); err != nil {
		return nil, fmt.Errorf("candidate policies: %w", err)
	}
	return policies, nil
}

func hasSuffix(suffix string) func(string) bool {
	return func(filePath string) bool {
		return strings.HasSuffix(filePath, suffix)
	}
}

func callerCandidatePath(filePath string) bool {
	if filePath == "go.mod" ||
		strings.HasSuffix(filePath, "/go.mod") ||
		scipsource.Eligible(scipsource.Go, filePath) {
		return true
	}
	for _, snapshotPath := range attributionSnapshotPaths {
		if filePath == snapshotPath {
			return true
		}
	}
	return false
}

func fixedRootCandidateSymlink(filePath string) bool {
	for _, snapshotPath := range attributionSnapshotPaths {
		if filePath == snapshotPath {
			return true
		}
	}
	return false
}

// ProtoGoDescriptorCandidatePath is the PHEBS-50 pre-filter for protoc-gen-go
// output that may embed a descriptor; protodecl.IsEmbeddedDescriptorCandidate
// must agree.
func ProtoGoDescriptorCandidatePath(filePath string) bool {
	return strings.HasSuffix(filePath, ".pb.go") && !strings.HasSuffix(filePath, "_grpc.pb.go")
}

// retiredProtoContractEnumeration is proto-contract's .proto-only view before
// PHEBS-50.
const retiredProtoContractEnumeration = "proto-contract-paths-v1"

// retiredKafkaGoEnumeration is the Kafka planes' .go-only view before
// PHEBS-57 added go.mod.
const retiredKafkaGoEnumeration = "kafka-go-paths-v2"

// RetiredEnumerationExtractor lets a frozen historical harness (the retired
// T42 combined-scale plans) measure a domain under the enumeration its
// retained plans were frozen with. Only proto-contract-paths-v1 (for
// proto-contract) and kafka-go-paths-v2 (for the Kafka planes) are accepted;
// no released or runtime extractor implements it.
type RetiredEnumerationExtractor interface {
	RetiredEnumerationPolicy() string
}

// ThriftRWModuleCandidatePath is the PHEBS-47 pre-filter for thriftrw module
// sources, <dir>/<dir>.go; thriftdecl.IsEmbeddedModuleCandidate must agree.
func ThriftRWModuleCandidatePath(filePath string) bool {
	if !strings.HasSuffix(filePath, ".go") || strings.HasSuffix(filePath, "_test.go") {
		return false
	}
	directory := path.Base(path.Dir(filePath))
	return directory != "." && directory != "/" && path.Base(filePath) == directory+".go"
}
