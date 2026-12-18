package store

import (
	"context"

	"github.com/bmeddeb/phebs/internal/typedindex"
)

// TypedExecutorStore is the scheduler and custody boundary of the typed
// executor. Execution uses the same persistence owner as its work queue.
type TypedExecutorStore interface {
	TypedExecutionStore
	BeginTypedIndexRetirement(ctx context.Context, selection TypedIndexRetirement) error
	CollectDrainedTypedIndexControlsBatch(ctx context.Context, c TypedIndexCollection, drainedAttempts []string) (TypedIndexCollectionBatch, error)
	ExpireDrainedTypedIndexTombstone(ctx context.Context, selected TypedIndexTombstoneExpiry) error
	InspectTypedIndexCollection(ctx context.Context, root string) (TypedIndexCollection, error)
	InspectTypedIndexTombstoneExpiry(ctx context.Context, root string) (TypedIndexTombstoneExpiry, error)
	ScanTypedIndexRoots(ctx context.Context, after string, limit int) (TypedIndexControlPage, error)
}

// TypedExecutionStore supports execution and the full startup custody census.
// Destructive retention requires the additional TypedExecutorStore methods.
type TypedExecutionStore interface {
	GenerationSchedulerStore
	AcquireFreshTypedIndexGrowth(ctx context.Context, chunk GenerationChunk, spec TypedIndexGrowthSpec, d TypedIndexDisposition) (TypedIndexGrowth, error)
	AdvanceTypedIndex(ctx context.Context, chunk GenerationChunk, expected TypedIndexStage) error
	BeginTypedIndex(ctx context.Context, chunk GenerationChunk) (TypedIndexWork, error)
	CompleteTypedIndexCheck(ctx context.Context, chunk GenerationChunk, bundle typedindex.Bundle) (typedindex.CheckedSummary, error)
	FailTypedIndex(ctx context.Context, chunk GenerationChunk, reason typedindex.Refusal) error
	GetTypedIndexGrowth(ctx context.Context) (TypedIndexGrowth, error)
	GetTypedIndexIntent(ctx context.Context, repository string) (TypedIndexIntent, error)
	InspectTypedIndexAttempt(ctx context.Context, digest string) (TypedIndexAttemptInspection, error)
	InspectTypedIndexControlRelations(ctx context.Context, kind TypedIndexControlKind, key string) error
	InspectTypedIndexDisposition(ctx context.Context, chunk GenerationChunk) (TypedIndexDisposition, error)
	InspectTypedIndexGrowthRelease(ctx context.Context, attempt string) (TypedIndexGrowthRelease, error)
	InspectTypedIndexRetainedLimits(ctx context.Context, repository, root string) error
	InspectTypedIndexRetirement(ctx context.Context, root string) (TypedIndexRetirement, error)
	PublishTypedIndexReplacement(ctx context.Context, chunk GenerationChunk, expected TypedIndexReplacement, bundle typedindex.Bundle) (typedindex.PublicationPointer, error)
	ReadExpectedTypedIndexCurrent(ctx context.Context, chunk GenerationChunk) (TypedIndexReplacement, error)
	ReleaseTypedIndexGrowth(ctx context.Context, selected TypedIndexGrowthRelease) error
	SaveTypedIndexCustody(ctx context.Context, chunk GenerationChunk, expectedManifest string, next TypedIndexCustody) error
	ScanTypedIndexControls(ctx context.Context, kind TypedIndexControlKind, after string, limit int) (TypedIndexControlPage, error)
	SealTypedIndexPlan(ctx context.Context, chunk GenerationChunk, plan typedindex.PackagePlan) (typedindex.Admission, error)
	TypedIndexSchedule(ctx context.Context, repository string) (GenerationScheduleSpec, error)
}
