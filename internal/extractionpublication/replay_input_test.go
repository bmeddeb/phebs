package extractionpublication

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bmeddeb/phebs/internal/candidate"
)

func TestPartitionReplayInputIdentity(t *testing.T) {
	base := candidate.DomainResultPlan{
		Repository: "example.invalid/replay", Domain: "proto-contract", Version: "1", ExtractorVersion: "1",
		CandidatePolicyDigest: "sha256:" + strings.Repeat("a", 64), ExtractionPolicyDigest: "sha256:" + strings.Repeat("b", 64),
		Plane: candidate.PlaneRepository,
	}
	record := candidate.Record{Schema: candidate.RecordSchema, Path: "schema.proto", OID: strings.Repeat("a", 40),
		DeclaredBytes: 20, SourceLane: candidate.SourceLaneBase, Domains: []string{"proto-contract"}, RequiredDomains: []string{"proto-contract"}}
	want, err := partitionReplayInput(t.Context(), base, []candidate.Record{record}, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"generation", "repository", "domain", "version", "extractor", "candidate_policy", "implementation_policy",
		"path", "blob", "size", "control_added", "typed_present", "typed_designation", "required", "plane"} {
		t.Run(mode, func(t *testing.T) {
			plan, changed := base, record
			records := []candidate.Record{changed}
			var typed *candidate.SparseTypedInput
			domainTyped := false
			switch mode {
			case "generation":
				plan.SourceGenerationDigest = "different source placement"
				plan.ObservationGenerationDigest = "different observation placement"
				plan.CandidateGenerationDigest = "different candidate placement"
			case "repository":
				plan.Repository += "-other"
			case "domain":
				plan.Domain = "thrift-contract"
			case "version":
				plan.Version = "2"
			case "extractor":
				plan.ExtractorVersion = "2"
			case "candidate_policy":
				plan.CandidatePolicyDigest = "sha256:" + strings.Repeat("c", 64)
			case "implementation_policy":
				plan.ExtractionPolicyDigest = "sha256:" + strings.Repeat("d", 64)
			case "path":
				records[0].Path = "renamed.proto"
			case "blob":
				records[0].OID = strings.Repeat("b", 40)
			case "size":
				records[0].DeclaredBytes++
			case "control_added":
				records = append(records, candidate.Record{Path: "go.mod", OID: strings.Repeat("c", 40)})
			case "typed_present":
				domainTyped = true
			case "typed_designation":
				typed = &candidate.SparseTypedInput{Kind: "scip", Path: "index.scip", Present: true, ObjectID: strings.Repeat("c", 40)}
			case "required":
				records[0].RequiredDomains = nil
			case "plane":
				plan.Plane = candidate.PlaneLocal
			}
			got, err := partitionReplayInput(t.Context(), plan, records, typed, nil, domainTyped)
			if err != nil || (got == want) != (mode == "generation") {
				t.Fatalf("identity changed=%t err=%v", got != want, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := partitionReplayInput(ctx, base, []candidate.Record{record}, nil, nil, false); err == nil {
		t.Fatal("canceled input hash completed")
	}
}

func TestPartitionReplayInputIncludesTypedSourceDependencies(t *testing.T) {
	fixture := buildCandidateFixtureAtWithTyped(t, "example.invalid/typed-replay-input", t.TempDir(), t.TempDir(), true)
	policy := candidate.Policy{Domain: "proto-contract", Version: "3.0.0", EnumerationPolicy: "proto-contract-paths-v1",
		Plane: candidate.PlaneRepository, TypedInputs: []string{"scip"},
		Enumerate: func(path string) bool { return strings.HasSuffix(path, ".proto") },
		Required:  func(path string) bool { return strings.HasSuffix(path, ".proto") }}
	identities, err := candidate.PolicyIdentities([]candidate.Policy{policy})
	if err != nil {
		t.Fatal(err)
	}
	var firstKey, firstTypedObject string
	for pass := range 2 {
		if pass == 1 {
			if err := os.WriteFile(filepath.Join(fixture.repositoryDirectory, "schema.proto"), []byte("syntax = \"proto3\";\nmessage Changed {}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			runGit(t, fixture.repositoryDirectory, "add", "schema.proto")
			runGit(t, fixture.repositoryDirectory, "commit", "-q", "-m", "typed source change")
		}
		commit := strings.TrimSpace(runGit(t, fixture.repositoryDirectory, "rev-parse", "HEAD"))
		directory, sparseDirectory := t.TempDir(), t.TempDir()
		manifest, err := candidate.Build(t.Context(), candidate.Request{RepoDir: fixture.repositoryDirectory, OutputDir: directory,
			Repository: fixture.repository, Commit: commit, Policies: []candidate.Policy{policy}})
		if err != nil {
			t.Fatal(err)
		}
		publication, err := candidate.Open(directory, candidate.Expected{Repository: fixture.repository, Commit: commit,
			Policies: identities, PolicyDigest: manifest.PolicyDigest, GenerationDigest: manifest.GenerationDigest, ManifestDigest: manifest.Digest})
		if err != nil {
			t.Fatal(err)
		}
		root, err := candidate.BuildSparseRoot(t.Context(), sparseDirectory, publication, nil)
		if err != nil {
			t.Fatal(err)
		}
		sparse, err := candidate.OpenSparse(t.Context(), sparseDirectory, directory, manifest.State(), root.Digest, nil)
		if err != nil {
			t.Fatal(err)
		}
		domain, err := sparse.OpenDomain(t.Context(), policy.Domain, policy.Version)
		if err != nil {
			t.Fatal(err)
		}
		ordinal := len(domain.Partitions()) - 1
		typed, err := domain.TypedInputPartition(ordinal)
		if err != nil {
			t.Fatal(err)
		}
		scope, err := domain.TypedSourceScope(t.Context(), ordinal)
		if err != nil {
			t.Fatal(err)
		}
		key, err := partitionReplayInput(t.Context(), candidate.DomainResultPlan{Repository: fixture.repository}, nil, &typed, &scope, true)
		if err != nil {
			t.Fatal(err)
		}
		if pass == 1 && (key == firstKey || typed.ObjectID != firstTypedObject) {
			t.Fatal("changed source escaped the typed replay key despite unchanged SCIP bytes")
		}
		firstKey, firstTypedObject = key, typed.ObjectID
	}
}
