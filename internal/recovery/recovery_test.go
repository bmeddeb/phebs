package recovery_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/analysisunit"
	"github.com/bmeddeb/phebs/internal/callerleaf"
	"github.com/bmeddeb/phebs/internal/callerpublication"
	"github.com/bmeddeb/phebs/internal/candidate"
	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/downstreamauthority"
	"github.com/bmeddeb/phebs/internal/focusedindex"
	"github.com/bmeddeb/phebs/internal/indexer"
	"github.com/bmeddeb/phebs/internal/kafkatopicposting"
	"github.com/bmeddeb/phebs/internal/observationpublication"
	"github.com/bmeddeb/phebs/internal/recovery"
	"github.com/bmeddeb/phebs/internal/relationshippublication"
	"github.com/bmeddeb/phebs/internal/resolvercatalog"
	"github.com/bmeddeb/phebs/internal/resolvernamespace"
	"github.com/bmeddeb/phebs/internal/rpccallerposting"
	"github.com/bmeddeb/phebs/internal/servicecatalog"
	"github.com/bmeddeb/phebs/internal/servicecatalogv3"
	"github.com/bmeddeb/phebs/internal/sourceobservation"
	"github.com/bmeddeb/phebs/internal/store"
	phebssync "github.com/bmeddeb/phebs/internal/sync"
)

