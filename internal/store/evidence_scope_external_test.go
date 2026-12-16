package store_test

import (
	"context"

	"github.com/bmeddeb/phebs/internal/store"
)

type evidenceContract interface {
	store.Store
	store.EvidenceStore
	ListJobs(context.Context, store.JobKind, store.JobStatus) ([]store.Job, error)
	store.CandidateManifestPublicationStore
	store.ResolverCatalogPublicationStore
	store.CandidateControlOutcomeStore
	store.EvidenceChunkAccountingStore
	store.PartitionedEvidenceStore
	store.PartitionedExtractionRunStore
	ReleaseOneUnrootedPartitionRun(context.Context) (bool, error)
}

func beginExtractionRun(
	s evidenceContract,
	ctx context.Context,
	repo, commit, domain, extractor string,
) (*store.ExtractionRun, error) {
	return s.BeginExtractionRun(ctx, store.ExtractionScope{
		Repository: repo,
		Commit:     commit,
		Domain:     domain,
	}, extractor)
}

func currentExtractionScope(
	ctx context.Context,
	s evidenceContract,
	repo, domain string,
) (store.ExtractionScope, error) {
	stored, err := s.GetRepo(ctx, repo)
	if err != nil {
		return store.ExtractionScope{}, err
	}
	scope := store.ExtractionScope{
		Repository: repo,
		Commit:     stored.IndexedCommitHash,
		Domain:     domain,
	}
	if stored.IndexedAnalysisUnit != nil {
		scope.UnitDigest = stored.IndexedAnalysisUnit.Digest
	}
	return scope, nil
}

func latestPublishedRun(
	s evidenceContract,
	ctx context.Context,
	repo, domain string,
) (*store.ExtractionRun, error) {
	scope, err := currentExtractionScope(ctx, s, repo, domain)
	if err != nil {
		return nil, err
	}
	return s.LatestPublishedRun(ctx, scope)
}

func latestExtractionAttempt(
	s evidenceContract,
	ctx context.Context,
	repo, domain string,
) (*store.ExtractionAttempt, error) {
	scope, err := currentExtractionScope(ctx, s, repo, domain)
	if err != nil {
		return nil, err
	}
	return s.LatestExtractionAttempt(ctx, scope)
}
