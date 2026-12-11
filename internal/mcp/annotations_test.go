package mcp

import (
	"testing"
)

// Every registered tool must declare explicit annotations. Pure reads pin
// readOnlyHint=true so read-only clients can admit them without approval;
// the bundle-persisting tools keep readOnlyHint=false exactly like the
// list_kafka_topics convention (composing an inventory persists one
// immutable proof bundle). Both classes pin destructiveHint=false and
// openWorldHint=false because the protocol defaults are true and every
// phebs tool is additive over a closed, permission-scoped world.
func TestEveryToolDeclaresExplicitAnnotations(t *testing.T) {
	server := NewServer(Options{
		Version:             "test",
		Proofs:              schemaProofQueries{},
		Compatibility:       schemaCompatibilityQueries{},
		WireCompatibility:   proofToolCompatibility{},
		ServiceDirectory:    &serviceDirectoryToolFixture{},
		Relationships:       &relationshipToolFixture{},
		OperationImpact:     &operationImpactMCPStub{},
		ContractCatalog:     schemaContractCatalogQueries{},
		CallerMap:           &schemaExactCallerMapQueries{},
		CallerComparison:    schemaCallerComparisonQueries{},
		ObservationProgress: &observationProgressToolFixture{},
		TopicInventory:      &stubTopicInventory{},
	})
	tools := listServiceDirectoryTools(t, server)
	readOnly := map[string]bool{
		"search_code":                        true,
		"read_file":                          true,
		"list_repos":                         true,
		"find_definitions":                   true,
		"find_references":                    true,
		"hover":                              true,
		"blame":                              true,
		"list_commits":                       true,
		"get_commit":                         true,
		"diff":                               true,
		"list_services":                      true,
		"get_service":                        true,
		"list_service_relationships":         true,
		"compare_service_relationships":      true,
		"read_service_relationship_citation": true,
		"build_operation_impact_report":      true,
		"search_contract_operations":         true,
		"get_contract_operation":             true,
		"list_operation_callers":             true,
		"read_operation_caller_citation":     true,
		"compare_operation_callers":          true,
		"get_observation_progress":           true,
		"read_topic_inventory":               true,
		// Runs Buf over the supplied bytes only; it persists nothing.
		"check_wire_compatibility": true,
	}
	// Composing or projecting any of these persists one immutable proof
	// bundle, so they must not claim readOnlyHint.
	bundleWriting := map[string]bool{
		"find_operation_consumers":     true,
		"find_proto_field_references":  true,
		"find_field_references":        true,
		"find_kafka_topic_usage":       true,
		"get_extraction_coverage":      true,
		"check_contract_compatibility": true,
		"list_kafka_topics":            true,
	}
	if len(tools) != len(readOnly)+len(bundleWriting) {
		t.Fatalf("registered %d tools, want %d (24 read-only + 7 bundle-writing)",
			len(tools), len(readOnly)+len(bundleWriting))
	}
	for name, tool := range tools {
		if !readOnly[name] && !bundleWriting[name] {
			t.Errorf("unclassified tool %q: add it to the annotations test", name)
		}
		if tool.Annotations == nil {
			t.Errorf("%s has no annotations", name)
			continue
		}
		if tool.Annotations.ReadOnlyHint != readOnly[name] {
			t.Errorf("%s readOnlyHint = %t, want %t", name,
				tool.Annotations.ReadOnlyHint, readOnly[name])
		}
		if tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint {
			t.Errorf("%s must pin destructiveHint=false, got %v", name, tool.Annotations.DestructiveHint)
		}
		if tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
			t.Errorf("%s must pin openWorldHint=false, got %v", name, tool.Annotations.OpenWorldHint)
		}
	}
}
