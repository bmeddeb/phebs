package main

import (
	"context"

	"github.com/bmeddeb/phebs/internal/callerexecute"
	"github.com/bmeddeb/phebs/internal/extractionpublication"
	"github.com/bmeddeb/phebs/internal/lifecycle"
	"github.com/bmeddeb/phebs/internal/relationshippublication"
	"github.com/bmeddeb/phebs/internal/resolvermaterialize"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
)

var _ serviceRuntimeStore = (*postgres.Store)(nil)
var _ serveStore = (*postgres.Store)(nil)

// Only the composition root needs all capabilities. Workers and handlers
// continue to take their own smaller interfaces.
type serveStore interface {
	store.Store
	Probe(context.Context) error
	store.JobHistoryStore

	store.AuthStore
	store.AnalyticsStore
	store.AuditStore
	store.PermissionStore

	store.ProofBundleStore
	store.ProofBundleRetentionStore
	store.EvidenceStore
	store.EvidenceChunkAccountingStore
	store.PartitionedExtractionRunStore
	store.CandidateManifestPublicationStore
	store.CandidateControlOutcomeStore
	store.CallerJobProjectionStore
	store.CallerLeafStore
	callerexecute.PublicationReconcileStore
	extractionpublication.ReplayRootStore
	resolvermaterialize.Store

	store.RetentionStatusStore
	store.DerivedRetentionStore
	lifecycle.JobStore
	lifecycle.CatalogStore
	lifecycle.CatalogV3Store
	lifecycle.CursorStore
	lifecycle.GenerationScheduleStore
	relationshippublication.LifecyclePinStoreV3
	RetireCurrentGenerationSchedule(context.Context, store.GenerationSchedule) error

	store.TypedExecutorStore
	typedInstallationStore
	store.ServiceCatalogV3CandidateStore
	store.ServiceCatalogV3RelationshipReferenceStore
	RepairServiceCatalogV3Startup(context.Context) (store.ServiceCatalogV3StartupReport, error)
	relationshippublication.RuntimeStore
	serviceRuntimeStore
	typedNavigationStore
	selectorCleanupStore
	finalAuthorityStore

	// UpdateLocalConfigDigest lets an accepted configuration reload republish
	// the digest online backup binds to; only the supervised local store has it.
	UpdateLocalConfigDigest(configSHA256 string) error
}

func openLocalServeStore(ctx context.Context, dataDir, digest string, bounded bool) (serveStore, error) {
	open := store.OpenLocalWithConfig
	if bounded {
		open = store.OpenLocalWithConfigAndBoundedJobClaims
	}
	s, err := open(ctx, dataDir, digest)
	if err != nil {
		return nil, err
	}
	return s, nil
}
