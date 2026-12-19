package store

import (
	"context"
	"errors"
	"strings"

	"github.com/surrealdb/surrealdb.go/pkg/models"
)

// OfflineEvidence receives records in dependency order. The source has
// already passed the same pointer clears as a native offline restore.
type OfflineEvidence struct {
	Runs        func([]OfflineRun) error
	Atoms       func([]EvidenceAtom) error
	Occurrences func([]SnapshotEvidence) error
	Assertions  func([]Assertion) error
	Chunks      func([]EvidenceChunkAccounting) error
	Attempts    func([]ExtractionAttempt) error
	Outcomes    func([]ExtractionDomainOutcome) error
	Proofs      func([]ProofBundleRecord) error
	Pins        func([]OfflinePin) error
	Intents     func([]TypedIndexIntent) error
}
type OfflineRun struct {
	ExtractionRun
	Root                      string
	Facts, Rows, Refs, Chunks int64
}
type OfflinePin struct {
	RunID string
	Owner string
}
type sourceRun struct {
	RecID *models.RecordID `json:"id"`
	RunID string           `json:"run_id"`
	ExtractionRun
	Root        string `json:"partition_root_digest"`
	Facts       int64  `json:"staged_fact_count"`
	Rows        int64  `json:"staged_row_count"`
	Refs        int64  `json:"staged_reference_count"`
	Chunks      int64  `json:"staged_chunk_count"`
	Quarantined bool   `json:"retention_quarantined"`
}
type sourceAtom struct {
	RecID *models.RecordID `json:"id"`
	EvidenceAtom
}
type sourceOccurrence struct {
	RecID *models.RecordID `json:"id"`
	SnapshotEvidence
}
type sourceChunk struct {
	RecID *models.RecordID `json:"id"`
	EvidenceChunkAccounting
}
type sourceAttempt struct {
	RecID *models.RecordID `json:"id"`
	ExtractionAttempt
}
type sourcePin struct {
	RecID *models.RecordID `json:"id"`
	RunID string           `json:"run_id"`
	Owner string           `json:"kind"`
}
type sourceIntent struct {
	RecID      *models.RecordID `json:"id"`
	Repository string           `json:"repository"`
	Body       string           `json:"body"`
}

func (s *Surreal) VisitOfflineEvidence(ctx context.Context, w OfflineEvidence) error {
	if err := offlinePages(ctx, s, "extraction_run", func(r sourceRun) *models.RecordID { return r.RecID }, func(r sourceRun, id string) (OfflineRun, error) {
		run := r.ExtractionRun
		run.ID = id
		switch {
		case r.RunID != id:
			return OfflineRun{}, errors.New("run identity mismatch")
		case r.Quarantined:
			return OfflineRun{}, errors.New("retention quarantine")
		case run.Scope().Validate() != nil:
			return OfflineRun{}, errors.New("invalid extraction scope")
		case run.PartitionSealed && (run.Status != "staged" || !validSHA256Digest(r.Root)):
			return OfflineRun{}, errors.New("invalid sealed status or root digest")
		}
		run.PartitionActive = false
		return OfflineRun{run, r.Root, r.Facts, r.Rows, r.Refs, r.Chunks}, nil
	}, w.Runs); err != nil {
		return err
	}
	if err := offlinePages(ctx, s, "evidence_atom", func(r sourceAtom) *models.RecordID { return r.RecID }, func(r sourceAtom, id string) (EvidenceAtom, error) {
		if r.ID != id || ComputeAtomID(r.EvidenceAtom) != id {
			return EvidenceAtom{}, errOfflineRow
		}
		return r.EvidenceAtom, nil
	}, w.Atoms); err != nil {
		return err
	}
	if err := offlinePages(ctx, s, "snapshot_evidence", func(r sourceOccurrence) *models.RecordID { return r.RecID }, func(r sourceOccurrence, id string) (SnapshotEvidence, error) {
		if ComputeSnapshotEvidenceID(r.SnapshotEvidence) != r.ID || snapshotEvidenceRecordID(r.RunID, r.ID).ID != id {
			return SnapshotEvidence{}, errOfflineRow
		}
		return r.SnapshotEvidence, nil
	}, w.Occurrences); err != nil {
		return err
	}
	if err := offlinePages(ctx, s, "assertion", func(r assertionRec) *models.RecordID { return r.RecID }, func(r assertionRec, id string) (Assertion, error) {
		a := r.assertion()
		if ComputeAssertionID(a) != a.ID || assertionRecordID(a.RunID, a.ID).ID != id {
			return Assertion{}, errOfflineRow
		}
		return a, nil
	}, w.Assertions); err != nil {
		return err
	}
	if err := offlinePages(ctx, s, "evidence_chunk", func(r sourceChunk) *models.RecordID { return r.RecID }, func(r sourceChunk, id string) (EvidenceChunkAccounting, error) {
		if evidenceChunkRecordID(r.RunID, r.ChunkID).ID != id {
			return EvidenceChunkAccounting{}, errOfflineRow
		}
		return r.EvidenceChunkAccounting, nil
	}, w.Chunks); err != nil {
		return err
	}
	if err := offlinePages(ctx, s, "extraction_attempt", func(r sourceAttempt) *models.RecordID { return r.RecID }, func(r sourceAttempt, id string) (ExtractionAttempt, error) {
		a := r.ExtractionAttempt
		scope := ExtractionScope{Repository: a.Repo, Domain: a.Domain, Commit: a.Commit, UnitDigest: a.UnitDigest}
		if extractionAttemptID(scope).ID != id {
			return ExtractionAttempt{}, errOfflineRow
		}
		return a, nil
	}, w.Attempts); err != nil {
		return err
	}
	if err := offlinePages(ctx, s, "extraction_domain_outcome", func(r extractionDomainOutcomeRec) *models.RecordID { return r.RecID }, func(r extractionDomainOutcomeRec, id string) (ExtractionDomainOutcome, error) {
		o := r.outcome()
		if extractionDomainOutcomeID(r.Repo, r.Domain).ID != id {
			return ExtractionDomainOutcome{}, errOfflineRow
		}
		return o, o.Validate()
	}, w.Outcomes); err != nil {
		return err
	}
	if err := offlinePages(ctx, s, "proof_bundle", func(r proofBundleRec) *models.RecordID { return r.RecID }, func(r proofBundleRec, id string) (ProofBundleRecord, error) {
		b := r.bundle()
		if b.ID != id {
			return ProofBundleRecord{}, errOfflineRow
		}
		return b, b.Validate()
	}, w.Proofs); err != nil {
		return err
	}
	if err := offlinePages(ctx, s, "evidence_pin", func(r sourcePin) *models.RecordID { return r.RecID }, func(r sourcePin, id string) (OfflinePin, error) {
		if r.Owner == "" || strings.TrimSpace(r.Owner) != r.Owner || evidencePinRecordID(r.RunID, r.Owner).ID != id {
			return OfflinePin{}, errOfflineRow
		}
		return OfflinePin{r.RunID, r.Owner}, nil
	}, w.Pins); err != nil {
		return err
	}
	return offlinePages(ctx, s, "typed_index_intent", func(r sourceIntent) *models.RecordID { return r.RecID }, func(r sourceIntent, id string) (TypedIndexIntent, error) {
		if typedID("typed_index_intent", r.Repository).ID != id {
			return TypedIndexIntent{}, errOfflineRow
		}
		intent, _, err := DecodeTypedIndexIntent(ctx, r.Repository, r.Body)
		intent.Desired, intent.Canceled, intent.RestoreRequired = "", false, true
		return intent, err
	}, w.Intents)
}
