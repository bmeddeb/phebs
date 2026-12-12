package extract

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"time"

	"github.com/bmeddeb/phebs/internal/candidate"
	"github.com/bmeddeb/phebs/internal/extract/sdk"
	"github.com/bmeddeb/phebs/internal/extractionpublication"
	"github.com/bmeddeb/phebs/internal/pipelinerefusal"
	"github.com/bmeddeb/phebs/internal/store"
)

// partitionFailureDiagnostics retains the private error chain at the partition
// boundary for bounded diagnostics reruns (T47.2b); absent by default, it
// changes no classification, retry, or refusal behavior.
var partitionFailureDiagnostics = os.Getenv("PHEBS_PARTITION_FAILURE_DIAGNOSTICS") == "1"

// partitionFailureDiagnosticLimit bounds one retained chain so a store
// diagnostic embedded in an error cannot grow the serve log without limit.
const partitionFailureDiagnosticLimit = 2048

// EvidencePartitionExecutor is the production T40.7 staging adapter. The
// supplied corpus is already restricted by the source owner to one T40.8
// partition; this adapter independently inventories that capability, runs the
// matching pure extractor, validates every emitted fact, and appends only
// content-addressed, policy-bound 256- or 169-fact chunks under the caller's invisible run.
type EvidencePartitionExecutor struct {
	Evidence   store.EvidenceStore
	Extractors []Extractor
	// StoreAccounting selects only plans carrying the versioned 169-fact policy.
	StoreAccounting bool
	// TypedScopeReservations selects only plans carrying the corrected
	// typed-scope reservation policy identity; adjusted Reservation shares
	// alone never satisfy the gate.
	TypedScopeReservations bool
	// ImplementationRevisions selects only plans carrying the admitted
	// extractors' implementation-revision layer (PHEBS-37); empty when none.
	ImplementationRevisions string
	// SourceOutcomeRoot opts grpc-caller into private, non-authoritative receipts.
	SourceOutcomeRoot string
}

func (executor *EvidencePartitionExecutor) ExecutePartition(
	ctx context.Context,
	plan candidate.DomainResultPlan,
	ordinal int,
	lease extractionpublication.PartitionLease,
	runID string,
) (candidate.PartitionResultSpec, error) {
	return executor.executePartition(ctx, plan, ordinal, lease, runID, nil)
}

