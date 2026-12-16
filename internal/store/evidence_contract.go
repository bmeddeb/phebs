package store

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// PreparedEvidenceChunk carries the same normalized rows used to compute
// the durable receipt. Timestamps do not participate in replay identity.
type PreparedEvidenceChunk struct {
	Atoms       []EvidenceAtom
	Occurrences []SnapshotEvidence
	Assertions  []Assertion
	Accounting  EvidenceChunkAccounting
}

const MaxEvidenceIdentityBytes = maxEvidenceIdentityBytes
const MaxEvidenceOccurrences = maxEvidenceOccurrences
const EvidenceSweepBatch = evidenceSweepRowBatchSize

func (s ExtractionScope) Validate() error { return validateExtractionScope(s) }

func (s ExtractionScope) PublicationKey() string { return publishedKey(s) }

func (r ExtractionRun) Scope() ExtractionScope { return scopeForRun(&r) }

func (r ExtractionRun) ValidateCoverage(c CoverageManifest) error {
	return validatePublishedCoverage(c, &r)
}

func (o ExtractionDomainOutcome) Prepare() (ExtractionDomainOutcome, error) {
	return prepareExtractionDomainOutcome(o)
}

func (q ReverseAssertionQuery) Normalize() (ReverseAssertionQuery, int, error) {
	return normalizeReverseAssertionQuery(q)
}

func (p PartitionedAssertionAuthority) PageLimit(q AssertionQuery) (int, error) {
	return validatePartitionedAssertionQuery(q, p)
}

func (p PartitionedExtractionDomain) Disposition() string { return partitionedRootDisposition(p.Root) }

func (p PartitionedExtractionDomain) SamePublication(other PartitionedExtractionDomain) bool {
	return samePartitionedDomain(p, other)
}

func (r ExtractionRun) EvidenceLimits() PartitionedExtractionRunLimits {
	if r.PartitionPlanDigest != "" {
		return PartitionedExtractionRunLimits{Facts: r.PartitionFactLimit, Rows: r.PartitionRowLimit, References: r.PartitionReferenceLimit}
	}
	return PartitionedExtractionRunLimits{Facts: maxEvidenceFactsPerRun, Rows: maxEvidenceRowsPerRun, References: maxEvidenceReferenceEdges}
}

func (r ExtractionRun) ValidateStaging() error {
	if err := r.Scope().Validate(); err != nil {
		return err
	}
	if strings.TrimSpace(r.Extractor) == "" || !utf8.ValidString(r.Extractor) || len(r.Extractor) > maxEvidenceIdentityBytes {
		return errors.New("invalid evidence extractor")
	}
	if r.PartitionActive && (!validSHA256Digest(r.PartitionPlanDigest) || !validSHA256Digest(r.PartitionCandidateDigest) || !validPartitionedPlanSchema(r.PartitionPlanSchema) || r.EvidenceLimits().validate(r.Domain, r.PartitionPlanSchema) != nil) {
		return errors.New("invalid partition run authority")
	}
	return nil
}

func (r ExtractionRun) PrepareChunk(id string, facts int, atoms []EvidenceAtom, assocs []SnapshotEvidence, asserts []Assertion) (PreparedEvidenceChunk, error) {
	var out PreparedEvidenceChunk
	if id != "" || facts != -1 {
		if !validSHA256Digest(id) || facts <= 0 || facts > maxEvidenceFactsPerChunk || len(atoms) != facts || len(assocs) != facts || len(asserts) != facts {
			return out, errors.New("invalid evidence chunk identity or cardinality")
		}
	}
	rows, err := prepareEvidenceRows(&r, atoms, assocs, asserts, time.Now().UTC(), &out)
	if err != nil {
		return PreparedEvidenceChunk{}, err
	}
	digest, err := evidenceBatchDigest(rows)
	if err != nil {
		return PreparedEvidenceChunk{}, err
	}
	if id == "" {
		id = digest
		facts = max(len(out.Occurrences), len(out.Assertions))
	}
	out.Accounting = EvidenceChunkAccounting{RunID: r.ID, ChunkID: id, ContentDigest: digest, FactCount: int64(facts)}
	return out, nil
}

// MergeEvidence combines repeated claims across chunks without allowing
// provenance to change tier, direction or meaning.
func (a *Assertion) MergeEvidence(old Assertion) error {
	if old.ID != a.ID || old.RunID != a.RunID || old.Tier != a.Tier || old.CodeRole != a.CodeRole || old.Detail != a.Detail {
		return ErrConflict
	}
	a.Supporting = mergeAtomRefs(old.Supporting, a.Supporting)
	a.Contradicting = mergeAtomRefs(old.Contradicting, a.Contradicting)
	if atomRefsOverlap(a.Supporting, a.Contradicting) {
		return ErrConflict
	}
	return nil
}

func (r EvidenceChunkAccounting) Valid(run, chunk string) bool {
	return r.RunID == run && r.ChunkID == chunk && validSHA256Digest(chunk) && validSHA256Digest(r.ContentDigest) && r.FactCount > 0 &&
		r.RowDelta >= 0 && r.ReferenceDelta >= 0 && r.RowDelta <= maxEvidenceRowsPerRun && r.ReferenceDelta <= maxEvidenceReferenceEdges
}

func (r PartitionedExtractionDomainReference) Valid(repo, domain string) bool {
	return r.Schema == PartitionedExtractionDomainSchema && r.Repository == repo && r.Domain == domain &&
		r.RunID != "" && len(r.RunID) <= maxEvidenceIdentityBytes && validSHA256Digest(r.PlanDigest) && validSHA256Digest(r.RootDigest) &&
		validSHA256Digest(r.CandidateDigest) && validSHA256Digest(r.SourceDigest) && validSHA256Digest(r.ObservationDigest) && len(r.Disposition) <= 64
}
