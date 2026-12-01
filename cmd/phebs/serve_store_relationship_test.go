package main

import (
	"slices"
	"testing"

	"github.com/bmeddeb/phebs/internal/extract"
	"github.com/bmeddeb/phebs/internal/extract/extractors/grpcgo"
	"github.com/bmeddeb/phebs/internal/extract/extractors/protodecl"
	"github.com/bmeddeb/phebs/internal/extract/extractors/scipfield"
	"github.com/bmeddeb/phebs/internal/extract/extractors/thriftfield"
)

// TestRelationshipRequiredDomainsExcludeFieldReferences is PHEBS-61: the
// default-on field-reference packs are not relationship inputs, so a durable
// refusal in one of them cannot make the relationship upstream unusable.
// Every topology domain, with its exact version, stays required (a refusal
// there still fails closed; see downstreamauthority's RequireUsable tests).
func TestRelationshipRequiredDomainsExcludeFieldReferences(t *testing.T) {
	extractors := []extract.Extractor{
		grpcgo.New(), scipfield.NewCommittedOpenAPI(), protodecl.New(),
		thriftfield.NewCommittedApache(),
	}
	required := relationshipRequiredDomains(extractors)
	got := make([]string, len(required))
	for index, domain := range required {
		got[index] = domain.Domain + "@" + domain.Version
	}
	want := []string{
		"grpc-consumer@" + grpcgo.New().Version(),
		"proto-contract@" + protodecl.New().Version(),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("relationship required domains = %v, want %v", got, want)
	}
	if relationshipRequiredDomains(nil) == nil {
		t.Fatal("empty extractor set produced a nil domain set; runtime treats nil as v2 disabled")
	}
}
