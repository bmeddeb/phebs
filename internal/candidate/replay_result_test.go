package candidate

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestPartitionReplayResultAuthenticatesAuxiliaryBytesAndPreservesV1(t *testing.T) {
	domain := resultTestDomain(t, 1, "admitted")
	plan, err := BuildDomainResultPlan(domain, resultTestAuthority(), []DomainResultTotals{{}})
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := BuildPartitionResult(plan, 0, PartitionResultSpec{Disposition: PartitionResultEmpty})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(legacy)
	if err != nil || bytes.Contains(raw, []byte("replay_")) || legacy.Schema != PartitionResultSchema {
		t.Fatalf("legacy result changed: %s %v", raw, err)
	}
	spec := PartitionResultSpec{Disposition: PartitionResultEmpty,
		ReplayInputDigest: testResultDigest(2), ReplayContentDigest: testResultDigest(3)}
	result, err := BuildPartitionResult(plan, 0, spec)
	if err != nil || result.Schema != PartitionResultSchemaV2 || result.Digest == legacy.Digest {
		t.Fatalf("replay result=%+v %v", result, err)
	}
	root, err := BuildDomainResultRoot(plan, []PartitionResult{result})
	if err != nil {
		t.Fatal(err)
	}
	rootRaw, _ := json.Marshal(root)
	if _, err := DecodeDomainResultRoot(bytes.NewReader(rootRaw), plan); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"input", "content", "schema", "partial"} {
		t.Run(mode, func(t *testing.T) {
			forged := result
			switch mode {
			case "input":
				forged.ReplayInputDigest = testResultDigest(4)
			case "content":
				forged.ReplayContentDigest = testResultDigest(4)
			case "schema":
				forged.Schema = PartitionResultSchema
			case "partial":
				forged.ReplayInputDigest = ""
			}
			if _, err := BuildDomainResultRoot(plan, []PartitionResult{forged}); err == nil {
				t.Fatal("replay binding tampering reached root authority")
			}
		})
	}
	spec.ReplayContentDigest = ""
	if _, err := BuildPartitionResult(plan, 0, spec); err == nil {
		t.Fatal("incomplete replay binding admitted")
	}
}
