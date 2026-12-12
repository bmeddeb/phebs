package store

import (
	"context"
	"fmt"
)

// GetPartitionedExtractionReplayRoot authenticates a retained filesystem root
// against the immutable seal already held by its invisible evidence run.
// Replay holds no retention pin. A collected run simply loses this capability.
func (s *Surreal) GetPartitionedExtractionReplayRoot(ctx context.Context, repository, domain, runID string) (string, string, error) {
	if validateCandidateRepository(repository) != nil || domain == "" || runID == "" {
		return "", "", ErrNotFound
	}
	type reference struct {
		Plan string `json:"partition_plan_digest"`
		Root string `json:"partition_root_digest"`
	}
	results, err := storeQuery[[]reference](ctx, s.accounting, s.db, `
SELECT partition_plan_digest, partition_root_digest FROM $rid
	WHERE run_id = $run AND run_id = record::id(id) AND repo = $repository AND domain = $domain
		AND store_schema_version = $schema AND evidence_format_version = $format
		AND evidence_migration_version = $migration AND retention_quarantined = false
		AND status = 'staged' AND published_key = NONE
		AND partition_sealed = true AND partition_active = false LIMIT 1`, map[string]any{
		"rid": extractionRunID(runID), "run": runID, "repository": repository, "domain": domain,
		"schema": evidenceStoreSchemaVersion, "format": evidenceFormatVersion, "migration": evidenceMigrationVersion,
	}, storeRead())
	if err != nil {
		return "", "", fmt.Errorf("read partition replay seal: %w", err)
	}
	rows := firstDomainRows(results)
	if len(rows) != 1 || !validSHA256Digest(rows[0].Plan) || !validSHA256Digest(rows[0].Root) {
		return "", "", ErrNotFound
	}
	return rows[0].Plan, rows[0].Root, nil
}