func (executor *EvidencePartitionExecutor) executePartition(
	ctx context.Context,
	plan candidate.DomainResultPlan,
	ordinal int,
	lease extractionpublication.PartitionLease,
	runID string,
	replay *partitionReplayExecution,
) (result candidate.PartitionResultSpec, resultErr error) {
	allowTerminalResult := false
	defer func() {
		if resultErr == nil || !allowTerminalResult || result.Disposition != "" {
			return
		}
		disposition, _ := classifyDomainOutcome(resultErr)
		if disposition != store.DomainOutcomeTerminalGenerationRefusal {
			return
		}
		result = candidate.PartitionResultSpec{
			Disposition: candidate.PartitionResultTerminalRefusal,
			Reason:      partitionRefusalReason(resultErr),
		}
		if !store.IsTerminal(resultErr) {
			resultErr = store.WithTerminal(resultErr)
		}
	}()
	if executor == nil || executor.Evidence == nil || lease == nil || runID == "" ||
		ordinal < 0 || ordinal >= len(plan.Expected) {
		return candidate.PartitionResultSpec{}, errors.New("partition executor configuration is invalid")
	}
	accounting, ok := executor.Evidence.(store.EvidenceChunkAccountingStore)
	if !ok {
		return candidate.PartitionResultSpec{}, errors.New("partition executor requires exact chunk accounting")
	}
	if err := candidate.ValidateDomainResultPlanControl(plan); err != nil {
		return candidate.PartitionResultSpec{}, err
	}
	policy, err := candidate.ExtractionPolicyDigest(
		plan.CandidatePolicyDigest, executor.StoreAccounting, executor.TypedScopeReservations,
		executor.ImplementationRevisions,
	)
	if err != nil || policy != plan.ExtractionPolicyDigest {
		return candidate.PartitionResultSpec{}, errors.Join(err, extractionpublication.ErrStale)
	}
	chunkSize := evidenceChunkSize
	if executor.StoreAccounting {
		chunkSize = candidate.AccountedEvidenceChunkFacts
	}
	extractor, err := executor.extractor(plan.Domain, plan.ExtractorVersion)
	if err != nil {
		return candidate.PartitionResultSpec{}, err
	}
	corpus := lease.Corpus()
	typed := lease.TypedInput()
	if corpus == nil || corpus.RepoName() != plan.Repository ||
		lease.CandidateRecords() != plan.Expected[ordinal].SourceEnd-plan.Expected[ordinal].SourceStart {
		return candidate.PartitionResultSpec{}, errors.New("partition lease crosses its planned source range")
	}
	if lease.TypedSourceRecords() < 0 ||
		(typed == nil && lease.TypedSourceRecords() != 0) ||
		(typed != nil && lease.TypedSourceRecords() > candidate.PartitionMaxTypedScopeRecords) {
		return candidate.PartitionResultSpec{}, errors.New("partition lease has an invalid typed source scope")
	}
	reservation := plan.Expected[ordinal].Reservation
	if lease.MemberBytes() < 0 || lease.Members() < 0 ||
		lease.MemberBytes() > reservation.MemberBytes || lease.Members() > reservation.Members {
		return candidate.PartitionResultSpec{}, errors.New("partition lease exceeds its member reservation")
	}
	allowTerminalResult = true
	verified := newVerifiedCorpus(corpus)
	verified.partitionScope = true
	verified.typedPartition = typed != nil
	operation := &domainOperationRecorder{now: time.Now}
	candidatePredicate := extractor.extractor.Candidate
	if typed != nil {
		candidatePredicate = func(string) bool { return false }
	}
	if err := verified.Inventory(ctx, candidatePredicate); err != nil {
		return candidate.PartitionResultSpec{}, partitionBoundaryFailure(
			ctx, err, pipelinerefusal.StageDomainInventory,
		)
	}
	if typed != nil {
		documentScope, ok := corpus.(sdk.SCIPDocumentScope)
		if !ok {
			return candidate.PartitionResultSpec{}, partitionBoundaryFailure(
				ctx, errors.New("typed partition corpus has no admitted document scope"),
				pipelinerefusal.StageDomainInventory,
			)
		}
		verified.mu.Lock()
		verified.typedInput = treeRecord{
			path: typed.Path, oid: typed.ObjectID, size: typed.DeclaredBytes,
		}
		verified.typedInputKind = typed.Kind
		verified.typedInputPresent = typed.Present
		verified.manifestBound = true
		verified.scoped = true
		verified.pathInScope = documentScope.SCIPDocumentInScope
		verified.mu.Unlock()
	}
	if verified.corpusFileCount != lease.CandidateRecords()+lease.TypedSourceRecords() {
		return candidate.PartitionResultSpec{}, partitionBoundaryFailure(
			ctx, errors.New("partition corpus inventory disagrees with its source range"),
			pipelinerefusal.StageDomainInventory,
		)
	}
	maxFacts := minInt64(
		reservation.Facts,
		reservation.References,
		reservation.Rows/2,
		maxFactsPerRun,
	)
	sink := newRunSinkWithChunkSize(
		ctx, executor.Evidence, runID, corpus.RepoName(), corpus.Commit(),
		plan.ExtractorVersion, verified, operation, int(minInt64(reservation.Rows, math.MaxInt)), chunkSize,
	)
	sink.accounting = accounting
	sink.maxFacts = int(maxFacts)
	sink.maxReferences = reservation.References
	sink.maxCanonical = reservation.CanonicalBytes
	sink.maxEncoded = reservation.EncodedBytes
	sink.chunkNamespace = plan.Digest + ":" + fmt.Sprint(ordinal)
	defer func() {
		sink.Close()
		verified.Close()
	}()
	var outcomes *partitionSourceOutcomes
	if executor.SourceOutcomeRoot != "" && plan.Domain == "grpc-caller" {
		outcomes, err = beginPartitionSourceOutcomes(executor.SourceOutcomeRoot, verified, plan, ordinal, runID)
		if err != nil {
			return candidate.PartitionResultSpec{}, partitionBoundaryFailure(ctx, err, pipelinerefusal.StageExtractorExecution)
		}
		defer outcomes.close()
		ctx = sdk.WithSourceOutcomes(ctx, outcomes.append)
	}
	var coverage sdk.Coverage
	var extractErr error
	replayable, ok := extractor.extractor.(sdk.PartitionReplayable)
	if replay != nil && ok && replayable.PartitionReplayable() && executor.SourceOutcomeRoot == "" {
		coverage, extractErr = executePartitionReplay(ctx, extractor.extractor, verified, sink.Emit,
			replay, extractionpublication.PartitionReplayByteLimit(plan, ordinal))
	} else {
		coverage, extractErr = callExtractor(ctx, extractor.extractor, verified, sink.Emit)
	}
	if extractErr != nil {
		if sinkErr := sink.failure(); sinkErr != nil {
			return candidate.PartitionResultSpec{}, partitionBoundaryFailure(
				ctx, errors.Join(extractErr, sinkErr), pipelinerefusal.StageEvidenceStaging,
			)
		}
		return candidate.PartitionResultSpec{}, partitionBoundaryFailure(
			ctx, extractErr, pipelinerefusal.StageExtractorExecution,
		)
	}
	if err := sink.Finish(); err != nil {
		return candidate.PartitionResultSpec{}, partitionBoundaryFailure(
			ctx, err, pipelinerefusal.StageEvidenceStaging,
		)
	}
	stats, err := verified.Stats()
	if err != nil {
		return candidate.PartitionResultSpec{}, partitionBoundaryFailure(
			ctx, err, pipelinerefusal.StageExtractorExecution,
		)
	}
	if len(coverage.Failures) != 0 || coverage.UnresolvedCount != sink.unresolvedCount ||
		(typed != nil && (stats.readFileCount < 1 ||
			stats.readFileCount > lease.TypedSourceRecords()+1)) {
		return candidate.PartitionResultSpec{}, partitionBoundaryFailure(
			ctx, errors.New("partition extractor returned incomplete coverage"),
			pipelinerefusal.StageExtractorExecution,
		)
	}
	totals := candidate.DomainResultTotals{
		Facts: int64(sink.factCount), Rows: int64(sink.stagedRows),
		References:     int64(sink.stagedReferences),
		CanonicalBytes: sink.canonicalBytes, EncodedBytes: sink.encodedBytes,
		MemberBytes: lease.MemberBytes(), Members: lease.Members(),
	}
	if totals == (candidate.DomainResultTotals{}) {
		result = candidate.PartitionResultSpec{Disposition: candidate.PartitionResultEmpty}
	} else {
		result = candidate.PartitionResultSpec{
			Disposition: candidate.PartitionResultSuccess, Totals: totals,
			ContentDigest: partitionContentDigest(sink.stagedChunkIDs),
		}
	}
	if outcomes != nil {
		if err := outcomes.finish(ctx, plan, ordinal, result); err != nil {
			return candidate.PartitionResultSpec{}, partitionBoundaryFailure(ctx, err, pipelinerefusal.StageExtractorExecution)
		}
	}
	return result, nil
}

