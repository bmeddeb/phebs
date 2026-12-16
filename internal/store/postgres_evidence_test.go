//go:build postgresintegration

package store_test

import "testing"

func TestPostgresEvidenceReplay(t *testing.T) {
	open := postgresFixture(t, "phebs_evidence")
	checkEvidenceReplay(t, func() evidenceContract { return open() })
}

func TestPostgresEvidenceContract(t *testing.T) {
	for _, tc := range []struct {
		name  string
		check func(*testing.T, evidenceContract)
	}{
		{"reverse", checkEvidenceReversePages},
		{"merge", checkEvidenceMergesMultipleAtomsForOneSemanticAssertion},
		{"atom", checkEvidenceAtomDedupAcrossRepos},
		{"staged", checkEvidenceStagedRunsInvisibleAndAtomicPublish},
		{"pin", checkEvidencePinBlocksSweep},
		{"batch", checkEvidenceBatchValidationIdempotencyAndResolution},
		{"guard", checkEvidencePublishGuardsRepositoryRevisionAndDeletion},
		{"race", checkEvidenceConcurrentPublishLeavesOneVisibleRun},
		{"delete", checkEvidenceDeleteRetiresRunsAndPreservesPins},
		{"sweep", checkEvidenceAbortAndSweepAreBounded},
		{"replacement", checkExtractionAttemptSurvivesFailedReplacementSweep},
		{"stale", checkExtractionAttemptMarksSweptStagedRunAborted},
		{"occurrence", checkEvidenceOccurrenceResolutionBoundary},
		{"lifecycle", checkExtractionDomainOutcomePublicationAndLatestOnlyLifecycle},
		{"downgrade", checkExtractionDomainOutcomeRejectsPublishedAndOwnerDowngrades},
		{"retired", checkExtractionDomainOutcomeRejectsRetiredAttemptWriter},
		{"repair", checkCandidateControlTerminalRepairAdvancesSameDigestAndClearsOutcome},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.check(t, postgresFixture(t, "phebs_ev_"+tc.name)()) })
	}
}