func TestLiveBackupRestoreAndStartupExactSearchRecovery(t *testing.T) {
	if _, err := exec.LookPath("surreal"); err != nil {
		t.Skip("surreal binary not installed")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	backupDir := filepath.Join(root, "backup")
	origin := makeOrigin(t, root)
	configBytes := []byte(fmt.Sprintf(`server:
  data_dir: %s
sync:
  poll_interval: 10ms
connections:
  - name: recovery-fixture
    type: git
    url: file://%s
`, dataDir, origin))
	cfg, err := config.Parse(configBytes)
	if err != nil {
		t.Fatal(err)
	}
	bin := zoektBinary(t)

	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := store.OpenLocalWithConfig(ctx, dataDir, recovery.ConfigDigest(configBytes))
	if err != nil {
		t.Fatal(err)
	}
	storeClosed := false
	t.Cleanup(func() {
		if !storeClosed {
			_ = st.Close(context.Background())
		}
	})
	names, err := phebssync.SyncConnection(ctx, st, dataDir, cfg.Connections[0], nil)
	if err != nil || len(names) != 1 {
		t.Fatalf("initial sync = %v, %v", names, err)
	}
	if err := (&indexer.Indexer{Snapshots: config.NewSnapshots(&config.Config{}), DataDir: dataDir, Bin: bin, Store: st}).Index(ctx, store.Repo{Name: names[0]}, false); err != nil {
		t.Fatalf("initial index: %v", err)
	}
	indexedBefore, err := st.GetRepo(ctx, names[0])
	if err != nil || indexedBefore.IndexedCommitHash == "" {
		t.Fatalf("initial indexed repo = %+v, %v", indexedBefore, err)
	}
	selectedSearchRoot, err := focusedindex.ReadSearchGenerationRoot(
		filepath.Join(dataDir, "index"), names[0],
	)
	if err != nil {
		t.Fatal(err)
	}
	serviceCatalogBeforeRestore := recoveryServiceCatalogPublication(
		t, names[0], indexedBefore.IndexedCommitHash,
		filepath.Join(root, "service-catalog.json"),
	)
	if err := st.PublishServiceCatalog(ctx, serviceCatalogBeforeRestore); err != nil {
		t.Fatalf("publish pre-backup service catalog: %v", err)
	}
	serviceCatalogBeforeRestore, err = requireRecoveryServiceCatalog(
		ctx, st, names[0],
	)
	if err != nil {
		t.Fatal(err)
	}
	logicalCatalog, err := servicecatalog.Decode(serviceCatalogBeforeRestore.Canonical)
	if err != nil {
		t.Fatal(err)
	}
	catalogV3BeforeRestore, err := servicecatalogv3.FromV2(
		serviceCatalogBeforeRestore, logicalCatalog,
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PublishServiceCatalogV3Candidate(ctx, catalogV3BeforeRestore); err != nil {
		t.Fatalf("publish pre-backup catalog v3: %v", err)
	}
	openedCatalogV3BeforeRestore, err := st.GetServiceCatalogV3Candidate(ctx, names[0])
	if err != nil {
		t.Fatal(err)
	}
	serviceStateV3Reconcile, err := st.BeginServiceStateV3Reconcile(ctx, names[0])
	if err != nil {
		t.Fatal(err)
	}
	runRecoveryServiceStateV3Plan(t, ctx, st, serviceStateV3Reconcile)
	serviceStateV3Activation, err := st.BeginServiceStateV3Activation(
		ctx, names[0], selectedSearchRoot.Current.GenerationDigest,
	)
	if err != nil {
		t.Fatal(err)
	}
	runRecoveryServiceStateV3Plan(t, ctx, st, serviceStateV3Activation)
	serviceStateV3SummaryBeforeRestore, err := st.GetServiceStateV3Summary(ctx, names[0])
	if err != nil {
		t.Fatal(err)
	}
	serviceStatesV3BeforeRestore, err := st.ListAcceptedServiceStateV3Rows(
		ctx, names[0], servicecatalogv3.MaxTotalServices,
	)
	if err != nil {
		t.Fatal(err)
	}
	relationshipV3BeforeRestore := publishRecoveryRelationshipV3(
		t, ctx, dataDir, indexedBefore.IndexedCommitHash,
		openedCatalogV3BeforeRestore.Generation, serviceStatesV3BeforeRestore,
		*serviceStateV3SummaryBeforeRestore, st,
	)
	catalogV3Pointer, err := st.GetServiceCatalogV3CandidatePointer(ctx, names[0])
	if err != nil {
		t.Fatal(err)
	}
	selectedRuntimeBeforeRestore, err := st.SelectServiceRuntimeV3(
		ctx, store.ServiceRuntimeSelectionRequest{
			Repository: names[0],
			Target: store.ServiceRuntimeTarget{
				CatalogRootDigest:            catalogV3Pointer.RootDigest,
				CatalogControlRevision:       catalogV3Pointer.ControlRevision,
				StateControlRevision:         serviceStateV3SummaryBeforeRestore.ControlRevision,
				StateSummaryDigest:           serviceStateV3SummaryBeforeRestore.SummaryDigest,
				SearchGenerationDigest:       selectedSearchRoot.Current.GenerationDigest,
				RelationshipGenerationDigest: relationshipV3BeforeRestore.GenerationDigest,
				RelationshipRootDigest:       relationshipV3BeforeRestore.Digest,
			},
		},
	)
	if err != nil {
		t.Fatalf("select pre-backup v3 runtime: %v", err)
	}
	repositorySum := sha256.Sum256([]byte(names[0]))
	repositoryKey := hex.EncodeToString(repositorySum[:])
	selectedRelationshipAuthority := relationshipV3BeforeRestore.Authority
	for _, component := range []struct {
		name string
		path string
	}{
		{
			name: "resolver",
			path: filepath.Join(
				dataDir, "relationship-resolver-namespaces", "resolver-namespaces",
				repositoryKey, "generation-"+strings.TrimPrefix(
					selectedRelationshipAuthority.ResolverGenerationDigest, "sha256:",
				), "root.json",
			),
		},
		{
			name: "RPC",
			path: filepath.Join(
				dataDir, "relationship-rpc-postings", "rpc-caller-postings",
				repositoryKey, strings.TrimPrefix(
					selectedRelationshipAuthority.RPCGenerationDigest, "sha256:",
				), "root.json",
			),
		},
		{
			name: "Kafka",
			path: filepath.Join(
				dataDir, "relationship-kafka-postings", "kafka-topic-postings",
				repositoryKey, strings.TrimPrefix(
					selectedRelationshipAuthority.KafkaGenerationDigest, "sha256:",
				), "root.json",
			),
		},
	} {
		rootBytes, readErr := os.ReadFile(component.path)
		if readErr != nil {
			t.Fatalf("read selected %s component root: %v", component.name, readErr)
		}
		if writeErr := os.WriteFile(component.path, []byte("corrupt\n"), 0o600); writeErr != nil {
			t.Fatalf("corrupt selected %s component root: %v", component.name, writeErr)
		}
		validationErr := recovery.ValidateServiceRuntimeSelections(ctx, dataDir, st)
		if validationErr == nil || !strings.Contains(validationErr.Error(), component.name) {
			t.Fatalf(
				"selected %s component corruption validation = %v",
				component.name, validationErr,
			)
		}
		if writeErr := os.WriteFile(component.path, rootBytes, 0o600); writeErr != nil {
			t.Fatalf("restore selected %s component root: %v", component.name, writeErr)
		}
		if validationErr := recovery.ValidateServiceRuntimeSelections(
			ctx, dataDir, st,
		); validationErr != nil {
			t.Fatalf("restored selected %s component validation: %v", component.name, validationErr)
		}
	}
	if err := st.ReconcileServiceStates(ctx, serviceCatalogBeforeRestore); err != nil {
		t.Fatalf("reconcile pre-backup service state: %v", err)
	}
	serviceStateBeforeRestore, err := st.GetServiceState(ctx, names[0], "recovery")
	if err != nil {
		t.Fatalf("read pre-backup service state: %v", err)
	}
	serviceStateSummaryBeforeRestore, err := st.GetServiceStateSummary(ctx, names[0])
	if err != nil {
		t.Fatalf("read pre-backup service summary: %v", err)
	}
	if err := st.ActivateService(ctx, servicecatalog.ServiceActivation{
		Repository: names[0], ServiceKey: serviceStateBeforeRestore.ServiceKey,
		Incarnation:               serviceStateBeforeRestore.Incarnation,
		DesiredGeneration:         serviceStateBeforeRestore.DesiredGeneration,
		StateControlRevision:      serviceStateBeforeRestore.ControlRevision,
		RepositoryControlRevision: serviceStateSummaryBeforeRestore.ControlRevision,
	}); err != nil {
		t.Fatalf("activate pre-backup service state: %v", err)
	}
	serviceStateBeforeRestore, err = st.GetServiceState(ctx, names[0], "recovery")
	if err != nil {
		t.Fatal(err)
	}
	serviceStateSummaryBeforeRestore, err = st.GetServiceStateSummary(ctx, names[0])
	if err != nil {
		t.Fatal(err)
	}
	candidatePointer := store.CandidateManifestPublication{
		Repository:       names[0],
		HeadCommit:       indexedBefore.IndexedCommitHash,
		PolicyDigest:     "sha256:" + strings.Repeat("a", 64),
		ManifestDigest:   "sha256:" + strings.Repeat("b", 64),
		GenerationDigest: "sha256:" + strings.Repeat("c", 64),
		ManifestPath:     candidate.ManifestName(names[0]),
	}
	if err := st.PublishCandidateManifest(ctx, candidatePointer); err != nil {
		t.Fatalf("publish pre-backup candidate pointer: %v", err)
	}
	publishedPointer, err := st.GetCandidateManifestPublication(
		ctx, names[0],
	)
	if err != nil {
		t.Fatalf("read pre-backup candidate pointer: %v", err)
	}
	catalogIdentity, err := resolvercatalog.NewIdentity(
		names[0], indexedBefore.IndexedCommitHash, "",
		publishedPointer.ManifestDigest, nil, nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	catalogRoot := filepath.Join(dataDir, "resolver-catalogs")
	catalogStage, err := resolvercatalog.NewStage(catalogRoot, catalogIdentity)
	if err != nil {
		t.Fatal(err)
	}
	catalogPrepared, err := catalogStage.Seal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	catalogState, err := catalogPrepared.Install(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PublishResolverCatalog(ctx, store.ResolverCatalogPublication{
		Repository: names[0], HeadCommit: indexedBefore.IndexedCommitHash,
		Declarations:            []store.ResolverCatalogDeclarationPublication{},
		DeclarationSetDigest:    catalogState.DeclarationSetDigest,
		CandidateManifestDigest: catalogState.CandidateManifestDigest,
		SourceLanePolicy:        catalogState.SourceLanePolicy,
		ResolverPacks:           []store.ResolverCatalogPack{},
		ResolverPackSetDigest:   catalogState.ResolverPackSetDigest,
		CatalogPolicyDigest:     catalogState.CatalogPolicyDigest,
		GenerationDigest:        catalogState.GenerationDigest,
		ManifestDigest:          catalogState.ManifestDigest,
		AuthorityDigest:         catalogState.AuthorityDigest,
		ManifestPath:            catalogState.Manifest,
	}); err != nil {
		t.Fatalf("publish pre-backup resolver catalog pointer: %v", err)
	}
	publishedCatalog, err := st.GetResolverCatalogPublication(ctx, names[0])
	if err != nil {
		t.Fatalf("read pre-backup resolver catalog pointer: %v", err)
	}
	if err := resolvercatalog.ClearPublishing(catalogRoot, names[0]); err != nil {
		t.Fatal(err)
	}
	callerLeafGeneration, err := callerleaf.NewGenerationIdentity(
		callerleaf.GenerationIdentity{
			Repository: names[0], HeadCommit: indexedBefore.IndexedCommitHash,
			UnitDigest:               publishedPointer.UnitDigest,
			DeclarationSetDigest:     publishedCatalog.DeclarationSetDigest,
			CandidateManifestDigest:  publishedPointer.ManifestDigest,
			CandidatePolicyDigest:    publishedPointer.PolicyDigest,
			ResolverGenerationDigest: publishedCatalog.GenerationDigest,
			ResolverManifestDigest:   publishedCatalog.AuthorityDigest,
			Extractors: []callerleaf.ExtractorIdentity{{
				Domain: "grpc-caller", Version: "1.0.0",
				LeafAdapterVersion: callerleaf.LeafAdapterV1,
			}},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	callerLeafPair, err := callerleaf.NewPairIdentity(
		callerLeafGeneration, "grpc-caller", "1.0.0",
		callerleaf.LeafDescriptor{
			Name:    "phebs-candidate-neutral-v4-caller-000001.ndjson",
			Ordinal: 0, Prefix: "00", PrefixBits: 2, RecordCount: 1,
			DeclaredBytes: 32, ContentBytes: 64,
			ContentDigest: "sha256:" + strings.Repeat("8", 64),
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	callerGeneration := store.CallerGenerationIdentity{
		Repository: names[0], HeadCommit: indexedBefore.IndexedCommitHash,
		UnitDigest:               callerLeafGeneration.UnitDigest,
		DeclarationSetDigest:     callerLeafGeneration.DeclarationSetDigest,
		CandidateManifestDigest:  callerLeafGeneration.CandidateManifestDigest,
		CandidatePolicyDigest:    callerLeafGeneration.CandidatePolicyDigest,
		CandidateControlRevision: publishedPointer.ControlRevision,
		ResolverGenerationDigest: callerLeafGeneration.ResolverGenerationDigest,
		ResolverManifestDigest:   callerLeafGeneration.ResolverManifestDigest,
		ResolverControlRevision:  publishedCatalog.ControlRevision,
		ResolverWriterSchema:     publishedCatalog.WriterSchema,
		SourceLanePolicy:         callerLeafGeneration.SourceLanePolicy,
		CallerPolicyDigest:       callerLeafGeneration.CallerPolicyDigest,
		ExtractorSetDigest:       callerLeafGeneration.ExtractorSetDigest,
	}
	callerPair := store.CallerLeafPair{
		Domain: callerLeafPair.Domain, ExtractorVersion: callerLeafPair.ExtractorVersion,
		LeafAdapterVersion: callerLeafPair.LeafAdapterVersion,
		LeafOrdinal:        callerLeafPair.Leaf.Ordinal, LeafPrefix: callerLeafPair.Leaf.Prefix,
		LeafPrefixBits:         callerLeafPair.Leaf.PrefixBits,
		CandidateMemberName:    callerLeafPair.Leaf.Name,
		CandidateRecordCount:   callerLeafPair.Leaf.RecordCount,
		CandidateDeclaredBytes: callerLeafPair.Leaf.DeclaredBytes,
		CandidateContentBytes:  callerLeafPair.Leaf.ContentBytes,
		CandidateContentDigest: callerLeafPair.Leaf.ContentDigest,
	}
	callerJob, err := st.ClaimJob(ctx, store.JobCallerLeaf, "recovery-caller")
	if err != nil {
		t.Fatalf("claim pre-backup caller leaf job: %v", err)
	}
	if err := st.SetJobStatus(ctx, *callerJob, store.StatusRunning, ""); err != nil {
		t.Fatalf("run pre-backup caller leaf job: %v", err)
	}
	callerJob.Status = store.StatusRunning
	callerArtifactRoot := filepath.Join(dataDir, "caller-leaves")
	callerStage, err := callerleaf.NewStage(
		callerArtifactRoot, callerLeafGeneration, callerLeafPair,
	)
	if err != nil {
		t.Fatal(err)
	}
	callerPreparedLeaf, err := callerStage.Seal()
	if err != nil {
		t.Fatal(err)
	}
	callerLeafPublication, err := callerPreparedLeaf.Install(ctx)
	if err != nil {
		t.Fatal(err)
	}
	callerLeafReceipt := callerLeafPublication.Receipt()
	callerStoreReceipt := store.CallerLeafArtifactReceipt{
		ArtifactName: callerLeafReceipt.Name, ArtifactCount: 1,
		ResultCount:           callerLeafReceipt.ResultCount,
		AbstentionCount:       callerLeafReceipt.AbstentionCount,
		CanonicalBytes:        callerLeafReceipt.ContentBytes,
		StagingBytes:          callerLeafReceipt.StagingBytes,
		ContentDigest:         callerLeafReceipt.ContentDigest,
		MetadataDigest:        callerLeafReceipt.MetadataDigest,
		ExcludedGoTestRecords: callerLeafReceipt.ExcludedGoTestRecords,
		SourceBlobReads:       callerLeafReceipt.SourceBlobReads,
		SourceBlobBytes:       callerLeafReceipt.SourceBlobBytes,
		OutOfLeafReads:        callerLeafReceipt.OutOfLeafReads,
	}
	if err := st.RecordCallerLeafOutcome(ctx, *callerJob, store.CallerLeafOutcome{
		Generation: callerGeneration, Pair: callerPair,
		Disposition: store.CallerLeafSucceeded, Receipt: &callerStoreReceipt,
	}); err != nil {
		t.Fatalf("record pre-backup caller leaf outcome: %v", err)
	}
	if err := st.RecordCallerGenerationAdmission(
		ctx,
		*callerJob,
		store.CallerGenerationAdmission{
			Generation:  callerGeneration,
			Disposition: store.CallerGenerationAdmitted,
		},
		[]store.CallerLeafPair{callerPair},
	); err != nil {
		t.Fatalf("record pre-backup caller generation admission: %v", err)
	}
	callerManifest, err := callerpublication.BuildManifest(
		callerLeafGeneration, []callerpublication.PairReceipt{{
			Pair: callerLeafPair, Receipt: callerLeafReceipt,
		}},
	)
	if err != nil {
		t.Fatal(err)
	}
	callerPrepared, err := callerpublication.Prepare(ctx, callerArtifactRoot, callerManifest)
	if err != nil {
		t.Fatal(err)
	}
	callerPublication, err := callerPrepared.Publish(
		ctx, func(ctx context.Context, state callerpublication.State) error {
			return st.PublishCallerGeneration(ctx, *callerJob, store.CallerGenerationPublication{
				Generation: callerGeneration,
				Pairs: []store.CallerGenerationPairPublication{{
					Pair: callerPair, Receipt: callerStoreReceipt,
				}},
				ManifestDigest: state.ManifestDigest, ManifestPath: state.Manifest,
			})
		},
	)
	if err != nil || callerPublication == nil || !callerPublication.Current() {
		t.Fatalf("publish pre-backup caller generation = %+v, %v", callerPublication, err)
	}
	publishedCaller, err := st.GetCallerGenerationPublication(ctx, names[0])
	if err != nil {
		t.Fatalf("read pre-backup caller pointer: %v", err)
	}
	callerRevisionBeforeRestore := publishedCaller.PublicationRevision
	callerBytesBeforeRestore := callerPublicationBytes(t, callerArtifactRoot, callerManifest)
	if err := os.WriteFile(
		filepath.Join(callerArtifactRoot, "must-not-be-archived.ndjson"),
		[]byte("derived caller bytes\n"), 0o600,
	); err != nil {
		t.Fatal(err)
	}
	outcomeScope := store.ExtractionScope{
		Repository: names[0],
		Commit:     indexedBefore.IndexedCommitHash,
		Domain:     "proto-contract",
	}
	outcome := store.ExtractionDomainOutcome{
		Scope:       outcomeScope,
		Disposition: store.DomainOutcomeRetryableFailure,
		Generation: store.ExtractionGenerationIdentity{
			Extractor:        "restore-v1",
			InventoryPolicy:  "gitlink-boundary-v2",
			DependencyDigest: "sha256:" + strings.Repeat("d", 64),
		},
		ReceiptSchema: store.ExtractionOutcomeReceiptSchema,
		Receipt: `{"schema":"` +
			store.ExtractionOutcomeReceiptSchema + `"}`,
	}
	if err := st.RecordExtractionDomainOutcome(ctx, outcome); err != nil {
		t.Fatalf("record pre-backup extraction outcome: %v", err)
	}
	controlScope := outcomeScope
	controlScope.Domain = "grpc-consumer"
	controlOutcome := store.ExtractionDomainOutcome{
		Scope:                   controlScope,
		Disposition:             store.DomainOutcomeTerminalGenerationRefusal,
		CandidateControlFailure: true,
		Generation: store.ExtractionGenerationIdentity{
			CandidateManifestDigest:  publishedPointer.ManifestDigest,
			CandidatePolicyDigest:    publishedPointer.PolicyDigest,
			CandidateControlRevision: publishedPointer.ControlRevision,
			Extractor:                "restore-control-v1",
			InventoryPolicy: "candidate-manifest-v4-" +
				strings.Repeat("b", 64),
			DependencyDigest: "sha256:" + strings.Repeat("e", 64),
		},
		ReceiptSchema: store.ExtractionOutcomeReceiptSchema,
		Receipt: `{"schema":"` +
			store.ExtractionOutcomeReceiptSchema + `"}`,
	}
	if err := st.RecordExtractionDomainOutcome(
		ctx, controlOutcome,
	); err != nil {
		t.Fatalf("record pre-backup control outcome: %v", err)
	}
	extractionJobs, err := st.ListJobs(ctx, store.JobExtract, store.StatusPending)
	if err != nil || len(extractionJobs) != 1 {
		t.Fatalf("pre-backup extraction jobs = %+v, %v", extractionJobs, err)
	}
	extractionBeforeRestore := extractionJobs[0]
	preRestoreStatus := requireRecoveryRepoStatus(t, ctx, st, names[0])
	if preRestoreStatus.LastExtractionJobState != store.JobProjectionExact ||
		preRestoreStatus.LastExtractionJob == nil ||
		preRestoreStatus.LastExtractionJob.Status != store.StatusPending {
		t.Fatalf("pre-backup extraction projection = %+v", preRestoreStatus.LastExtractionJob)
	}
	const (
		retainedJobTarget = "recovery-fixture/retained-terminal-job"
		retainedJobError  = "retained backup diagnostic: exact terminal failure"
	)
	createdRetainedJob, err := st.CreateJob(
		ctx, store.JobFetch, retainedJobTarget,
	)
	if err != nil {
		t.Fatalf("create retained terminal job: %v", err)
	}
	claimedRetainedJob, err := st.ClaimJob(
		ctx, store.JobFetch, "recovery-terminal-fixture",
	)
	if err != nil {
		t.Fatalf("claim retained terminal job: %v", err)
	}
	if claimedRetainedJob.ID != createdRetainedJob.ID {
		t.Fatalf(
			"claimed retained job %q, want created job %q",
			claimedRetainedJob.ID, createdRetainedJob.ID,
		)
	}
	if err := st.SetJobStatus(
		ctx, *claimedRetainedJob, store.StatusRunning, "",
	); err != nil {
		t.Fatalf("run retained terminal job: %v", err)
	}
	if err := st.SetJobStatus(
		ctx, *claimedRetainedJob, store.StatusFailed, retainedJobError,
	); err != nil {
		t.Fatalf("fail retained terminal job: %v", err)
	}
	retainedJobBeforeRestore := requireRecoveryJob(
		t, ctx, st, store.JobFetch, store.StatusFailed, createdRetainedJob.ID,
	)
	if retainedJobBeforeRestore.Target != retainedJobTarget ||
		retainedJobBeforeRestore.Status != store.StatusFailed ||
		retainedJobBeforeRestore.Error != retainedJobError ||
		retainedJobBeforeRestore.FinishedAt == nil {
		t.Fatalf("pre-backup retained terminal job = %+v", retainedJobBeforeRestore)
	}
	if err := st.CompareAndSwapLifecycleCursor(
		ctx, "rotation", 0, "generation-schedules",
	); err != nil {
		t.Fatalf("persist pre-backup lifecycle cursor: %v", err)
	}
	if err := os.WriteFile(
		filepath.Join(origin, "main.go"),
		[]byte("package main\n\nfunc RecoveryNeedleAdvanced() {}\n"), 0o600,
	); err != nil {
		t.Fatal(err)
	}
	gitArgs := []string{
		"-c", "user.name=Recovery Test", "-c", "user.email=recovery@example.test",
		"-C", origin,
	}
	for _, args := range [][]string{{"add", "main.go"}, {"commit", "-m", "advance recovery fixture"}} {
		if output, err := exec.CommandContext(ctx, "git", append(gitArgs, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
	if _, err := phebssync.SyncConnection(ctx, st, dataDir, cfg.Connections[0], nil); err != nil {
		t.Fatalf("advance pre-backup sync: %v", err)
	}
	if err := (&indexer.Indexer{Snapshots: config.NewSnapshots(&config.Config{}), DataDir: dataDir, Bin: bin, Store: st}).Index(
		ctx, store.Repo{Name: names[0]}, false,
	); err != nil {
		t.Fatalf("advance pre-backup index: %v", err)
	}
	indexedBefore, err = st.GetRepo(ctx, names[0])
	if err != nil || indexedBefore.IndexedCommitHash == selectedSearchRoot.Current.Revisions[0].Commit {
		t.Fatalf("advanced indexed repo = %+v, %v", indexedBefore, err)
	}
	currentSearchRoot, err := focusedindex.ReadSearchGenerationRoot(
		filepath.Join(dataDir, "index"), names[0],
	)
	if err != nil || currentSearchRoot.Current.GenerationDigest == selectedRuntimeBeforeRestore.SearchGenerationDigest {
		t.Fatalf("advanced search root = %+v, %v", currentSearchRoot, err)
	}
	relationshipV3CurrentBeforeRestore := publishRecoveryRelationshipV3(
		t, ctx, dataDir, indexedBefore.IndexedCommitHash,
		openedCatalogV3BeforeRestore.Generation, serviceStatesV3BeforeRestore,
		*serviceStateV3SummaryBeforeRestore, st,
	)
	if relationshipV3CurrentBeforeRestore.GenerationDigest ==
		selectedRuntimeBeforeRestore.RelationshipGenerationDigest {
		t.Fatal("relationship v3 current generation did not advance")
	}
	successorCatalog := logicalCatalog
	successorCatalog.Services = append(
		[]servicecatalog.Service(nil),
		logicalCatalog.Services...,
	)
	successorCatalog.Memberships = append(
		[]servicecatalog.Membership(nil),
		logicalCatalog.Memberships...,
	)
	successorCatalog.Authority.Version = indexedBefore.IndexedCommitHash
	successorCatalog.Services[0].DisplayName = "Recovery successor"
	for index := range servicecatalogv3.MaxServicesPerMember {
		serviceKey := fmt.Sprintf("aaa-successor-%04d", index)
		if index == servicecatalogv3.MaxServicesPerMember-1 {
			serviceKey = "zzz-successor"
		}
		successorCatalog.Services = append(successorCatalog.Services, servicecatalog.Service{
			Key:         serviceKey,
			DisplayName: fmt.Sprintf("Successor %04d", index),
			Disposition: servicecatalog.DispositionAccepted,
			Origin:      servicecatalog.OriginBase,
		})
		successorCatalog.Memberships = append(
			successorCatalog.Memberships,
			servicecatalog.Membership{
				ServiceKey: serviceKey,
				Path:       fmt.Sprintf("successor/%04d.go", index),
				Role:       servicecatalog.RolePrimary,
				Origin:     servicecatalog.OriginBase,
			},
		)
	}
	successorBinding := openedCatalogV3BeforeRestore.Generation.Root.Binding
	successorBinding.Source.Commit = indexedBefore.IndexedCommitHash
	successorBinding.Authority.Version = indexedBefore.IndexedCommitHash
	successorCatalogV3, err := servicecatalogv3.Build(successorBinding, successorCatalog)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PublishServiceCatalogV3Candidate(ctx, successorCatalogV3); err != nil {
		t.Fatalf("publish successor catalog v3: %v", err)
	}
	partialReconcile, err := st.BeginServiceStateV3Reconcile(ctx, names[0])
	if err != nil {
		t.Fatal(err)
	}
	partialSchedule := partialReconcile.Schedule
	for partialSchedule.NextOffset < partialSchedule.TotalItems {
		partialSchedule, err = st.ExpandGenerationSchedule(
			ctx,
			partialSchedule.Repository,
			partialSchedule.Stage,
			partialSchedule.Generation,
		)
		if err != nil {
			t.Fatal(err)
		}
	}
	partialChunk, err := st.ClaimGenerationChunk(
		ctx,
		store.GenerationResourceCPU,
		"recovery-partial-successor",
	)
	if err != nil {
		t.Fatal(err)
	}
	partialResult, err := st.ProcessServiceStateV3Chunk(ctx, *partialChunk)
	if err != nil || partialResult.Settled {
		t.Fatalf("partial successor chunk = %+v, %v", partialResult, err)
	}
	if err := st.CompleteGenerationChunk(ctx, *partialChunk); err != nil {
		t.Fatal(err)
	}
	selectedStateDuringSuccessor, err := st.GetServiceStateV3PointSnapshot(
		ctx,
		names[0],
		"recovery",
		selectedRuntimeBeforeRestore.StateControlRevision,
		selectedRuntimeBeforeRestore.StateSummaryDigest,
	)
	if err != nil || selectedStateDuringSuccessor.DisplayName != "Recovery" {
		t.Fatalf("selected state during partial successor = %+v, %v", selectedStateDuringSuccessor, err)
	}
	heldSelectedChunk, err := st.ClaimGenerationChunk(
		ctx,
		store.GenerationResourceCPU,
		"recovery-selected-hold",
	)
	if err != nil || heldSelectedChunk.Repository != names[0] {
		t.Fatalf("hold selected successor chunk = %+v, %v", heldSelectedChunk, err)
	}
	const unselectedRepository = "example.com/acme/unselected-restore"
	if err := st.UpsertRepo(ctx, store.Repo{
		Name: unselectedRepository, CloneURL: "https://example.com/acme/unselected-restore.git",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRepoIndexed(
		ctx,
		unselectedRepository,
		indexedBefore.IndexedCommitHash,
		time.Now().UTC(),
	); err != nil {
		t.Fatal(err)
	}
	unselectedBinding := successorBinding
	unselectedBinding.Repository = unselectedRepository
	unselectedCatalogV3, err := servicecatalogv3.Build(unselectedBinding, successorCatalog)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PublishServiceCatalogV3Candidate(ctx, unselectedCatalogV3); err != nil {
		t.Fatalf("publish unselected catalog v3: %v", err)
	}
	unselectedReconcile, err := st.BeginServiceStateV3Reconcile(ctx, unselectedRepository)
	if err != nil {
		t.Fatal(err)
	}
	unselectedSchedule := unselectedReconcile.Schedule
	for unselectedSchedule.NextOffset < unselectedSchedule.TotalItems {
		unselectedSchedule, err = st.ExpandGenerationSchedule(
			ctx,
			unselectedSchedule.Repository,
			unselectedSchedule.Stage,
			unselectedSchedule.Generation,
		)
		if err != nil {
			t.Fatal(err)
		}
	}
	unselectedChunk, err := st.ClaimGenerationChunk(
		ctx,
		store.GenerationResourceCPU,
		"recovery-unselected-partial",
	)
	if err != nil || unselectedChunk.Repository != unselectedRepository {
		t.Fatalf("claim unselected successor chunk = %+v, %v", unselectedChunk, err)
	}
	unselectedResult, err := st.ProcessServiceStateV3Chunk(ctx, *unselectedChunk)
	if err != nil || unselectedResult.Settled {
		t.Fatalf("partial unselected successor chunk = %+v, %v", unselectedResult, err)
	}
	if err := st.CompleteGenerationChunk(ctx, *unselectedChunk); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetServiceStateV3Point(
		ctx,
		unselectedRepository,
		"aaa-successor-0000",
	); err != nil {
		t.Fatalf("partial unselected successor row: %v", err)
	}
	catalogV3PreciousBeforeBackup, err := st.ValidateServiceCatalogV3Precious(ctx)
	if err != nil {
		t.Fatal(err)
	}

	manifest, err := recovery.Create(ctx, recovery.BackupOptions{
		Options: recovery.Options{
			DataDir: dataDir, Config: configBytes, PhebsVersion: "test-version",
		},
		Output: backupDir,
		Now:    func() time.Time { return time.Date(2026, 7, 22, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("live backup: %v", err)
	}
	catalogV3PreciousAfterBackup, err := st.ValidateServiceCatalogV3Precious(ctx)
	if err != nil || catalogV3PreciousAfterBackup != catalogV3PreciousBeforeBackup {
		t.Fatalf(
			"completed backup pinned or changed catalog v3: before=%+v after=%+v err=%v",
			catalogV3PreciousBeforeBackup, catalogV3PreciousAfterBackup, err,
		)
	}
	if _, err := os.Lstat(filepath.Join(backupDir, "caller-leaves")); !os.IsNotExist(err) {
		t.Fatalf("backup copied caller-leaf root outside its archive: %v", err)
	}
	if manifest.CallerPublication.Schema != recovery.CallerPublicationArchiveReportSchema ||
		manifest.CallerPublication.Publications != 1 ||
		manifest.CallerPublication.OmittedPublications != 0 ||
		manifest.CallerPublication.OmittedArtifacts != 0 ||
		manifest.CallerPublication.StaleMarkers != 0 {
		t.Fatalf("backup caller-publication report = %+v", manifest.CallerPublication)
	}
	exclusions := strings.Join(manifest.DerivedExclusions, "\n")
	if !strings.Contains(exclusions, "caller-leaves/ invalid") ||
		!strings.Contains(exclusions, "relationship-v3-schedules/ (restartable") ||
		strings.Contains(exclusions, "caller-leaves/ (derived direct") {
		t.Fatalf("backup manifest caller classification = %+v", manifest.DerivedExclusions)
	}
	assertManifestDigests(t, backupDir, manifest, dataDir, origin, "SURREAL_PASS", `"root"`)
	if _, err := recovery.Verify(backupDir, recovery.Options{
		DataDir: dataDir, Config: configBytes, PhebsVersion: "test-version",
	}); err != nil {
		t.Fatalf("verify: %v", err)
	}
	// Recognized, digest-bound input plus Restore's source routing establishes
	// this fixture's replay coverage, not an independent runtime branch trace.
	recovery.AssertRestoreReplaySupportedForTest(ctx, t, backupDir, manifest)
	if _, err := recovery.Create(ctx, recovery.BackupOptions{
		Options: recovery.Options{DataDir: dataDir, Config: configBytes, PhebsVersion: "test-version"},
		Output:  backupDir,
	}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("second backup error = %v, want existing-output refusal", err)
	}
	if err := st.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	storeClosed = true
	if err := os.RemoveAll(dataDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}

	if _, err := recovery.Restore(ctx, recovery.RestoreOptions{
		Options: recovery.Options{
			DataDir: dataDir, Config: configBytes, PhebsVersion: "test-version",
		},
		Backup: backupDir,
	}); err != nil {
		t.Fatalf("restore: %v", err)
	}
	assertManifestDigests(t, backupDir, manifest, dataDir, origin, "SURREAL_PASS", `"root"`)
	restored, err := store.OpenLocal(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = restored.Close(context.Background()) }()
	got, err := restored.GetRepo(ctx, names[0])
	if err != nil || got.IndexedCommitHash != indexedBefore.IndexedCommitHash {
		t.Fatalf("restored repo = %+v, %v; want commit %q", got, err, indexedBefore.IndexedCommitHash)
	}
	serviceCatalogAfterRestore, err := requireRecoveryServiceCatalog(
		ctx, restored, names[0],
	)
	if err != nil ||
		serviceCatalogAfterRestore.GenerationDigest != serviceCatalogBeforeRestore.GenerationDigest ||
		serviceCatalogAfterRestore.ControlRevision != serviceCatalogBeforeRestore.ControlRevision ||
		!serviceCatalogAfterRestore.PublishedAt.Equal(serviceCatalogBeforeRestore.PublishedAt) ||
		!bytes.Equal(serviceCatalogAfterRestore.Canonical, serviceCatalogBeforeRestore.Canonical) {
		t.Fatalf(
			"restored service catalog = %+v, %v; want %+v",
			serviceCatalogAfterRestore, err, serviceCatalogBeforeRestore,
		)
	}
	openedCatalogV3AfterRestore, err := restored.GetServiceCatalogV3Candidate(ctx, names[0])
	if err != nil || !reflect.DeepEqual(
		openedCatalogV3AfterRestore.Generation, successorCatalogV3,
	) {
		t.Fatalf(
			"restored catalog v3 = %+v, %v; want %+v",
			openedCatalogV3AfterRestore, err, successorCatalogV3,
		)
	}
	if report, err := restored.ValidateServiceCatalogV3Precious(ctx); err != nil ||
		report.HistoricalRoots != catalogV3PreciousBeforeBackup.HistoricalRoots ||
		report.CollectingRoots != 0 ||
		report.Members != catalogV3PreciousBeforeBackup.Members ||
		report.StateRows != 1 || report.StateSummaries != 1 || report.StatePlans != 0 ||
		report.RelationshipReferences != 2 {
		t.Fatalf("restored catalog v3 precious = %+v, %v", report, err)
	}
	restoredRelationshipV3, err := relationshippublication.OpenCurrentV3(
		ctx, filepath.Join(dataDir, "relationships"), names[0],
	)
	if err != nil || !reflect.DeepEqual(
		restoredRelationshipV3.Root(), relationshipV3CurrentBeforeRestore,
	) {
		t.Fatalf(
			"restored relationship v3 = %+v, %v; want %+v",
			restoredRelationshipV3, err, relationshipV3CurrentBeforeRestore,
		)
	}
	selectedRuntimeAfterRestore, err := restored.GetServiceRuntimeSelector(ctx, names[0])
	if err != nil || !reflect.DeepEqual(selectedRuntimeAfterRestore, selectedRuntimeBeforeRestore) {
		t.Fatalf(
			"restored runtime selector = %+v, %v; want %+v",
			selectedRuntimeAfterRestore, err, selectedRuntimeBeforeRestore,
		)
	}
	if _, err := focusedindex.ValidateSearchGeneration(
		ctx, filepath.Join(dataDir, "index"), names[0],
		selectedRuntimeAfterRestore.SearchGenerationDigest,
	); err != nil {
		t.Fatalf("open restored selected search generation: %v", err)
	}
	selectedRelationship, err := relationshippublication.ValidateGenerationV3(
		ctx, filepath.Join(dataDir, "relationships"), names[0],
		selectedRuntimeAfterRestore.RelationshipGenerationDigest,
		selectedRuntimeAfterRestore.RelationshipRootDigest,
	)
	if err != nil {
		t.Fatalf("open restored selected relationship generation: %v", err)
	}
	if _, err := selectedRelationship.OpenEvidenceReader(ctx, dataDir); err != nil {
		t.Fatalf("open restored selected relationship evidence: %v", err)
	}
	serviceStateV3SummaryAfterRestore, err := restored.GetServiceStateV3SummaryPoint(ctx, names[0])
	if err != nil || !reflect.DeepEqual(
		serviceStateV3SummaryAfterRestore, *serviceStateV3SummaryBeforeRestore,
	) {
		t.Fatalf(
			"restored service state v3 summary = %+v, %v; want %+v",
			serviceStateV3SummaryAfterRestore, err, serviceStateV3SummaryBeforeRestore,
		)
	}
	restoredSelectedState, err := restored.GetServiceStateV3Point(ctx, names[0], "recovery")
	if err != nil || restoredSelectedState.DisplayName != "Recovery" ||
		restoredSelectedState.StateDigest != serviceStatesV3BeforeRestore[0].StateDigest {
		t.Fatalf("restored selected v3 state = %+v, %v", restoredSelectedState, err)
	}
	if _, err := restored.GetServiceStateV3Point(
		ctx,
		names[0],
		"aaa-successor-0000",
	); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("restored successor-only row = %v, want ErrNotFound", err)
	}
	if _, err := restored.GetGenerationSchedule(
		ctx,
		partialSchedule.Repository,
		partialSchedule.Stage,
	); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("restored partial successor schedule = %v, want ErrNotFound", err)
	}
	restoredSuccessorReconcile, err := restored.BeginServiceStateV3Reconcile(ctx, names[0])
	if err != nil {
		t.Fatalf("restart successor reconcile: %v", err)
	}
	runRecoveryServiceStateV3Plan(t, ctx, restored, restoredSuccessorReconcile)
	restoredSuccessorActivation, err := restored.BeginServiceStateV3Activation(
		ctx,
		names[0],
		selectedRuntimeAfterRestore.SearchGenerationDigest,
	)
	if err != nil {
		t.Fatalf("restart successor activation: %v", err)
	}
	runRecoveryServiceStateV3Plan(t, ctx, restored, restoredSuccessorActivation)
	restoredSuccessorSummary, err := restored.GetServiceStateV3SummaryPoint(ctx, names[0])
	if err != nil || restoredSuccessorSummary.CatalogGeneration != successorCatalogV3.Root.Digest ||
		restoredSuccessorSummary.CatalogServiceCount != len(successorCatalog.Services) ||
		restoredSuccessorSummary.CurrentCount != len(successorCatalog.Services) {
		t.Fatalf("restored successor summary = %+v, %v", restoredSuccessorSummary, err)
	}
	restoredSuccessorState, err := restored.GetServiceStateV3Point(ctx, names[0], "recovery")
	// PHEBS-62: the activated search lives on the repository summary epoch.
	if err != nil || restoredSuccessorState.DisplayName != "Recovery successor" ||
		restoredSuccessorState.Status != servicecatalog.StatusCurrent ||
		restoredSuccessorState.ActiveSearchGeneration != "" ||
		restoredSuccessorSummary.ActiveCatalogGeneration != successorCatalogV3.Root.Digest ||
		restoredSuccessorSummary.ActiveSearchGeneration != selectedRuntimeAfterRestore.SearchGenerationDigest {
		t.Fatalf("restored successor state = %+v / %+v, %v", restoredSuccessorState, restoredSuccessorSummary, err)
	}
	if _, err := restored.GetServiceStateV3SummaryPoint(
		ctx,
		unselectedRepository,
	); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("restored unselected partial summary = %v, want ErrNotFound", err)
	}
	if _, err := restored.GetServiceStateV3Point(
		ctx,
		unselectedRepository,
		"aaa-successor-0000",
	); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("restored unselected partial row = %v, want ErrNotFound", err)
	}
	if _, err := restored.GetGenerationSchedule(
		ctx,
		unselectedSchedule.Repository,
		unselectedSchedule.Stage,
	); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("restored unselected partial schedule = %v, want ErrNotFound", err)
	}
	restoredUnselectedReconcile, err := restored.BeginServiceStateV3Reconcile(
		ctx,
		unselectedRepository,
	)
	if err != nil {
		t.Fatalf("restart unselected reconcile: %v", err)
	}
	runRecoveryServiceStateV3Plan(t, ctx, restored, restoredUnselectedReconcile)
	restoredUnselectedActivation, err := restored.BeginServiceStateV3Activation(
		ctx,
		unselectedRepository,
		selectedRuntimeAfterRestore.SearchGenerationDigest,
	)
	if err != nil {
		t.Fatalf("restart unselected activation: %v", err)
	}
	runRecoveryServiceStateV3Plan(t, ctx, restored, restoredUnselectedActivation)
	restoredUnselectedSummary, err := restored.GetServiceStateV3SummaryPoint(
		ctx,
		unselectedRepository,
	)
	if err != nil || restoredUnselectedSummary.CatalogGeneration != unselectedCatalogV3.Root.Digest ||
		restoredUnselectedSummary.CatalogServiceCount != len(successorCatalog.Services) ||
		restoredUnselectedSummary.CurrentCount != len(successorCatalog.Services) {
		t.Fatalf("restored unselected successor summary = %+v, %v", restoredUnselectedSummary, err)
	}
	serviceStateAfterRestore, err := restored.GetServiceState(
		ctx, names[0], "recovery",
	)
	if err != nil || !reflect.DeepEqual(serviceStateAfterRestore, serviceStateBeforeRestore) {
		t.Fatalf(
			"restored service state = %+v, %v; want %+v",
			serviceStateAfterRestore, err, serviceStateBeforeRestore,
		)
	}
	serviceStateSummaryAfterRestore, err := restored.GetServiceStateSummary(ctx, names[0])
	if err != nil || !reflect.DeepEqual(
		serviceStateSummaryAfterRestore, serviceStateSummaryBeforeRestore,
	) {
		t.Fatalf(
			"restored service summary = %+v, %v; want %+v",
			serviceStateSummaryAfterRestore, err, serviceStateSummaryBeforeRestore,
		)
	}
	retainedJobAfterRestore := requireRecoveryJob(
		t, ctx, restored, store.JobFetch, store.StatusFailed,
		retainedJobBeforeRestore.ID,
	)
	assertRecoveryJobEqual(
		t, retainedJobBeforeRestore, retainedJobAfterRestore,
	)
	extractionAfterRestore := requireRecoveryJob(
		t, ctx, restored, store.JobExtract, store.StatusPending,
		extractionBeforeRestore.ID,
	)
	assertRecoveryJobEqual(t, extractionBeforeRestore, extractionAfterRestore)
	restoredStatus := requireRecoveryRepoStatus(t, ctx, restored, names[0])
	if restoredStatus.LastExtractionJobState != store.JobProjectionUnavailable ||
		restoredStatus.LastExtractionJob != nil ||
		restoredStatus.LastCallerJobState != store.JobProjectionUnavailable ||
		restoredStatus.LastCallerJob != nil ||
		restoredStatus.LastResolverJobState != store.JobProjectionUnavailable ||
		restoredStatus.LastResolverJob != nil {
		t.Fatalf("restored downstream projections = %+v", restoredStatus)
	}
	reboundExtraction, err := restored.EnqueuePending(
		ctx, store.JobExtract, names[0], false,
	)
	if err != nil || reboundExtraction.ID != extractionBeforeRestore.ID ||
		reboundExtraction.NotBefore != nil {
		t.Fatalf(
			"restored extraction rebound = %+v, %v; want %s immediately pending",
			reboundExtraction, err, extractionBeforeRestore.ID,
		)
	}
	restoredStatus = requireRecoveryRepoStatus(t, ctx, restored, names[0])
	if restoredStatus.LastExtractionJobState != store.JobProjectionExact ||
		restoredStatus.LastExtractionJob == nil ||
		restoredStatus.LastExtractionJob.Status != store.StatusPending {
		t.Fatalf("rebound extraction projection = %+v", restoredStatus.LastExtractionJob)
	}
	lifecycleCursor, lifecycleRevision, err := restored.GetLifecycleCursor(ctx, "rotation")
	if err != nil || lifecycleCursor != "generation-schedules" || lifecycleRevision != 1 {
		t.Fatalf("restored lifecycle cursor = %q/%d, %v", lifecycleCursor, lifecycleRevision, err)
	}
	if got.CallerPublicationRevision != int64(callerRevisionBeforeRestore)+1 {
		t.Fatalf(
			"restored caller publication revision = %d, want exactly %d",
			got.CallerPublicationRevision, callerRevisionBeforeRestore+1,
		)
	}
	if _, err := restored.GetCandidateManifestPublication(
		ctx, names[0],
	); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("restored derived candidate pointer = %v, want ErrNotFound", err)
	}
	if _, err := restored.GetResolverCatalogPublication(
		ctx, names[0],
	); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("restored derived resolver catalog pointer = %v, want ErrNotFound", err)
	}
	if _, err := restored.GetCallerGenerationPublication(
		ctx, names[0],
	); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("restored derived caller pointer = %v, want ErrNotFound", err)
	}
	if got, err := restored.ListCallerLeafOutcomes(
		ctx, callerGeneration,
	); err != nil || len(got) != 0 {
		t.Fatalf("restored derived caller leaf outcomes = %+v, %v; want none", got, err)
	}
	if got, err := restored.ListCallerGenerationAdmissions(
		ctx, names[0],
	); err != nil || len(got) != 0 {
		t.Fatalf("restored derived caller admissions = %+v, %v; want none", got, err)
	}
	if _, err := os.Lstat(filepath.Join(
		dataDir, "caller-leaves", "must-not-be-archived.ndjson",
	)); !os.IsNotExist(err) {
		t.Fatalf("restore materialized excluded caller-leaf artifact: %v", err)
	}
	callerBytesAfterRestore := callerPublicationBytes(
		t, filepath.Join(dataDir, "caller-leaves"), callerManifest,
	)
	if len(callerBytesAfterRestore) != len(callerBytesBeforeRestore) {
		t.Fatalf(
			"restored caller byte inventory = %d, want %d",
			len(callerBytesAfterRestore), len(callerBytesBeforeRestore),
		)
	}
	for name, want := range callerBytesBeforeRestore {
		if !bytes.Equal(callerBytesAfterRestore[name], want) {
			t.Fatalf("restored caller publication changed %q", name)
		}
	}
	if opened, err := callerpublication.Open(
		ctx, filepath.Join(dataDir, "caller-leaves"), callerManifest.State(),
	); err != nil || !opened.Current() {
		t.Fatalf("restored pointerless caller publication = current:%v, %v", opened != nil && opened.Current(), err)
	}
	if _, err := resolvercatalog.Open(
		ctx, filepath.Join(dataDir, "resolver-catalogs"), catalogState,
	); err != nil {
		t.Fatalf("restored exact resolver catalog bytes: %v", err)
	}
	catalogReport, err := resolvercatalog.Reconcile(
		ctx, filepath.Join(dataDir, "resolver-catalogs"), restored, nil,
	)
	if err != nil || catalogReport.ReplacementsQueued != 1 ||
		catalogReport.OrphansObserved != 1 {
		t.Fatalf("restored catalog reconciliation = %+v, %v", catalogReport, err)
	}
	catalogJobs, err := restored.ListJobs(
		ctx, store.JobResolverCatalog, store.StatusPending,
	)
	if err != nil || len(catalogJobs) != 1 || !catalogJobs[0].Force {
		t.Fatalf("restored catalog jobs = %+v, %v", catalogJobs, err)
	}
	restoredOutcome, err := restored.LatestExtractionDomainOutcome(
		ctx, outcomeScope,
	)
	if err != nil ||
		restoredOutcome.Disposition != store.DomainOutcomeRetryableFailure ||
		restoredOutcome.Generation.Extractor != "restore-v1" {
		t.Fatalf("restored extraction outcome = %+v, %v", restoredOutcome, err)
	}
	if _, err := restored.LatestExtractionDomainOutcome(
		ctx, controlScope,
	); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("restored control outcome = %v, want ErrNotFound", err)
	}

	// This is the same boot seam serve executes: the exact v2 source/search
	// generation survives restore, so reconcile retains the indexed claim and
	// boot sync recreates the excluded mirror and queues the ordinary index
	// handoff, whose exact no-op path must retain the restored generation.
	report, err := phebssync.ReconcileArtifacts(ctx, restored, dataDir, false)
	if err != nil || report.RevisionRepairs != 1 {
		t.Fatalf("startup reconcile = %+v, %v", report, err)
	}
	revisions := indexedBefore.IndexedRevisions
	if len(revisions) == 0 {
		revisions = []store.IndexedRevision{{
			Selector: "HEAD", Branch: "HEAD", Commit: indexedBefore.IndexedCommitHash,
		}}
	}
	restoredSearch, err := focusedindex.ValidateRepositorySearchGeneration(
		ctx, filepath.Join(dataDir, "index"), names[0], revisions,
	)
	if err != nil {
		t.Fatalf("restored exact repository search generation: %v", err)
	}
	if err := phebssync.EnqueueMissing(ctx, restored, cfg); err != nil {
		t.Fatal(err)
	}
	syncJob, err := restored.ClaimJob(ctx, store.JobSync, "restore-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := phebssync.Handler(config.NewSnapshots(cfg), restored)(ctx, *syncJob); err != nil {
		t.Fatalf("startup sync: %v", err)
	}
	indexJob, err := restored.ClaimJob(ctx, store.JobIndex, "restore-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := (&indexer.Indexer{Snapshots: config.NewSnapshots(&config.Config{}), DataDir: dataDir, Bin: bin, Store: restored}).Handle(
		ctx, *indexJob,
	); err != nil {
		t.Fatalf("startup index no-op: %v", err)
	}
	restoredRoot, err := focusedindex.ReadSearchGenerationRoot(
		filepath.Join(dataDir, "index"), names[0],
	)
	if err != nil || restoredRoot.Current.GenerationDigest != restoredSearch.Digest ||
		restoredRoot.Prior != nil {
		t.Fatalf("restored search lifecycle root = %+v, %v", restoredRoot, err)
	}
	afterSearch, err := focusedindex.ValidateRepositorySearchGeneration(
		ctx, filepath.Join(dataDir, "index"), names[0], revisions,
	)
	if err != nil || afterSearch.Digest != restoredSearch.Digest {
		t.Fatalf("post-sync restored search = %+v, %v; want %q", afterSearch, err, restoredSearch.Digest)
	}
	got, err = restored.GetRepo(ctx, names[0])
	if err != nil || got.IndexedCommitHash != indexedBefore.IndexedCommitHash {
		t.Fatalf("exactly restored indexed repo = %+v, %v", got, err)
	}
	shards, err := filepath.Glob(filepath.Join(dataDir, "index", "*.zoekt"))
	if err != nil || len(shards) == 0 {
		t.Fatalf("restored shards = %v, %v", shards, err)
	}

	if _, err := recovery.Restore(ctx, recovery.RestoreOptions{
		Options: recovery.Options{DataDir: dataDir, Config: configBytes, PhebsVersion: "test-version"},
		Backup:  backupDir,
	}); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("second restore error = %v, want non-empty-target refusal", err)
	}
}

type recoveryRelationshipSource struct {
	authority observationpublication.DownstreamAuthority
}

func (source recoveryRelationshipSource) DownstreamAuthority() observationpublication.DownstreamAuthority {
	return source.authority
}

func (recoveryRelationshipSource) WalkObserved(
	ctx context.Context,
	_ func(observationpublication.Record, sourceobservation.Observation) error,
) error {
	return ctx.Err()
}

func publishRecoveryRelationshipV3(
	t *testing.T,
	ctx context.Context,
	dataDir, commit string,
	catalog servicecatalogv3.Generation,
	states []servicecatalog.ServiceState,
	summary servicecatalog.RepositoryState,
	pins relationshippublication.PublishPinStoreV3,
) relationshippublication.RootV3 {
	t.Helper()
	digest := func(value string) string { return "sha256:" + strings.Repeat(value, 64) }
	repository := catalog.Root.Binding.Repository
	for _, name := range []string{
		"relationships", "relationship-resolver-namespaces",
		"relationship-rpc-postings", "relationship-kafka-postings",
	} {
		if err := os.MkdirAll(filepath.Join(dataDir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	observation := observationpublication.DownstreamAuthority{
		Version: observationpublication.DownstreamAuthorityV2, Repository: repository,
		SourceGenerationDigest: digest("1"), SourceRootDigest: digest("2"),
		ObservationGenerationDigest: digest("3"), ObservationRootDigest: digest("4"),
		PartitionPolicyDigest: digest("5"), ObservationPolicyDigest: digest("6"),
		InventoryPolicyDigest: digest("7"),
	}
	upstream, err := downstreamauthority.Build(observation, nil)
	if err != nil {
		t.Fatal(err)
	}
	resolverStage, err := resolvernamespace.BuildV2(ctx, resolvernamespace.BuildRequestV2{
		BuildRequest: resolvernamespace.BuildRequest{
			Root:       filepath.Join(dataDir, "relationship-resolver-namespaces"),
			Repository: repository, Commit: commit,
			ResolverGenerationDigest: digest("8"), ResolverManifestDigest: digest("9"),
		},
		Upstream: upstream,
	})
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := resolverStage.Publish(ctx)
	if err != nil {
		t.Fatal(err)
	}
	source := recoveryRelationshipSource{authority: observation}
	rpcStage, err := rpccallerposting.BuildV2(ctx, rpccallerposting.BuildRequestV2{
		Root:         filepath.Join(dataDir, "relationship-rpc-postings"),
		Observations: source, Resolver: resolver, Upstream: upstream,
	})
	if err != nil {
		t.Fatal(err)
	}
	rpc, err := rpcStage.Publish(ctx)
	if err != nil {
		t.Fatal(err)
	}
	kafkaStage, err := kafkatopicposting.BuildV2(ctx, kafkatopicposting.BuildRequestV2{
		Root:         filepath.Join(dataDir, "relationship-kafka-postings"),
		Observations: source, Upstream: upstream,
	})
	if err != nil {
		t.Fatal(err)
	}
	kafka, err := kafkaStage.Publish(ctx)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := relationshippublication.BuildV3(ctx, relationshippublication.BuildRequestV3{
		Root: filepath.Join(dataDir, "relationships"), Catalog: catalog,
		States: states, ServiceSummary: summary, Resolver: resolver,
		RPC: rpc, Kafka: kafka, Upstream: upstream,
	})
	if err != nil {
		t.Fatal(err)
	}
	publication, err := relationshippublication.PublishV3(ctx, prepared, pins)
	if err != nil {
		t.Fatal(err)
	}
	return publication.Root()
}

func requireRecoveryJob(
	t *testing.T,
	ctx context.Context,
	s *store.Surreal,
	kind store.JobKind,
	status store.JobStatus,
	id string,
) store.Job {
	t.Helper()
	jobs, err := s.ListJobs(ctx, kind, status)
	if err != nil {
		t.Fatalf("list %s %s jobs: %v", kind, status, err)
	}
	for _, job := range jobs {
		if job.ID == id {
			return job
		}
	}
	t.Fatalf("%s job %q is missing from %s history", status, id, kind)
	return store.Job{}
}

func requireRecoveryRepoStatus(
	t *testing.T,
	ctx context.Context,
	state *store.Surreal,
	repository string,
) store.RepoStatus {
	t.Helper()
	statuses, err := state.RepoStatuses(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range statuses {
		if status.Name == repository {
			return status
		}
	}
	t.Fatalf("repository %q is missing from status", repository)
	return store.RepoStatus{}
}

func assertRecoveryJobEqual(t *testing.T, before, after store.Job) {
	t.Helper()
	equalOptionalTime := func(left, right *time.Time) bool {
		if left == nil || right == nil {
			return left == nil && right == nil
		}
		return left.Equal(*right)
	}
	if before.ID != after.ID || before.Kind != after.Kind ||
		before.Target != after.Target ||
		before.TargetTruncated != after.TargetTruncated ||
		before.Status != after.Status ||
		before.Attempts != after.Attempts || before.Error != after.Error ||
		before.ErrorTruncated != after.ErrorTruncated ||
		!before.CreatedAt.Equal(after.CreatedAt) ||
		!equalOptionalTime(before.NotBefore, after.NotBefore) ||
		before.ClaimedBy != after.ClaimedBy ||
		before.ClaimedByTruncated != after.ClaimedByTruncated ||
		!equalOptionalTime(before.ClaimedAt, after.ClaimedAt) ||
		!equalOptionalTime(before.HeartbeatAt, after.HeartbeatAt) ||
		!equalOptionalTime(before.FinishedAt, after.FinishedAt) ||
		before.Force != after.Force || before.LeaseToken != after.LeaseToken {
		t.Fatalf("restored terminal job changed: before=%+v after=%+v", before, after)
	}
}

func runRecoveryServiceStateV3Plan(
	t *testing.T,
	ctx context.Context,
	state *store.Surreal,
	begin store.ServiceStateV3Begin,
) {
	t.Helper()
	schedule := begin.Schedule
	for schedule.NextOffset < schedule.TotalItems {
		var err error
		schedule, err = state.ExpandGenerationSchedule(
			ctx, schedule.Repository, schedule.Stage, schedule.Generation,
		)
		if err != nil {
			t.Fatal(err)
		}
	}
	for {
		chunk, err := state.ClaimGenerationChunk(
			ctx, store.GenerationResourceCPU, "recovery-service-state-v3",
		)
		if err != nil {
			t.Fatal(err)
		}
		_, err = state.ProcessServiceStateV3Chunk(ctx, *chunk)
		if err != nil {
			t.Fatal(err)
		}
		if err := state.CompleteGenerationChunk(ctx, *chunk); err != nil {
			t.Fatal(err)
		}
		settled, err := state.GetGenerationSchedule(ctx, schedule.Repository, schedule.Stage)
		if err != nil {
			t.Fatal(err)
		}
		if settled.Status == store.GenerationScheduleSettled {
			return
		}
	}
}

func TestFocusedBackupRestorePreservesPublicationBytes(t *testing.T) {
	if _, err := exec.LookPath("surreal"); err != nil {
		t.Skip("surreal binary not installed")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	backupDir := filepath.Join(root, "backup")
	origin := makeOrigin(t, root)
	repository, err := phebssync.RepoName("file://" + origin)
	if err != nil {
		t.Fatal(err)
	}
	configBytes := []byte(fmt.Sprintf(`server:
  data_dir: %s
analysis_units:
  %q:
    name: recovery-service
    primary: [main.go]
`, dataDir, repository))
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := store.OpenLocalWithConfig(ctx, dataDir, recovery.ConfigDigest(configBytes))
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = st.Close(context.Background())
		}
	})
	connection := config.Connection{Name: "focused-recovery", Type: "git", URL: "file://" + origin}
	names, err := phebssync.SyncConnection(ctx, st, dataDir, connection, nil)
	if err != nil || len(names) != 1 || names[0] != repository {
		t.Fatalf("sync = %v, %v", names, err)
	}
	scope := analysisunit.Scope{
		Repository: repository, Name: "recovery-service", Primary: []string{"main.go"},
	}
	index := &indexer.Indexer{Snapshots: config.NewSnapshots(&config.Config{}),
		DataDir: dataDir,
		Bin:     zoektBinary(t), FocusedBin: focusedBinary(t),
		Store: st, AnalysisUnits: map[string]analysisunit.Scope{repository: scope},
	}
	if err := index.Index(ctx, store.Repo{Name: repository}, false); err != nil {
		t.Fatal(err)
	}
	indexDir := filepath.Join(dataDir, "index")
	before := focusedPublicationBytes(t, indexDir, repository)
	if err := os.WriteFile(
		filepath.Join(indexDir, focusedindex.PublishingName(repository)),
		[]byte(repository+"\nstale-process\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(
			indexDir,
			"phebs-focus-"+strings.Repeat("f", 64)+".manifest.json",
		),
		[]byte("{invalid\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	backupManifest, err := recovery.Create(ctx, recovery.BackupOptions{
		Options: recovery.Options{
			DataDir: dataDir, Config: configBytes, PhebsVersion: "test-version",
		},
		Output: backupDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if backupManifest.FocusedIndex != (recovery.FocusedIndexArchiveReport{
		Schema:              recovery.FocusedIndexArchiveReportSchema,
		Publications:        1,
		OmittedPublications: 1,
		StaleMarkers:        1,
	}) {
		t.Fatalf(
			"durable focused-index archive report = %+v",
			backupManifest.FocusedIndex,
		)
	}
	manifestBytes, err := os.ReadFile(filepath.Join(backupDir, recovery.ManifestName))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(
		manifestBytes,
		[]byte(`"omitted_publications":1`),
	) {
		t.Fatalf("backup manifest omitted durable archive report: %s", manifestBytes)
	}
	if err := st.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	closed = true
	if err := os.RemoveAll(dataDir); err != nil {
		t.Fatal(err)
	}
	if _, err := recovery.Restore(ctx, recovery.RestoreOptions{
		Options: recovery.Options{
			DataDir: dataDir, Config: configBytes, PhebsVersion: "test-version",
		},
		Backup: backupDir,
	}); err != nil {
		t.Fatal(err)
	}
	after := focusedPublicationBytes(t, filepath.Join(dataDir, "index"), repository)
	if len(before) != len(after) {
		t.Fatalf("focused restore inventory = %d, want %d", len(after), len(before))
	}
	for name, want := range before {
		if !bytes.Equal(after[name], want) {
			t.Fatalf("focused restore changed %q", name)
		}
	}
	if _, err := os.Lstat(filepath.Join(
		dataDir, "index", focusedindex.PublishingName(repository),
	)); !os.IsNotExist(err) {
		t.Fatalf("stale focused publication marker was restored: %v", err)
	}
	restored, err := store.OpenLocal(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = restored.Close(context.Background()) }()
	report, err := phebssync.ReconcileArtifacts(ctx, restored, dataDir, false)
	if err != nil || report.RevisionRepairs != 0 {
		t.Fatalf("focused startup reconcile = %+v, %v", report, err)
	}
}

func TestRecoveryRefusalsPrecedeExternalWork(t *testing.T) {
	root := t.TempDir()
	existingBackup := filepath.Join(root, "backup")
	if err := os.Mkdir(existingBackup, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := recovery.Create(t.Context(), recovery.BackupOptions{
		Options: recovery.Options{
			DataDir: filepath.Join(root, "missing-data"), PhebsVersion: "test-version",
		},
		Output: existingBackup,
	}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("backup refusal = %v", err)
	}

	partialTarget := filepath.Join(root, "partial-target")
	if err := os.Mkdir(partialTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(partialTarget, "partial"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := recovery.Restore(t.Context(), recovery.RestoreOptions{
		Options: recovery.Options{DataDir: partialTarget, PhebsVersion: "test-version"},
		Backup:  filepath.Join(root, "missing-backup"),
	}); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("restore refusal = %v", err)
	}
}

func TestBackupRefusesConfigThatDidNotStartServer(t *testing.T) {
	dataDir := t.TempDir()
	runtime := store.LocalRuntime{
		Schema: "phebs-surreal-runtime-v1", Token: strings.Repeat("a", 32), PID: os.Getpid(),
		Endpoint: "ws://127.0.0.1:32123", Pass: strings.Repeat("d", 64), ConfigSHA256: recovery.ConfigDigest([]byte("server config")),
		Surreal: store.SurrealIdentity{
			Path: "/not/reached", Version: "3.2.0", SHA256: "sha256:" + strings.Repeat("b", 64),
		},
	}
	cleanup, err := store.PublishLocalRuntime(dataDir, runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	output := filepath.Join(filepath.Dir(dataDir), "backup")
	_, err = recovery.Create(t.Context(), recovery.BackupOptions{
		Options: recovery.Options{DataDir: dataDir, Config: []byte("different config"), PhebsVersion: "test"},
		Output:  output,
	})
	if err == nil || !strings.Contains(err.Error(), "differs from the live server") {
		t.Fatalf("Create error = %v", err)
	}
	if _, statErr := os.Stat(output); !os.IsNotExist(statErr) {
		t.Fatalf("config mismatch created output: %v", statErr)
	}
}

func assertManifestDigests(t *testing.T, backupDir string, manifest recovery.Manifest, forbidden ...string) {
	t.Helper()
	if manifest.Schema != recovery.ManifestSchema || manifest.Store != store.CurrentStoreIdentity() ||
		manifest.Phebs.SHA256 == "" || manifest.Surreal.SHA256 == "" {
		t.Fatalf("manifest identities = %+v", manifest)
	}
	artifact, err := os.ReadFile(filepath.Join(backupDir, recovery.DatabaseName))
	if err != nil {
		t.Fatal(err)
	}
	artifactSum := sha256.Sum256(artifact)
	if got := "sha256:" + hex.EncodeToString(artifactSum[:]); got != manifest.Inventory[0].SHA256 {
		t.Fatalf("artifact digest = %s, want %s", got, manifest.Inventory[0].SHA256)
	}
	focusedArtifact, err := os.ReadFile(filepath.Join(backupDir, recovery.FocusedIndexName))
	if err != nil {
		t.Fatal(err)
	}
	focusedSum := sha256.Sum256(focusedArtifact)
	if got := "sha256:" + hex.EncodeToString(focusedSum[:]); got != manifest.Inventory[1].SHA256 {
		t.Fatalf("focused artifact digest = %s, want %s", got, manifest.Inventory[1].SHA256)
	}
	resolverArtifact, err := os.ReadFile(filepath.Join(backupDir, recovery.ResolverCatalogName))
	if err != nil {
		t.Fatal(err)
	}
	resolverSum := sha256.Sum256(resolverArtifact)
	if got := "sha256:" + hex.EncodeToString(resolverSum[:]); got != manifest.Inventory[2].SHA256 {
		t.Fatalf("resolver artifact digest = %s, want %s", got, manifest.Inventory[2].SHA256)
	}
	callerArtifact, err := os.ReadFile(filepath.Join(backupDir, recovery.CallerPublicationName))
	if err != nil {
		t.Fatal(err)
	}
	callerSum := sha256.Sum256(callerArtifact)
	if got := "sha256:" + hex.EncodeToString(callerSum[:]); got != manifest.Inventory[3].SHA256 {
		t.Fatalf("caller artifact digest = %s, want %s", got, manifest.Inventory[3].SHA256)
	}
	observationArtifact, err := os.ReadFile(filepath.Join(backupDir, recovery.ObservationPublicationName))
	if err != nil {
		t.Fatal(err)
	}
	observationSum := sha256.Sum256(observationArtifact)
	if got := "sha256:" + hex.EncodeToString(observationSum[:]); got != manifest.Inventory[4].SHA256 {
		t.Fatalf("observation artifact digest = %s, want %s", got, manifest.Inventory[4].SHA256)
	}
	relationshipArtifact, err := os.ReadFile(filepath.Join(backupDir, recovery.RelationshipPublicationName))
	if err != nil {
		t.Fatal(err)
	}
	relationshipSum := sha256.Sum256(relationshipArtifact)
	if got := "sha256:" + hex.EncodeToString(relationshipSum[:]); got != manifest.Inventory[5].SHA256 {
		t.Fatalf("relationship artifact digest = %s, want %s", got, manifest.Inventory[5].SHA256)
	}
	digestManifest := manifest
	digestManifest.ManifestSHA256 = ""
	canonical, err := json.Marshal(digestManifest)
	if err != nil {
		t.Fatal(err)
	}
	manifestSum := sha256.Sum256(canonical)
	if got := "sha256:" + hex.EncodeToString(manifestSum[:]); got != manifest.ManifestSHA256 {
		t.Fatalf("manifest digest = %s, want %s", got, manifest.ManifestSHA256)
	}
	manifestBytes, err := os.ReadFile(filepath.Join(backupDir, recovery.ManifestName))
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range forbidden {
		if strings.Contains(string(manifestBytes), value) {
			t.Fatalf("manifest leaked %q: %s", value, manifestBytes)
		}
	}
}

func makeOrigin(t *testing.T, root string) string {
	t.Helper()
	origin := filepath.Join(root, "origin")
	if err := os.Mkdir(origin, 0o700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		base := []string{"-c", "user.name=Recovery Test", "-c", "user.email=recovery@example.test", "-C", origin}
		output, err := exec.CommandContext(t.Context(), "git", append(base, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	git("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(origin, "main.go"), []byte("package main\n\nfunc RecoveryNeedle() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "main.go")
	git("commit", "-m", "recovery fixture")
	return origin
}

func recoveryServiceCatalogPublication(
	t *testing.T,
	repository, commit, sourcePath string,
) servicecatalog.Publication {
	t.Helper()
	catalog := servicecatalog.Catalog{
		Schema: servicecatalog.Schema,
		Authority: servicecatalog.Authority{
			Kind: servicecatalog.AuthorityCommitted,
			ID:   "recovery-catalog", Version: commit,
		},
		Services: []servicecatalog.Service{{
			Key: "recovery", DisplayName: "Recovery",
			Disposition: servicecatalog.DispositionAccepted,
			Origin:      servicecatalog.OriginBase,
		}},
		Memberships: []servicecatalog.Membership{{
			ServiceKey: "recovery", Path: "main.go",
			Role: servicecatalog.RolePrimary, Origin: servicecatalog.OriginBase,
		}},
		Unowned: []servicecatalog.UnownedPlacement{},
	}
	canonical, err := servicecatalog.Canonical(catalog)
	if err != nil {
		t.Fatal(err)
	}
	catalogDigest, err := servicecatalog.Digest(catalog)
	if err != nil {
		t.Fatal(err)
	}
	publication := servicecatalog.Publication{
		Schema: servicecatalog.PublicationSchema, Repository: repository,
		SourceKind: servicecatalog.SourceCommitted, SourcePath: sourcePath,
		SourceCommit:       commit,
		SourceCensusDigest: "sha256:" + strings.Repeat("e", 64),
		SourceFileCount:    1, AcceptedFileCount: 1,
		Authority: catalog.Authority, CatalogDigest: catalogDigest,
		Canonical: canonical,
	}
	publication.GenerationDigest, err =
		servicecatalog.PublicationGenerationDigest(publication)
	if err != nil {
		t.Fatal(err)
	}
	return publication
}

func requireRecoveryServiceCatalog(
	ctx context.Context,
	state store.ServiceCatalogPublicationStore,
	repository string,
) (servicecatalog.Publication, error) {
	publication, err := state.GetServiceCatalog(ctx, repository)
	if err != nil {
		return servicecatalog.Publication{}, err
	}
	return *publication, nil
}

func zoektBinary(t *testing.T) string {
	t.Helper()
	if bin, err := indexer.FindBinary(); err == nil {
		return bin
	}
	bin := filepath.Join(t.TempDir(), "zoekt-git-index")
	command := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "github.com/sourcegraph/zoekt/cmd/zoekt-git-index")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("build zoekt-git-index: %v\n%s", err, output)
	}
	return bin
}

func focusedBinary(t *testing.T) string {
	t.Helper()
	if bin, err := focusedindex.FindBinary(); err == nil {
		return bin
	}
	bin := filepath.Join(t.TempDir(), "phebs-focused-index")
	command := exec.CommandContext(
		t.Context(), "go", "build", "-o", bin,
		"github.com/bmeddeb/phebs/cmd/phebs-focused-index",
	)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("build phebs-focused-index: %v\n%s", err, output)
	}
	return bin
}

func focusedPublicationBytes(
	t *testing.T,
	indexDir, repository string,
) map[string][]byte {
	t.Helper()
	manifest, err := focusedindex.ValidateSelfContained(indexDir, repository)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{focusedindex.ManifestName(repository)}
	for _, member := range manifest.Members {
		names = append(names, member.Name, member.Name+focusedindex.MemberSuffix)
	}
	result := make(map[string][]byte, len(names))
	for _, name := range names {
		raw, err := os.ReadFile(filepath.Join(indexDir, name))
		if err != nil {
			t.Fatal(err)
		}
		result[name] = raw
	}
	return result
}

func callerPublicationBytes(
	t *testing.T,
	root string,
	manifest callerpublication.Manifest,
) map[string][]byte {
	t.Helper()
	result := make(map[string][]byte)
	for _, reference := range callerpublication.ArtifactRefs(manifest) {
		name := reference.RelativePath()
		if name == "" {
			t.Fatal("caller publication returned an invalid artifact reference")
		}
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		result[name] = raw
	}
	return result
}

func TestVerifyRejectsUndeclaredEntry(t *testing.T) {
	// The complete live path above supplies a valid fixture. This smaller test
	// pins the inventory check before any manifest or executable inspection.
	backup := t.TempDir()
	for _, name := range []string{recovery.DatabaseName, recovery.ManifestName, "extra"} {
		if err := os.WriteFile(filepath.Join(backup, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err := recovery.Verify(backup, recovery.Options{})
	if err == nil || !strings.Contains(err.Error(), "undeclared") {
		t.Fatalf("Verify error = %v", err)
	}
}

func TestVerifyContextHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := recovery.VerifyContext(
		ctx, t.TempDir(), recovery.Options{},
	); !errors.Is(err, context.Canceled) {
		t.Fatalf("VerifyContext cancellation = %v", err)
	}
}