func deterministicPartitionFailure(ctx context.Context, err error) error {
	if err == nil || ctx.Err() != nil || errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) || store.IsTerminal(err) {
		return err
	}
	return store.WithTerminal(err)
}

// partitionBoundaryFailure closes deterministic partition failures at the
// production stage that owns them. Context cancellation remains scheduler-
// retryable and deliberately carries no terminal refusal receipt.
func partitionBoundaryFailure(
	ctx context.Context,
	err error,
	stage pipelinerefusal.Stage,
) error {
	failure := deterministicPartitionFailure(ctx, err)
	if failure == nil || ctx.Err() != nil || errors.Is(failure, context.Canceled) ||
		errors.Is(failure, context.DeadlineExceeded) {
		return failure
	}
	if partitionFailureDiagnostics {
		// Log before the refusal receipt closes over the raw chain: the receipt
		// projection deliberately keeps child diagnostics out of the durable
		// job error, which is why run c retained classification=unknown only.
		chain := failure.Error()
		if len(chain) > partitionFailureDiagnosticLimit {
			chain = chain[:partitionFailureDiagnosticLimit]
		}
		log.Printf("partition diagnostics: stage=%s failure=%s", stage, chain)
	}
	return extractionBoundaryFailure(failure, stage)
}

// partitionRefusalReason composes the durable result reason from the validated
// refusal receipt so restart and reuse surface the owning stage without
// diagnostics. Closed enums plus the explicit bound keep it within candidate's
// 256-byte control-token budget; anything unvalidated degrades to the
// historical opaque reason.
func partitionRefusalReason(err error) string {
	const fallback = "deterministic_refusal"
	receipt, ok := pipelinerefusal.From(err)
	if !ok || pipelinerefusal.Validate(receipt) != nil {
		return fallback
	}
	reason := fmt.Sprintf(
		"deterministic_refusal:stage=%s:generation=%s:classification=%s:dimension=%s",
		receipt.Stage, receipt.GenerationKind, receipt.Classification, receipt.Dimension,
	)
	if receipt.Classification == pipelinerefusal.ClassificationLimit {
		reason = fmt.Sprintf("%s:observed=%d:limit=%d", reason, receipt.Observed, receipt.Limit)
	}
	if len(reason) > 256 {
		return fallback
	}
	return reason
}

func (executor *EvidencePartitionExecutor) extractor(domain, version string) (registeredExtractor, error) {
	for _, value := range executor.Extractors {
		if value == nil {
			continue
		}
		candidateDomain, candidateVersion, err := extractorMetadata(value)
		if err != nil {
			return registeredExtractor{}, err
		}
		if candidateDomain == domain && candidateVersion == version {
			return registeredExtractor{extractor: value, domain: domain, version: version}, nil
		}
	}
	return registeredExtractor{}, fmt.Errorf("partition extractor %s@%s is not registered", domain, version)
}

func minInt64(values ...int64) int64 {
	result := int64(math.MaxInt64)
	for _, value := range values {
		if value < result {
			result = value
		}
	}
	return result
}

func partitionContentDigest(chunks []string) string {
	hash := sha256.New()
	_, _ = hash.Write([]byte("phebs-extraction-partition-content-v1"))
	_, _ = hash.Write([]byte{0})
	for _, chunk := range chunks {
		_, _ = fmt.Fprintf(hash, "%d:", len(chunk))
		_, _ = hash.Write([]byte(chunk))
	}
	return "sha256:" + hex.EncodeToString(hash.Sum(nil))
}

var _ extractionpublication.Executor = (*EvidencePartitionExecutor)(nil)
