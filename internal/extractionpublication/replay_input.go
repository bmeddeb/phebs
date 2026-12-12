package extractionpublication

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/bmeddeb/phebs/internal/candidate"
)

// ReplayInputLease names the complete immutable input capability. It excludes
// source-generation placement and commit while retaining every visible blob,
// path, policy, typed-input designation and typed-source scope.
type ReplayInputLease interface {
	ReplayInputDigest() string
}

func (lease *sparseLease) ReplayInputDigest() string { return lease.replayInput }

func partitionReplayInput(ctx context.Context, plan candidate.DomainResultPlan, records []candidate.Record,
	typed *candidate.SparseTypedInput, scope *candidate.SparseTypedSourceScope, domainTyped bool,
) (string, error) {
	var scopeDigest string
	if scope != nil {
		summary, err := scope.Summary(ctx)
		if err != nil {
			return "", err
		}
		scopeDigest = summary.ContentDigest
	}
	value := struct {
		Schema, Repository, Domain, Version, Extractor, CandidatePolicy, ExtractionPolicy, Plane string
		DomainTyped                                                                              bool
		Typed                                                                                    *candidate.SparseTypedInput
		TypedScope                                                                               string
		Records                                                                                  int
	}{
		Schema: "phebs-partition-replay-input-v1", Repository: plan.Repository,
		Domain: plan.Domain, Version: plan.Version, Extractor: plan.ExtractorVersion,
		CandidatePolicy: plan.CandidatePolicyDigest, ExtractionPolicy: plan.ExtractionPolicyDigest,
		Plane: string(plan.Plane), DomainTyped: domainTyped, Typed: typed,
		TypedScope: scopeDigest, Records: len(records),
	}
	hash := sha256.New()
	encoder := json.NewEncoder(hash)
	if err := encoder.Encode(value); err != nil {
		return "", err
	}
	for _, record := range records {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if err := encoder.Encode(record); err != nil {
			return "", err
		}
	}
	return "sha256:" + hex.EncodeToString(hash.Sum(nil)), nil
}
