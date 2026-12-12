package extract

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/bmeddeb/phebs/internal/extract/sdk"
	"github.com/bmeddeb/phebs/internal/store"
)

type replayUnitExtractor struct{ unitExtractor }

func (replayUnitExtractor) PartitionReplayable() bool { return true }

func TestPartitionReplayRecorderOverflowDropsOnlyCache(t *testing.T) {
	recorder := &partitionReplayRecorder{limit: 64}
	recorder.append(partitionReplayEvent{Kind: "read", Path: "schema.proto"})
	if recorder.failed || recorder.buffer.Len() == 0 {
		t.Fatal("bounded event was not recorded")
	}
	recorder.append(partitionReplayEvent{Kind: "read", Path: strings.Repeat("a", 64)})
	recorder.append(partitionReplayEvent{Kind: "read", Path: "schema.proto"})
	if !recorder.failed || recorder.buffer.Len() != 0 {
		t.Fatal("overflowed recorder retained a partial stream")
	}
}

func TestPartitionReplayRevalidatesSourcesAndFacts(t *testing.T) {
	plan, content, commit := partitionExecutorPlan(t)
	evidence := newMemoryEvidence()
	calls := 0
	extractor := replayUnitExtractor{unitExtractor{
		domain: plan.Domain, version: plan.ExtractorVersion,
		candidate: func(path string) bool { return strings.HasSuffix(path, ".proto") },
		extract: func(ctx context.Context, corpus sdk.Corpus, emit sdk.Emit) (sdk.Coverage, error) {
			calls++
			blob, err := corpus.Read(ctx, "schema.proto")
			if err != nil {
				return sdk.Coverage{}, err
			}
			return sdk.Coverage{}, emit(sdk.Fact{
				Path: "schema.proto", StartLine: 1, EndLine: 1,
				Atom: sdk.AtomInput{SchemaVersion: "replay-test-v1", BlobDigest: blob.Digest,
					StartByte: 0, EndByte: len(blob.Content) - 1, RuleID: "replay-rule", AdapterConfigDigest: "none", FactFingerprint: "fixture"},
				Assertion: sdk.AssertionInput{Predicate: "DECLARES", Subject: "schema.proto", Object: "Fixture", Tier: store.TierExact, CodeRole: "production"},
			})
		},
	}}
	executor := &EvidencePartitionExecutor{Evidence: evidence, Extractors: []Extractor{extractor}}
	input := "sha256:" + strings.Repeat("a", 64)
	run := func(commit string, prior []byte) ([]byte, bool, error) {
		t.Helper()
		run, err := evidence.BeginExtractionRun(t.Context(), store.ExtractionScope{
			Repository: plan.Repository, Commit: commit, Domain: plan.Domain,
		}, plan.ExtractorVersion)
		if err != nil {
			t.Fatal(err)
		}
		lease := partitionExecutorLease{corpus: partitionExecutorCorpus{
			repository: plan.Repository, commit: commit, path: "schema.proto", content: content,
		}, records: 1, memberBytes: min(20, plan.Expected[0].Reservation.MemberBytes), members: 1}
		_, raw, reused, err := executor.ExecutePartitionReplay(t.Context(), plan, 0, lease, run.ID, input, prior)
		return raw, reused, err
	}
	raw, reused, err := run(commit, nil)
	if err != nil || reused || len(raw) == 0 || calls != 1 {
		t.Fatalf("cold replay cache = %d %t %d %v", len(raw), reused, calls, err)
	}
	newCommit := strings.Repeat("b", 40)
	second, reused, err := run(newCommit, raw)
	if err != nil || !reused || calls != 1 || !bytes.Equal(second, raw) {
		t.Fatalf("replay = %t %d %v", reused, calls, err)
	}
	if len(evidence.batches) != 2 || evidence.batches[1].assocs[0].Commit != newCommit {
		t.Fatal("replay failed to replace source placement")
	}
	for _, mode := range []string{"blob", "missing_read", "trailing", "missing_footer"} {
		t.Run(mode, func(t *testing.T) {
			forged := bytes.Clone(raw)
			switch mode {
			case "blob":
				forged = bytes.ReplaceAll(forged, []byte(`"BlobDigest":"sha256:`), []byte(`"BlobDigest":"invalid:`))
			case "missing_read":
				lines := bytes.Split(forged, []byte("\n"))
				forged = bytes.Join(append(lines[:1], lines[2:]...), []byte("\n"))
			case "trailing":
				forged = append(forged, []byte("{}\n")...)
			case "missing_footer":
				lines := bytes.Split(forged, []byte("\n"))
				forged = bytes.Join(lines[:len(lines)-2], []byte("\n"))
			}
			if _, reused, err := run(strings.Repeat("c", 40), forged); err == nil || reused {
				t.Fatalf("invalid replay completed: %t %v", reused, err)
			}
		})
	}
}
