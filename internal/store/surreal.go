package store

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bmeddeb/phebs/internal/analysisunit"
	"github.com/bmeddeb/phebs/internal/pipelinerefusal"
	"github.com/bmeddeb/phebs/internal/readaccounting"
	"github.com/bmeddeb/phebs/internal/storeaccounting"
	"github.com/fxamacker/cbor/v2"
	surrealdb "github.com/surrealdb/surrealdb.go"
	"github.com/surrealdb/surrealdb.go/pkg/connection"
	"github.com/surrealdb/surrealdb.go/pkg/connection/gorillaws"
	"github.com/surrealdb/surrealdb.go/pkg/models"
)

//go:embed schema.surql
var schema string

// Surreal implements Store over the official SDK (WebSocket RPC).
type Surreal struct {
	db               *surrealdb.DB
	stop             func()                 // non-nil when we supervise a local child
	engine           *localEngine           // exact unreaped child, never recovered from a runtime file
	accounting       *storeCallOwner        // captured for selected background calls; ordinary opens leave nil
	claimStart       sync.Map               // GenerationResourceClass -> *generationClaimPage
	boundedJobClaims bool                   // immutable opt-in; captured before the store is exposed
	local            *publishedLocalRuntime // the descriptor a supervised local child published; nil otherwise
}

var _ Store = (*Surreal)(nil)

// OpenLocal starts a supervised surreal child storing under dataDir and
// connects to it. This is the single-node default (dev and prod).
func OpenLocal(ctx context.Context, dataDir string) (*Surreal, error) {
	return openLocal(ctx, dataDir, "", false)
}

// OpenLocalMemory is the test bootstrap seam: the identical supervised child,
// WS session, runtime descriptor, schema, and migrations as OpenLocal, but on
// SurrealDB's volatile in-process "memory" engine. Before schema batching, a
// fresh surrealkv directory paid ~6s of per-DEFINE fsync cost versus ~40ms in
// memory; those historical timings do not describe the batched implementation.
// Nothing survives Close, so production servers and any test that reopens a
// data directory must use OpenLocal.
func OpenLocalMemory(ctx context.Context, dataDir string) (*Surreal, error) {
	return openLocal(ctx, dataDir, "", true)
}

// OpenLocalWithConfig starts the production local store and binds its runtime
// descriptor to the exact raw configuration bytes used by the server. Live
// backup refuses a different config that merely points at the same data dir.
func OpenLocalWithConfig(ctx context.Context, dataDir, configSHA256 string) (*Surreal, error) {
	if !validSHA256(configSHA256) {
		return nil, errors.New("open local store: config digest is invalid")
	}
	return openLocal(ctx, dataDir, configSHA256, false)
}

// OpenLocalWithConfigAndBoundedJobClaims is the prospective selected-server
// constructor. Its caller must validate the admitted policy; a genuine SDK
// owner is required before starting the child. Existing constructors retain
// their historical claim behavior, including ordinary and earlier V3 runs.
func OpenLocalWithConfigAndBoundedJobClaims(ctx context.Context, dataDir, configSHA256 string) (*Surreal, error) {
	if !validSHA256(configSHA256) {
		return nil, errors.New("open local store: config digest is invalid")
	}
	owner, err := processStoreCallOwner()
	if err != nil {
		return nil, err
	}
	if owner == nil {
		return nil, storeaccounting.ErrConfig
	}
	if err := owner.Check(ctx); err != nil {
		return nil, err
	}
	s, err := openLocal(ctx, dataDir, configSHA256, false)
	if err != nil {
		return nil, err
	}
	s.boundedJobClaims = true
	return s, nil
}

func openLocal(ctx context.Context, dataDir, configSHA256 string, memory bool) (*Surreal, error) {
	// The owner lock is held from before the child starts until it has exited
	// (PHEBS-65); every failure below releases it through engine.stop.
	owner, err := claimLocalRuntimeOwner(dataDir)
	if err != nil {
		return nil, err
	}
	if err := CheckTransferSource(dataDir); err != nil {
		owner.release()
		return nil, err
	}
	if _, err := os.Lstat(filepath.Join(dataDir, ".phebs-postgres-id")); !errors.Is(err, os.ErrNotExist) {
		owner.release()
		return nil, errors.New("local store cannot open a postgresql data directory")
	}
	var runtime LocalRuntime
	var engine *localEngine
	if memory {
		runtime, engine, err = startOwnedEngine(ctx, "memory")
	} else {
		runtime, engine, err = startOwnedEngine(ctx, "surrealkv:"+filepath.Join(dataDir, "db"))
	}
	if err != nil {
		owner.release()
		return nil, err
	}
	engine.releaseOwner = owner.release
	stop := engine.stop
	runtime.ConfigSHA256 = configSHA256
	s, err := openLocalRoot(ctx, runtime)
	if err != nil {
		stop()
		return nil, err
	}
	removeRuntime, err := publishLocalRuntime(owner, runtime)
	if err != nil {
		_ = s.db.Close(context.Background())
		stop()
		return nil, err
	}
	engine.removeRuntime = removeRuntime
	s.engine = engine
	s.stop = stop
	s.local = &publishedLocalRuntime{dataDir: dataDir, token: runtime.Token}
	return s, nil
}

// Open connects to a running SurrealDB, selects ns/db, and applies the
// schema idempotently. Server-mode path for the fleet profile.
func Open(ctx context.Context, endpoint, user, pass, namespace, database string) (*Surreal, error) {
	owner, err := processStoreCallOwner()
	if err != nil {
		return nil, err
	}
	return openWithOwner(ctx, endpoint, user, pass, namespace, database, owner)
}

func openWithOwner(ctx context.Context, endpoint, user, pass, namespace, database string, owner *storeCallOwner) (*Surreal, error) {
	if owner != nil {
		return openExistingLocalWithOwner(ctx, endpoint, user, pass, namespace, database, owner)
	}
	db, err := surrealdb.FromEndpointURLString(ctx, endpoint)
	if err != nil {
		return nil, fmt.Errorf("connect %s: %w", endpoint, err)
	}
	return openConnected(ctx, db, user, pass, namespace, database)
}

// The selected backup path consumes only the already-validated local runtime.
// It does not widen the generic remote Open API or create missing metadata.
// The password is the supervised engine's database-bound root password from
// the 0600 runtime descriptor; the engine itself verifies it at sign-in.
func openExistingLocalWithOwner(ctx context.Context, endpoint, user, pass, namespace, database string, owner *storeCallOwner) (*Surreal, error) {
	if err := owner.Check(ctx); err != nil {
		return nil, err
	}
	u, err := url.ParseRequestURI(endpoint)
	if err != nil || user != "root" || pass == "" || namespace != "phebs" || database != "phebs" ||
		u.Scheme != "ws" || u.User != nil || u.Opaque != "" || u.Path != "" || u.RawPath != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return nil, storeaccounting.ErrConfig
	}
	host, port, err := net.SplitHostPort(u.Host)
	number, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || host != "127.0.0.1" || portErr != nil || number == 0 ||
		strconv.FormatUint(number, 10) != port || endpoint != "ws://127.0.0.1:"+port {
		return nil, storeaccounting.ErrConfig
	}
	config := connection.NewConfig(u)
	if err := config.Validate(); err != nil {
		return nil, storeaccounting.ErrConfig
	}
	selected, err := storeaccounting.NewExistingLocalSDKConnection(ctx, owner.SDKOwner, config, pass)
	if err != nil {
		return nil, err
	}
	db, err := surrealdb.FromConnection(ctx, selected)
	if err != nil {
		return nil, err
	}
	return openStoreConnection(ctx, db, nil, selected, owner, true, user, pass, namespace, database)
}

// openLocalRoot retains the same concrete SDK connection used by DB so that
// namespace-only selection sends a real null database. It is called only after
// starting our own local engine; generic remote Open keeps its existing scope
// selection and permissions requirements. pass is the engine's database-bound
// root password from its 0600 runtime descriptor.
func openLocalRoot(ctx context.Context, runtime LocalRuntime) (*Surreal, error) {
	owner, err := processStoreCallOwner()
	if err != nil {
		return nil, err
	}
	return openLocalRootWithOwner(ctx, runtime, owner)
}

func openLocalRootWithOwner(ctx context.Context, runtime LocalRuntime, owner *storeCallOwner) (*Surreal, error) {
	if owner != nil {
		if err := owner.Check(ctx); err != nil {
			return nil, err
		}
	}
	u, err := url.ParseRequestURI(runtime.Endpoint)
	if err != nil {
		return nil, fmt.Errorf("connect %s: %w", runtime.Endpoint, err)
	}
	config := connection.NewConfig(u)
	if err := config.Validate(); err != nil {
		return nil, fmt.Errorf("connect %s: invalid connection config: %w", runtime.Endpoint, err)
	}
	if u.Scheme != "ws" {
		return nil, errors.New("connect local store: expected supervised WebSocket endpoint")
	}
	var conn *gorillaws.Connection
	var selected *storeaccounting.SDKConnection
	var sdk connection.Connection
	if owner != nil {
		selected, err = storeaccounting.NewLocalSDKConnection(ctx, owner.SDKOwner, config, runtime.Pass)
		if err != nil {
			return nil, err
		}
		sdk = selected
	} else {
		conn = gorillaws.New(config)
		sdk = conn
	}
	db, err := surrealdb.FromConnection(ctx, sdk)
	if err != nil {
		if selected != nil {
			return nil, err
		}
		return nil, fmt.Errorf("connect %s: %w", runtime.Endpoint, err)
	}
	return openStoreConnection(ctx, db, conn, selected, owner, false, "root", runtime.Pass, "phebs", "phebs")
}

func openConnected(
	ctx context.Context,
	db *surrealdb.DB,
	user, pass, namespace, database string,
) (*Surreal, error) {
	return openStoreConnection(ctx, db, nil, nil, nil, false, user, pass, namespace, database)
}

func openStoreConnection(
	ctx context.Context,
	db *surrealdb.DB,
	local *gorillaws.Connection,
	selected *storeaccounting.SDKConnection,
	owner *storeCallOwner,
	existingLocal bool,
	user, pass, namespace, database string,
) (_ *Surreal, retErr error) {
	failed := true
	defer func() {
		if !failed {
			return
		}
		if err := db.Close(ctx); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("close store connection: %w", err))
		}
	}()
	if selected != nil {
		var err error
		if existingLocal {
			err = storeaccounting.InitializeExistingLocalScope(ctx, db, selected)
		} else {
			err = storeaccounting.InitializeLocalScope(ctx, db, selected)
		}
		if err != nil {
			return nil, err
		}
	} else {
		if _, err := db.SignIn(ctx, surrealdb.Auth{Username: user, Password: pass}); err != nil {
			return nil, fmt.Errorf("signin: %w", err)
		}
		if local != nil {
			if err := initializeLocalScope(ctx, db, local); err != nil {
				return nil, err
			}
		}
		if err := db.Use(ctx, namespace, database); err != nil {
			return nil, fmt.Errorf("use %s/%s: %w", namespace, database, err)
		}
	}
	s := &Surreal{db: db}
	if selected != nil {
		s.accounting = owner
	}
	if err := s.applySchema(ctx); err != nil {
		return nil, fmt.Errorf("apply schema: %w", err)
	}
	failed = false
	return s, nil
}

// initializeLocalScope makes both local metadata definition submissions
// explicit, including attempted IF NOT EXISTS writes on reopen. This does not
// classify the engine's internal KV work or replace submission accounting.
func initializeLocalScope(ctx context.Context, db *surrealdb.DB, conn *gorillaws.Connection) error {
	for i, definition := range [...]struct{ kind, query string }{
		{"namespace", "DEFINE NAMESPACE IF NOT EXISTS phebs;"},
		{"database", "DEFINE DATABASE IF NOT EXISTS phebs;"},
	} {
		if err := ctx.Err(); err != nil {
			return err
		}
		results, err := surrealdb.Query[any](ctx, db, definition.query, nil)
		if err != nil {
			return fmt.Errorf("define local %s: %w", definition.kind, err)
		}
		if results == nil || len(*results) != 1 || (*results)[0].Status != "OK" {
			return fmt.Errorf("define local %s: unexpected result shape or status", definition.kind)
		}
		if i == 0 {
			if err := connection.Send[any](conn, ctx, nil, "use", "phebs", nil); err != nil {
				return fmt.Errorf("select local namespace: %w", err)
			}
		}
	}
	return nil
}

func (s *Surreal) applySchema(ctx context.Context) error {
	if err := s.applySchemaBatch(ctx, schema, ""); err != nil {
		return err
	}
	if err := s.removeRetiredInvestigationTables(ctx); err != nil {
		return err
	}
	if err := s.migrateGenerationResourceClasses(ctx); err != nil {
		return err
	}
	if err := s.migrateServiceCatalogV3Schema(ctx); err != nil {
		return err
	}
	if err := s.migrateServiceCatalogV3LifecycleSchema(ctx); err != nil {
		return err
	}
	if err := s.migrateServiceStateV3Schema(ctx); err != nil {
		return err
	}
	if err := s.migrateCandidateControlRevisions(ctx); err != nil {
		return err
	}
	if err := s.migrateServiceStateV3SnapshotSchema(ctx); err != nil {
		return err
	}
	if err := s.migrateServiceStateV3EpochSchema(ctx); err != nil {
		return err
	}
	if err := s.migrateServiceSourceGenerationCompatibility(ctx); err != nil {
		return err
	}
	if err := s.migrateServiceCatalogV3RelationshipReferenceSchema(ctx); err != nil {
		return err
	}
	if err := s.migrateServiceRuntimeSelectorSchema(ctx); err != nil {
		return err
	}
	if err := s.applySchemaBatch(ctx, apiKeyCapabilityPreMigrationSchema, "API key capability pre-migration "); err != nil {
		return err
	}
	if err := s.migrateAPIKeyCapabilities(ctx); err != nil {
		return err
	}
	if err := s.retireInvestigationWriteCapability(ctx); err != nil {
		return err
	}
	if err := s.validateServiceRuntimeSelectorStore(ctx); err != nil {
		return err
	}
	if err := s.migrateResolverCatalogWriter(ctx); err != nil {
		return err
	}
	if err := s.migrateCallerLeafWriter(ctx); err != nil {
		return err
	}
	if err := s.migrateCallerGenerationPublications(ctx); err != nil {
		return err
	}
	if err := s.applySchemaBatch(ctx, apiKeyCapabilitySchema, "API key capability schema "); err != nil {
		return err
	}
	if err := s.applySchemaBatch(ctx, evidencePreMigrationSchema, "evidence pre-migration "); err != nil {
		return err
	}
	if err := s.migrateLegacyJobs(ctx); err != nil {
		return err
	}
	if err := s.migrateEvidenceRuns(ctx); err != nil {
		return err
	}
	if err := s.applySchemaBatch(ctx, evidenceIndexes, "evidence index "); err != nil {
		return err
	}
	return nil
}

const retiredInvestigationTablesVersion = "t46.1-retire-investigation-tables-v1"

// removeRetiredInvestigationTables drops the development-only Investigation
// product on upgrade, including Workbench state and its derived pin namespace.
func (s *Surreal) removeRetiredInvestigationTables(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	marker := models.NewRecordID("store_migration", "retired_investigation_tables")
	rows, err := storeQuery[[]apiKeyCapabilityMigrationStateRec](ctx, s.accounting, s.db,
		"SELECT version FROM $rid", map[string]any{"rid": marker}, storeRead())
	if err != nil {
		return fmt.Errorf("read retired investigation marker: %w", err)
	}
	if err := retentionQueryResultsError(rows); err != nil {
		return fmt.Errorf("read retired investigation marker: %w", err)
	}
	if len((*rows)[0].Result) > 1 {
		return errors.New("retired investigation marker is ambiguous")
	}
	if len((*rows)[0].Result) == 1 {
		row := (*rows)[0].Result[0]
		if row.Version != retiredInvestigationTablesVersion {
			return fmt.Errorf("unsupported retired investigation marker %q", row.Version)
		}
		return nil
	}
	results, err := storeQuery[any](ctx, s.accounting, s.db, `
BEGIN;
DELETE evidence_pin WHERE kind >= 'investigation-artifact:'
  AND kind < 'investigation-artifact;' RETURN NONE;
DELETE lifecycle_cursor WHERE key IN ['owner:investigations', 'owner:durable-jobs'] RETURN NONE;
REMOVE TABLE IF EXISTS investigation;
REMOVE TABLE IF EXISTS investigation_revision;
REMOVE TABLE IF EXISTS investigation_run;
REMOVE TABLE IF EXISTS investigation_run_event;
REMOVE TABLE IF EXISTS investigation_run_artifact;
REMOVE TABLE IF EXISTS investigation_artifact_owner;
REMOVE TABLE IF EXISTS investigation_artifact_owner_release;
REMOVE TABLE IF EXISTS investigation_artifact_retention_override;
REMOVE TABLE IF EXISTS investigation_decision;
REMOVE TABLE IF EXISTS investigation_disposition;
REMOVE TABLE IF EXISTS investigation_baseline_designation;
REMOVE TABLE IF EXISTS investigation_grant;
REMOVE TABLE IF EXISTS investigation_cursor;
REMOVE TABLE IF EXISTS investigation_creation;
REMOVE TABLE IF EXISTS investigation_consumer_snapshot;
REMOVE TABLE IF EXISTS investigation_consumer_edge_ledger;
REMOVE TABLE IF EXISTS investigation_review_projection;
REMOVE TABLE IF EXISTS investigation_review_item;
REMOVE TABLE IF EXISTS investigation_dossier;
REMOVE TABLE IF EXISTS investigation_watch;
REMOVE TABLE IF EXISTS investigation_watch_revision;
REMOVE TABLE IF EXISTS investigation_workbench_mutation;
REMOVE TABLE IF EXISTS investigation_workbench_disposition;
REMOVE TABLE IF EXISTS investigation_change_brief;
REMOVE TABLE IF EXISTS investigation_run_job;
UPSERT $marker SET version = $version, completed_at = time::now() RETURN NONE;
COMMIT;`, map[string]any{"marker": marker, "version": retiredInvestigationTablesVersion}, storeWrite(28))
	if err != nil {
		return fmt.Errorf("remove retired investigation tables: %w", err)
	}
	if results == nil || len(*results) == 0 {
		return errors.New("remove retired investigation tables: missing transaction result")
	}
	for index, result := range *results {
		if result.Error != nil {
			return fmt.Errorf("remove retired investigation statement %d: %s", index, result.Error.Message)
		}
	}
	return nil
}

func firstDomainRows[T any](results *[]surrealdb.QueryResult[[]T]) []T {
	for _, result := range *results {
		if len(result.Result) > 0 {
			return result.Result
		}
	}
	return nil
}

func storeTimestamp(value time.Time) time.Time {
	return value.UTC().Truncate(time.Second)
}

// applySchemaBatch groups one existing trusted definition recipe, never data
// migrations. A failed batch rolls back its formerly independent DDL prefix;
// later migration stages still run only after this whole batch succeeds.
func (s *Surreal) applySchemaBatch(ctx context.Context, definitions, statementLabel string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	count, err := schemaBatchDefinitionCount(definitions)
	if err != nil {
		return fmt.Errorf("%sdefinition batch: %w", statementLabel, err)
	}
	query := "BEGIN;\n" + definitions + "\nCOMMIT;"
	if err := ctx.Err(); err != nil {
		return err
	}
	results, err := storeQuery[any](ctx, s.accounting, s.db, query, nil, storeWrite(uint64(count)))
	if err != nil {
		return err
	}
	for i, r := range *results {
		if r.Error != nil {
			return fmt.Errorf("%sstatement %d: %s", statementLabel, i, r.Error.Message)
		}
	}
	return nil
}

// schemaBatchDefinitionCount counts our trusted literal definition operands,
// not arbitrary SurrealQL, data rows or engine KV writes. Definitions start
// at column zero, continuations are indented, and their sole semicolon ends the
// statement. A new source format requires review instead of silent rewriting.
func schemaBatchDefinitionCount(definitions string) (int, error) {
	count, open := 0, false
	for line := range strings.Lines(definitions) {
		line = strings.TrimSuffix(line, "\n")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "--") {
			continue
		}
		if !open {
			allowed := false
			for _, kind := range [...]string{"TABLE", "FIELD", "INDEX", "EVENT"} {
				if strings.HasPrefix(line, "DEFINE "+kind+" IF NOT EXISTS ") ||
					strings.HasPrefix(line, "DEFINE "+kind+" OVERWRITE ") {
					allowed = true
					break
				}
			}
			if !allowed || count == 512 {
				return 0, errors.New("unsupported trusted definition source shape or count")
			}
			count++
			open = true
		} else if line[0] != ' ' && line[0] != '\t' {
			return 0, errors.New("definition continuation must be indented")
		}
		for token := range strings.FieldsSeq(trimmed) {
			switch strings.TrimSuffix(token, ";") {
			case "BEGIN", "COMMIT", "CANCEL", "CONCURRENTLY", "DEFER", "ASYNC", "SELECT":
				return 0, errors.New("unsupported transaction or asynchronous definition clause")
			}
		}
		switch strings.Count(trimmed, ";") {
		case 0:
		case 1:
			if !strings.HasSuffix(trimmed, ";") {
				return 0, errors.New("definition terminator must end its source line")
			}
			open = false
		default:
			return 0, errors.New("definition source line has multiple terminators")
		}
	}
	if open || count == 0 {
		return 0, errors.New("empty or unterminated definition batch")
	}
	return count, nil
}

const candidateControlRevisionMigrationVersion = "t30.6b-candidate-control-v1"

func candidateControlRevisionMigrationID() models.RecordID {
	return models.NewRecordID("store_migration", "candidate_control_revision")
}

const candidateControlEmptyMigration = `
BEGIN;
LET $version = (SELECT version FROM $marker LIMIT 1)[0].version;
IF $version = NONE AND array::len(SELECT VALUE id FROM candidate_manifest_publication
 WHERE control_revision = NONE OR control_revision < 1 LIMIT 1) != 0 {
 THROW 'phebs-conflict: candidate control migration is no longer empty';
};
UPSERT $marker SET
 version = IF $version = NONE THEN $wanted ELSE $version END,
 completed_at = IF $version = NONE THEN time::now() ELSE completed_at END RETURN NONE;
COMMIT;`

// migrateCandidateControlRevisions gives pre-T30.6b derived pointers their
// initial durable control identity. The fixed completion row keeps steady-state
// startup off the publication table.
func (s *Surreal) migrateCandidateControlRevisions(ctx context.Context) error {
	complete, err := s.candidateControlRevisionMigrationComplete(ctx)
	if err != nil || complete {
		return err
	}
	empty, err := s.migrationTableEmpty(ctx, "candidate_manifest_publication", "control_revision = NONE OR control_revision < 1")
	if err != nil {
		return fmt.Errorf("migrate candidate control revisions: preflight: %w", err)
	}
	marker := candidateControlRevisionMigrationID()
	statement := `
BEGIN;
LET $version = (SELECT version FROM $marker LIMIT 1)[0].version;
UPDATE candidate_manifest_publication SET control_revision = 1
	WHERE $version = NONE
		AND (control_revision = NONE OR control_revision < 1)
	RETURN NONE;
UPSERT $marker SET
	version = IF $version = NONE THEN $wanted ELSE $version END,
	completed_at = IF $version = NONE THEN time::now() ELSE completed_at END
	RETURN NONE;
COMMIT;`
	recipe := storeUnsupported()
	if empty {
		statement = candidateControlEmptyMigration
		recipe = storeWrite(1)
	}
	results, err := storeQuery[any](ctx, s.accounting, s.db, statement, map[string]any{
		"marker": marker,
		"wanted": candidateControlRevisionMigrationVersion,
	}, recipe)
	if err != nil {
		return fmt.Errorf("migrate candidate control revisions: %w", err)
	}
	for index, result := range *results {
		if result.Error != nil {
			return fmt.Errorf(
				"migrate candidate control revisions statement %d: %s",
				index, result.Error.Message,
			)
		}
	}
	complete, err = s.candidateControlRevisionMigrationComplete(ctx)
	if err != nil {
		return err
	}
	if !complete {
		return errors.New("migrate candidate control revisions: completion marker missing")
	}
	return nil
}

func (s *Surreal) candidateControlRevisionMigrationComplete(ctx context.Context) (bool, error) {
	check, err := storeQuery[[]struct {
		Version string `json:"version"`
	}](ctx, s.accounting, s.db, "SELECT version FROM $marker", map[string]any{"marker": candidateControlRevisionMigrationID()}, storeRead())
	if err != nil {
		return false, fmt.Errorf("migrate candidate control revisions: verify: %w", err)
	}
	if check == nil || len(*check) != 1 || (*check)[0].Status != "OK" || (*check)[0].Error != nil || (*check)[0].Result == nil || len((*check)[0].Result) > 1 {
		return false, errors.New("migrate candidate control revisions: invalid marker result")
	}
	var markerVersion string
	for _, result := range *check {
		for _, row := range result.Result {
			markerVersion = row.Version
		}
	}
	if markerVersion == candidateControlRevisionMigrationVersion ||
		markerVersion == serviceRuntimeSelectorCompatibilityMigrationVersion ||
		markerVersion == serviceStateV3SnapshotCompatibilityMigrationVersion ||
		markerVersion == serviceCatalogV3SourceGenerationCompatibilityMigrationVersion {
		return true, nil
	}
	if markerVersion != "" {
		return false, fmt.Errorf(
			"migrate candidate control revisions: unsupported marker %q",
			markerVersion,
		)
	}
	return false, nil
}

// Only source-owned startup recipes call this probe. An empty observation
// authorizes no write by itself: each marker transaction repeats the predicate.
func (s *Surreal) migrationTableEmpty(ctx context.Context, table, predicate string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	results, err := storeQuery[[]models.RecordID](ctx, s.accounting, s.db,
		"SELECT VALUE id FROM "+table+" WHERE "+predicate+" LIMIT 1", nil, storeRead())
	if err != nil {
		return false, err
	}
	if results == nil || len(*results) != 1 || (*results)[0].Status != "OK" || (*results)[0].Error != nil || (*results)[0].Result == nil {
		return false, errors.New("invalid migration empty-table probe")
	}
	ids := (*results)[0].Result
	if err := validateRestoreClearIDs(ids, table, 1); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return len(ids) == 0, nil
}

const apiKeyCapabilityMigrationVersion = "t21.12-api-key-capabilities-v1"

type apiKeyCapabilityMigrationStateRec struct {
	Version string `json:"version"`
}

func apiKeyCapabilityMigrationStateID() models.RecordID {
	return models.NewRecordID("store_migration", "api_key_capabilities")
}

const apiKeyCapabilityEmptyMigration = `
BEGIN;
LET $marker_version = (SELECT version FROM $marker LIMIT 1)[0].version;
IF $marker_version = NONE AND array::len(SELECT VALUE id FROM api_key
 WHERE capabilities = NONE LIMIT 1) != 0 {
 THROW 'phebs-conflict: API key capability migration is no longer empty';
};
UPSERT $marker SET
 version = IF $marker_version = NONE THEN $version ELSE $marker_version END,
 completed_at = IF $marker_version = NONE THEN time::now() ELSE completed_at END RETURN NONE;
COMMIT;`

const apiKeyCapabilityPreMigrationSchema = `
DEFINE FIELD IF NOT EXISTS capabilities ON api_key TYPE option<array<string>>;`

const apiKeyCapabilitySchema = `
DEFINE FIELD OVERWRITE capabilities ON api_key TYPE array<string> DEFAULT []
	ASSERT $value = [];
DEFINE EVENT IF NOT EXISTS api_key_capabilities_immutable ON TABLE api_key
	WHEN $event = 'UPDATE'
	  AND $before.capabilities != NONE
	  AND $before.capabilities != $after.capabilities
	THEN {
		THROW 'phebs-permanent: API key capabilities are immutable'
	};
DEFINE EVENT IF NOT EXISTS api_key_legacy_identity_v1 ON TABLE api_key
	WHEN $event != 'DELETE'
	  AND record::id($after.id) = 'legacy-config'
	  AND $after.user_id != 'legacy-config'
	THEN {
		THROW 'phebs-permanent: retired legacy API key writer generation'
	};`

// migrateAPIKeyCapabilities gives every pre-T21.12 row the explicit empty
// capability set. The completion marker keeps steady-state Open off the key
// table. Its version is checked again inside the transaction so a concurrent
// later binary cannot have its marker overwritten by this generation.
func (s *Surreal) migrateAPIKeyCapabilities(ctx context.Context) error {
	complete, err := s.apiKeyCapabilityMigrationComplete(ctx)
	if err != nil {
		return fmt.Errorf("migrate API key capabilities: %w", err)
	}
	if complete {
		return nil
	}
	empty, err := s.migrationTableEmpty(ctx, "api_key", "capabilities = NONE")
	if err != nil {
		return fmt.Errorf("migrate API key capabilities: preflight: %w", err)
	}
	statement := `
BEGIN;
LET $marker_version = (SELECT version FROM $marker LIMIT 1)[0].version;
UPDATE api_key SET capabilities = []
	WHERE $marker_version = NONE AND capabilities = NONE RETURN NONE;
UPSERT $marker SET
	version = IF $marker_version = NONE THEN $version ELSE $marker_version END,
	completed_at = IF $marker_version = NONE
		THEN time::now() ELSE completed_at END
	RETURN NONE;
COMMIT;`
	recipe := storeUnsupported()
	if empty {
		statement = apiKeyCapabilityEmptyMigration
		recipe = storeWrite(1)
	}
	results, err := storeQuery[any](ctx, s.accounting, s.db, statement, map[string]any{
		"marker":  apiKeyCapabilityMigrationStateID(),
		"version": apiKeyCapabilityMigrationVersion,
	}, recipe)
	if err != nil {
		return fmt.Errorf("migrate API key capabilities: %w", err)
	}
	for i, result := range *results {
		if result.Error != nil {
			return fmt.Errorf(
				"migrate API key capabilities statement %d: %s",
				i,
				result.Error.Message,
			)
		}
	}
	complete, err = s.apiKeyCapabilityMigrationComplete(ctx)
	if err != nil {
		return fmt.Errorf("migrate API key capabilities: %w", err)
	}
	if !complete {
		return errors.New("migrate API key capabilities: completion marker missing")
	}
	return nil
}

func (s *Surreal) apiKeyCapabilityMigrationComplete(
	ctx context.Context,
) (bool, error) {
	results, err := storeQuery[[]apiKeyCapabilityMigrationStateRec](
		ctx,
		s.accounting,
		s.db,
		"SELECT version FROM $rid",
		map[string]any{"rid": apiKeyCapabilityMigrationStateID()},
		storeRead(),
	)
	if err != nil {
		return false, err
	}
	if results == nil || len(*results) != 1 || (*results)[0].Status != "OK" || (*results)[0].Error != nil || (*results)[0].Result == nil || len((*results)[0].Result) > 1 {
		return false, errors.New("invalid API key capability migration marker result")
	}
	for index, result := range *results {
		if result.Error != nil {
			return false, fmt.Errorf(
				"read completion marker statement %d: %s",
				index,
				result.Error.Message,
			)
		}
		for _, row := range result.Result {
			if row.Version == apiKeyCapabilityMigrationVersion {
				return true, nil
			}
			return false, fmt.Errorf(
				"unsupported completion marker version %q",
				row.Version,
			)
		}
	}
	return false, nil
}

const retiredInvestigationWriteCapabilityVersion = "t46.1-retire-investigation-write-v1"

func (s *Surreal) retireInvestigationWriteCapability(ctx context.Context) error {
	marker := models.NewRecordID("store_migration", "retired_investigation_write")
	rows, err := storeQuery[[]apiKeyCapabilityMigrationStateRec](ctx, s.accounting, s.db,
		"SELECT version FROM $rid", map[string]any{"rid": marker}, storeRead())
	if err != nil {
		return fmt.Errorf("retire Investigation write capability: %w", err)
	}
	if err := retentionQueryResultsError(rows); err != nil {
		return fmt.Errorf("retire Investigation write capability marker: %w", err)
	}
	if len((*rows)[0].Result) > 1 {
		return errors.New("retire Investigation write capability: ambiguous marker")
	}
	if len((*rows)[0].Result) == 1 {
		row := (*rows)[0].Result[0]
		if row.Version != retiredInvestigationWriteCapabilityVersion {
			return fmt.Errorf("retire Investigation write capability: unsupported marker %q", row.Version)
		}
		return nil
	}
	empty, err := s.migrationTableEmpty(ctx, "api_key", "capabilities = ['investigation:write']")
	if err != nil {
		return fmt.Errorf("retire Investigation write capability: preflight: %w", err)
	}
	statement := `
BEGIN;
REMOVE EVENT IF EXISTS api_key_capabilities_immutable ON TABLE api_key;
UPDATE api_key SET capabilities = [] WHERE capabilities = ['investigation:write'] RETURN NONE;
UPSERT $marker SET version = $version, completed_at = time::now() RETURN NONE;
COMMIT;`
	recipe := storeUnsupported()
	if empty {
		statement = `
BEGIN;
IF array::len(SELECT VALUE id FROM api_key
 WHERE capabilities = ['investigation:write'] LIMIT 1) != 0 {
 THROW 'phebs-conflict: retired Investigation write capability appeared after preflight';
};
UPSERT $marker SET version = $version, completed_at = time::now() RETURN NONE;
COMMIT;`
		recipe = storeWrite(1)
	}
	results, err := storeQuery[any](ctx, s.accounting, s.db, statement, map[string]any{
		"marker": marker, "version": retiredInvestigationWriteCapabilityVersion,
	}, recipe)
	if err != nil {
		return fmt.Errorf("retire Investigation write capability: %w", err)
	}
	if results == nil {
		return errors.New("retire Investigation write capability: missing transaction result")
	}
	for index, result := range *results {
		if result.Error != nil {
			return fmt.Errorf("retire Investigation write capability statement %d: %s", index, result.Error.Message)
		}
	}
	return nil
}

const pendingJobIndexes = `
DEFINE INDEX IF NOT EXISTS connection_sync_job_pending_key ON connection_sync_job FIELDS pending_key UNIQUE;
DEFINE INDEX IF NOT EXISTS indexing_job_pending_key ON indexing_job FIELDS pending_key UNIQUE;
DEFINE INDEX IF NOT EXISTS repo_fetch_job_pending_key ON repo_fetch_job FIELDS pending_key UNIQUE;
DEFINE INDEX IF NOT EXISTS candidate_manifest_job_pending_key ON candidate_manifest_job FIELDS pending_key UNIQUE;
DEFINE INDEX IF NOT EXISTS extraction_job_pending_key ON extraction_job FIELDS pending_key UNIQUE;
DEFINE INDEX IF NOT EXISTS resolver_catalog_job_pending_key ON resolver_catalog_job FIELDS pending_key UNIQUE;
DEFINE INDEX IF NOT EXISTS caller_leaf_job_pending_key ON caller_leaf_job FIELDS pending_key UNIQUE;
DEFINE INDEX IF NOT EXISTS typed_index_job_pending_key ON typed_index_job FIELDS pending_key UNIQUE;
`

// retiredEvidenceStoreSchemas are the writer generations this binary neither
// writes nor upgrades: they are skipped/retracted generations or have aged
// beyond the explicit two-predecessor migration window, so their rows are
// quarantined. Supported predecessors are retired for writes but upgraded
// rather than quarantined, so they are named separately and appended by
// retiredEvidenceWriterGenerations.
//
// This is the single source of truth on purpose. Four hand-maintained copies
// previously had to be advanced together, and missing one strands a published
// row against its unique published_key forever — the exact failure recorded for
// v3–v5 (see migrateEvidenceRuns).
var retiredEvidenceStoreSchemas = []string{
	"t12-store-v1", "t12-store-v2", "t12-store-v3",
	"t12-store-v4", "t12-store-v5", "t12-store-v6",
}

// retiredEvidenceWriterGenerations is every generation this binary refuses to
// write: the quarantined set plus every upgraded-in-place predecessor. A row
// at a supported predecessor is migrated forward, but nothing may create a new
// one.
func retiredEvidenceWriterGenerations() []string {
	return append(slices.Clone(retiredEvidenceStoreSchemas),
		evidencePreviousStoreSchemaVersion,
		evidenceLegacyUpgradableStoreSchemaVersion,
		evidencePreUnitUpgradableStoreSchemaVersion)
}

// surrealStringList renders a SurrealQL array literal. Every caller passes
// package constants, so a value carrying a quote or backslash is a programming
// error in this file rather than untrusted input; failing at package
// initialization is preferable to emitting SQL that silently means something
// else.
func surrealStringList(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		if strings.ContainsAny(value, "'\"\\") {
			panic("schema identifier is not a bare token: " + value)
		}
		quoted[i] = "'" + value + "'"
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// This generation-specific event is intentionally installed before migration
// and never overwritten by later generations. Unlike a field assertion, an
// older binary does not know its name and therefore cannot weaken it while
// reapplying its own schema. The synchronous THROW rolls the attempted retired
// writer mutation back in the same transaction. The compound index is likewise
// generation-named so IF NOT EXISTS is an idempotent one-time build.
var evidencePreMigrationSchema = fmt.Sprintf(`
DEFINE EVENT IF NOT EXISTS %s ON TABLE extraction_run
	WHEN $event != 'DELETE'
	  AND $after.store_schema_version IN %s
	THEN {
		THROW 'phebs-permanent: retired evidence writer generation'
	};
DEFINE INDEX IF NOT EXISTS %s ON TABLE assertion
	FIELDS run_id, predicate, object, repo, lineage, subject, assertion_id;`,
	evidenceWriterGuardEvent,
	surrealStringList(retiredEvidenceWriterGenerations()),
	reverseAssertionIndexName)

var evidenceIndexes = fmt.Sprintf(`
DEFINE FIELD OVERWRITE status ON extraction_run TYPE string
    ASSERT $value INSIDE ['staged', 'published', 'superseded', 'aborted', 'deleting']
        OR $this.evidence_format_version != '%s';
DEFINE FIELD OVERWRITE store_schema_version ON extraction_run TYPE string
	ASSERT $value NOT IN %s;
DEFINE INDEX IF NOT EXISTS extraction_run_published_key ON extraction_run FIELDS published_key UNIQUE;
DEFINE FIELD OVERWRITE status ON extraction_attempt TYPE string
    ASSERT $value INSIDE ['staged', 'published', 'aborted'];`,
	evidenceFormatVersion,
	surrealStringList(retiredEvidenceWriterGenerations()))

const (
	jobActiveMigrationVersion = "t30.6n-active-jobs-v1"
	// maxJobActiveMigrationRows is an installation-wide safety/refusal bound
	// for unsupported pre-fence active state, not a runtime queue-cardinality
	// or retention claim. The supported predecessor already has pending guards.
	// The cap is per table and excludes terminal history through the existing
	// status index; a larger legacy active set refuses instead of widening Open.
	maxJobActiveMigrationRows = 131_072
)

var durableJobKinds = [...]JobKind{
	JobSync, JobIndex, JobFetch, JobCandidate, JobExtract,
	JobResolverCatalog, JobCallerLeaf, JobTypedIndex,
}

func jobActiveMigrationID() models.RecordID {
	return models.NewRecordID("store_migration", "active_jobs")
}

type jobActiveMigrationState struct {
	Version string `json:"version"`
}

// migrateLegacyJobs reads a cap-plus-one active window through the status
// index and marks completion durably. Sorting that bounded window in Go avoids
// a server-side sort over either active or terminal history. Old rows had no
// lease or pending slot, and may contain an active job plus a successor. Keep
// the oldest pending row, cancel duplicates, then requeue only an unfenced
// active row that has no successor. Terminal rows are never selected, decoded,
// sorted, or rewritten.
func (s *Surreal) migrateLegacyJobs(ctx context.Context) error {
	complete, err := s.jobActiveMigrationComplete(ctx)
	if err != nil {
		return fmt.Errorf("migrate active jobs: %w", err)
	}
	if complete {
		return nil
	}
	missingPendingIndexes, err := s.missingPendingJobIndexes(ctx)
	if err != nil {
		return fmt.Errorf("migrate active jobs: inspect pending indexes: %w", err)
	}
	for _, kind := range missingPendingIndexes {
		nonempty, queryErr := s.jobTableNonempty(ctx, kind)
		if queryErr != nil {
			return fmt.Errorf("migrate active jobs: inspect %s: %w", kind, queryErr)
		}
		if nonempty {
			return fmt.Errorf(
				"migrate active jobs: nonempty %s lacks its required pending-key index",
				kind,
			)
		}
	}

	for _, kind := range durableJobKinds {
		jobs, err := s.listActiveJobsForMigration(ctx, kind)
		if err != nil {
			return fmt.Errorf("migrate %s: list: %w", kind, err)
		}
		pending := make(map[string]bool)
		for _, job := range jobs {
			if job.Status != StatusPending {
				continue
			}
			if pending[job.Target] {
				if err := s.updateLegacyJob(ctx, job.ID,
					`status = 'canceled', error = 'migration: duplicate pending job',
					 finished_at = time::now(), pending_key = NONE`, StatusPending); err != nil {
					return fmt.Errorf("migrate %s duplicate %s: %w", kind, job.ID, err)
				}
				continue
			}
			if err := s.updateLegacyJob(ctx, job.ID, "pending_key = $target", StatusPending,
				"target", job.Target); err != nil {
				return fmt.Errorf("migrate %s pending %s: %w", kind, job.ID, err)
			}
			pending[job.Target] = true
		}

		for _, job := range jobs {
			if (job.Status != StatusClaimed && job.Status != StatusRunning) || job.LeaseToken != "" {
				continue
			}
			if pending[job.Target] {
				if err := s.updateLegacyJob(ctx, job.ID,
					`status = 'canceled', attempts = $attempts,
					 error = 'migration: unfenced job superseded', finished_at = time::now(),
					 claimed_by = NONE, claimed_at = NONE, heartbeat_at = NONE,
					 lease_token = NONE, pending_key = NONE`, job.Status,
					"attempts", job.Attempts+1); err != nil {
					return fmt.Errorf("migrate %s superseded %s: %w", kind, job.ID, err)
				}
				continue
			}
			if err := s.updateLegacyJob(ctx, job.ID,
				`status = 'pending', attempts = $attempts,
				 error = 'requeued: legacy claim without lease', not_before = NONE,
				 claimed_by = NONE, claimed_at = NONE, heartbeat_at = NONE,
				 lease_token = NONE, pending_key = $target`, job.Status,
				"attempts", job.Attempts+1, "target", job.Target); err != nil {
				return fmt.Errorf("migrate %s active %s: %w", kind, job.ID, err)
			}
			pending[job.Target] = true
		}
	}

	if err := s.applySchemaBatch(ctx, pendingJobIndexes, "pending job index "); err != nil {
		return fmt.Errorf("migrate active jobs: install pending indexes: %w", err)
	}

	results, err := storeQuery[any](ctx, s.accounting, s.db, `
BEGIN;
LET $current = (SELECT version FROM $marker LIMIT 1)[0].version;
IF $current != NONE AND $current != $wanted {
	THROW 'phebs-permanent: unsupported active-job migration generation'
};
UPSERT $marker SET
	version = IF $current = NONE THEN $wanted ELSE $current END,
	completed_at = IF $current = NONE THEN time::now() ELSE completed_at END
	RETURN NONE;
COMMIT;`, map[string]any{
		"marker": jobActiveMigrationID(), "wanted": jobActiveMigrationVersion,
	}, storeWrite(1))
	if err != nil {
		return fmt.Errorf("migrate active jobs: record completion: %w", err)
	}
	for index, result := range *results {
		if result.Error != nil {
			return fmt.Errorf(
				"migrate active jobs: completion statement %d: %s",
				index,
				result.Error.Message,
			)
		}
	}
	complete, err = s.jobActiveMigrationComplete(ctx)
	if err != nil {
		return fmt.Errorf("migrate active jobs: verify completion: %w", err)
	}
	if !complete {
		return errors.New("migrate active jobs: completion marker missing")
	}
	return nil
}

func (s *Surreal) jobActiveMigrationComplete(ctx context.Context) (bool, error) {
	results, err := storeQuery[[]jobActiveMigrationState](ctx, s.accounting, s.db,
		"SELECT version FROM $marker LIMIT 1",
		map[string]any{"marker": jobActiveMigrationID()}, storeRead())
	if err != nil {
		return false, err
	}
	var version string
	for _, result := range *results {
		if len(result.Result) > 0 {
			version = result.Result[0].Version
		}
	}
	switch version {
	case "":
		return false, nil
	case jobActiveMigrationVersion:
		return true, nil
	default:
		return false, fmt.Errorf("unsupported marker %q", version)
	}
}

func (s *Surreal) listActiveJobsForMigration(
	ctx context.Context,
	kind JobKind,
) ([]Job, error) {
	if !validJobKind(kind) {
		return nil, fmt.Errorf("invalid job kind %q", kind)
	}
	statement := fmt.Sprintf(`SELECT id, target, status, attempts, created_at, lease_token
		FROM %s WITH INDEX %s_status
		WHERE status IN ['pending', 'claimed', 'running']
		LIMIT $limit`, kind, kind)
	results, err := storeQuery[[]jobRec](ctx, s.accounting, s.db, statement,
		map[string]any{"limit": maxJobActiveMigrationRows + 1}, storeRead())
	if err != nil {
		return nil, err
	}
	var rows []jobRec
	for _, result := range *results {
		rows = append(rows, result.Result...)
	}
	if len(rows) > maxJobActiveMigrationRows {
		return nil, fmt.Errorf(
			"active row count exceeds the per-table migration bound of %d",
			maxJobActiveMigrationRows,
		)
	}
	jobs := make([]Job, len(rows))
	for index, row := range rows {
		jobs[index] = row.toJob(kind)
	}
	slices.SortFunc(jobs, func(left, right Job) int {
		if order := left.CreatedAt.Compare(right.CreatedAt); order != 0 {
			return order
		}
		return strings.Compare(left.ID, right.ID)
	})
	return jobs, nil
}

func (s *Surreal) missingPendingJobIndexes(ctx context.Context) ([]JobKind, error) {
	missing := make([]JobKind, 0, len(durableJobKinds))
	for _, kind := range durableJobKinds {
		statement := fmt.Sprintf("INFO FOR TABLE %s", kind)
		results, err := storeQuery[map[string]any](ctx, s.accounting, s.db, statement, nil, storeRead())
		if err != nil {
			return nil, err
		}
		present := false
		for _, result := range *results {
			indexes, ok := result.Result["indexes"].(map[string]any)
			if !ok {
				continue
			}
			_, present = indexes[string(kind)+"_pending_key"]
		}
		if !present {
			missing = append(missing, kind)
		}
	}
	return missing, nil
}

func (s *Surreal) jobTableNonempty(ctx context.Context, kind JobKind) (bool, error) {
	if !validJobKind(kind) {
		return false, fmt.Errorf("invalid job kind %q", kind)
	}
	results, err := storeQuery[[]struct {
		RecID *models.RecordID `json:"id"`
	}](ctx, s.accounting, s.db, fmt.Sprintf("SELECT id FROM %s LIMIT 1", kind), nil, storeRead())
	if err != nil {
		return false, err
	}
	for _, result := range *results {
		if len(result.Result) > 0 {
			return true, nil
		}
	}
	return false, nil
}

func validJobKind(kind JobKind) bool {
	for _, candidate := range durableJobKinds {
		if kind == candidate {
			return true
		}
	}
	return false
}

type evidenceRunMigrationRec struct {
	RecID                *models.RecordID `json:"id"`
	RunID                any              `json:"run_id"`
	Repo                 any              `json:"repo"`
	Commit               any              `json:"commit"`
	UnitDigest           any              `json:"unit_digest"`
	Domain               any              `json:"domain"`
	Status               any              `json:"status"`
	StoreSchema          any              `json:"store_schema_version"`
	Format               any              `json:"evidence_format_version"`
	AmbiguousRunID       any              `json:"evidence_migration_ambiguous_run_id"`
	RetentionQuarantined any              `json:"retention_quarantined"`
	RetentionPhase       any              `json:"retention_phase"`
}

type evidenceMigrationStateRec struct {
	RecID   *models.RecordID `json:"id"`
	Version any              `json:"version"`
}

type evidencePinMigrationRec struct {
	RecID *models.RecordID `json:"id"`
	Kind  any              `json:"kind"`
}

type evidenceAttemptMigrationRec struct {
	RecID       *models.RecordID `json:"id"`
	RunID       any              `json:"run_id"`
	Repo        any              `json:"repo"`
	Commit      any              `json:"commit"`
	UnitDigest  any              `json:"unit_digest"`
	Domain      any              `json:"domain"`
	Extractor   any              `json:"extractor"`
	Status      any              `json:"status"`
	StartedAt   any              `json:"started_at"`
	StoreSchema any              `json:"store_schema_version"`
	Format      any              `json:"evidence_format_version"`
}

// retiredAttemptSchema marks an attempt row this binary will not migrate. It is
// deliberately generation-neutral: the row is inert either way, so no future
// writer bump has to advance this literal. Rows retired by earlier binaries
// carry a generation-specific marker and stay equally invisible.
const retiredAttemptSchema = "t12-store-retired-attempt"

func (s *Surreal) retireEvidenceAttempt(ctx context.Context, rid models.RecordID) error {
	if _, err := storeQuery[any](ctx, s.accounting, s.db,
		`UPDATE $rid SET store_schema_version = $retired_schema,
			evidence_migration_version = $migration RETURN NONE`,
		map[string]any{
			"rid": rid, "retired_schema": retiredAttemptSchema,
			"migration": evidenceMigrationVersion,
		}, storeWrite(1)); err != nil {
		return fmt.Errorf("retire malformed attempt: %w", err)
	}
	return nil
}

// evidenceAttemptMigrationFields validates the fields every migration path
// needs. A row failing any of them is retired rather than carried forward:
// stamping it current would make a malformed diagnostic visible.
func evidenceAttemptMigrationFields(
	row evidenceAttemptMigrationRec,
) (runID, repo, commit, domain, extractor, status string, ok bool) {
	runID, runOK := validMigrationIdentity(row.RunID)
	repo, repoOK := validMigrationIdentity(row.Repo)
	commit, commitOK := validMigrationIdentity(row.Commit)
	domain, domainOK := validMigrationIdentity(row.Domain)
	extractor, extractorOK := validMigrationIdentity(row.Extractor)
	status, statusOK := migrationString(row.Status)
	format, formatOK := migrationString(row.Format)
	ok = runOK && repoOK && commitOK && domainOK && extractorOK &&
		statusOK && (status == "staged" || status == "published" || status == "aborted") &&
		formatOK && format == evidenceFormatVersion && row.StartedAt != nil
	return runID, repo, commit, domain, extractor, status, ok
}

func validMigrationIdentity(value any) (string, bool) {
	text, ok := migrationString(value)
	return text, ok && strings.TrimSpace(text) != "" && utf8.ValidString(text) &&
		len(text) <= maxEvidenceIdentityBytes
}

// migrateEvidenceAttempts carries latest-attempt diagnostics forward from all
// supported predecessors. Their shapes need different treatment and must not be
// conflated: binding the pre-unit reshape to "the previous generation" instead
// of to its own literal is what would force a correctly keyed unit-scoped row
// into the whole-repository slot on the next bump, and hard-fail Open on the
// resulting collision.
func (s *Surreal) migrateEvidenceAttempts(ctx context.Context) error {
	if err := s.stampEvidenceAttempts(ctx); err != nil {
		return err
	}
	return s.reshapeLegacyEvidenceAttempts(ctx)
}

// stampEvidenceAttempts advances rows already written in the current shape.
// Their record id and unit digest are already correct, so the row is stamped in
// place: no move means no destination to collide with, and the pass is
// idempotent across a crash.
func (s *Surreal) stampEvidenceAttempts(ctx context.Context) error {
	for {
		results, err := storeQuery[[]evidenceAttemptMigrationRec](ctx, s.accounting, s.db,
			`SELECT id, run_id, repo, commit, unit_digest, domain, extractor, status,
				started_at, store_schema_version, evidence_format_version
			FROM extraction_attempt
			WHERE store_schema_version IN $previous_schemas
			ORDER BY id LIMIT $limit`, map[string]any{
				"previous_schemas": []string{
					evidencePreviousStoreSchemaVersion,
					evidenceLegacyUpgradableStoreSchemaVersion,
				},
				"limit": evidenceMigrationBatchSize,
			}, storeRead())
		if err != nil {
			return err
		}
		var candidates []evidenceAttemptMigrationRec
		for _, result := range *results {
			candidates = append(candidates, result.Result...)
		}
		if len(candidates) == 0 {
			return nil
		}

		for _, row := range candidates {
			if row.RecID == nil {
				return errors.New("attempt has no physical record id")
			}
			_, _, _, _, _, _, fieldsOK := evidenceAttemptMigrationFields(row)
			unitDigest, unitOK := migrationString(row.UnitDigest)
			if !fieldsOK || !unitOK ||
				(unitDigest != "" && !validSHA256Digest(unitDigest)) {
				if err := s.retireEvidenceAttempt(ctx, *row.RecID); err != nil {
					return err
				}
				continue
			}
			if _, err := storeQuery[any](ctx, s.accounting, s.db,
				`UPDATE $rid SET store_schema_version = $store_schema_version,
					evidence_migration_version = $evidence_migration_version
					WHERE store_schema_version IN $previous_schemas RETURN NONE`,
				map[string]any{
					"rid": *row.RecID,
					"previous_schemas": []string{
						evidencePreviousStoreSchemaVersion,
						evidenceLegacyUpgradableStoreSchemaVersion,
					},
					"store_schema_version":       evidenceStoreSchemaVersion,
					"evidence_migration_version": evidenceMigrationVersion,
				}, storeWrite(1)); err != nil {
				return fmt.Errorf("stamp attempt %s: %w", row.RecID, err)
			}
		}
	}
}

// reshapeLegacyEvidenceAttempts migrates the pre-unit writer, which kept one row
// per repo/domain. Every compatible row therefore belongs to the explicit
// whole-repository unit; no current repository state participates in that
// classification. This is bound to its own generation literal, not to
// "previous", because the reshape describes that writer's shape and nothing else.
func (s *Surreal) reshapeLegacyEvidenceAttempts(ctx context.Context) error {
	for {
		results, err := storeQuery[[]evidenceAttemptMigrationRec](ctx, s.accounting, s.db,
			`SELECT id, run_id, repo, commit, domain, extractor, status, started_at,
				store_schema_version, evidence_format_version
			FROM extraction_attempt
			WHERE store_schema_version = $legacy_schema
			ORDER BY id LIMIT $limit`, map[string]any{
				"legacy_schema": evidencePreUnitUpgradableStoreSchemaVersion,
				"limit":         evidenceMigrationBatchSize,
			}, storeRead())
		if err != nil {
			return err
		}
		var candidates []evidenceAttemptMigrationRec
		for _, result := range *results {
			candidates = append(candidates, result.Result...)
		}
		if len(candidates) == 0 {
			return nil
		}

		for _, row := range candidates {
			if row.RecID == nil {
				return errors.New("attempt has no physical record id")
			}
			runID, repo, commit, domain, extractor, status, fieldsOK :=
				evidenceAttemptMigrationFields(row)
			if !fieldsOK {
				if err := s.retireEvidenceAttempt(ctx, *row.RecID); err != nil {
					return err
				}
				continue
			}

			scope := ExtractionScope{
				Repository: repo,
				Commit:     commit,
				UnitDigest: "",
				Domain:     domain,
			}
			moved, err := storeQuery[[]extractionRunIdentityRec](ctx, s.accounting, s.db,
				`BEGIN;
				LET $ready = array::len(SELECT id FROM $old_rid
					WHERE store_schema_version = $legacy_schema LIMIT 1) = 1
					AND array::len(SELECT id FROM $new_rid LIMIT 1) = 0;
				DELETE $old_rid WHERE $ready RETURN NONE;
				LET $created = IF $ready THEN
					(CREATE $new_rid SET run_id = $run_id, repo = $repo, commit = $commit,
						unit_digest = '', domain = $domain, extractor = $extractor,
						status = $status, started_at = $started_at,
						store_schema_version = $store_schema_version,
						evidence_format_version = $evidence_format_version,
						evidence_migration_version = $evidence_migration_version RETURN AFTER)
					ELSE [] END;
				RETURN $created;
				COMMIT;`, map[string]any{
					"old_rid": *row.RecID, "new_rid": extractionAttemptID(scope),
					"run_id": runID, "repo": repo, "commit": commit,
					"domain": domain, "extractor": extractor,
					"status": status, "started_at": row.StartedAt,
					"legacy_schema":              evidencePreUnitUpgradableStoreSchemaVersion,
					"store_schema_version":       evidenceStoreSchemaVersion,
					"evidence_format_version":    evidenceFormatVersion,
					"evidence_migration_version": evidenceMigrationVersion,
				}, storeWrite(2))
			if err != nil {
				return fmt.Errorf("move attempt for %s: %w", repo, err)
			}
			progressed := false
			for _, result := range *moved {
				progressed = progressed || len(result.Result) == 1
			}
			if !progressed {
				// The whole-repository slot is already occupied — a current-shape
				// attempt for the same repository, commit, and domain outranks a
				// pre-unit diagnostic, so retire the legacy row instead of
				// failing Open. The retirement is itself guarded by both facts:
				// a source that changed after our read is never overwritten, and
				// a missing destination is not mislabeled as a collision.
				retired, retireErr := storeQuery[[]extractionRunIdentityRec](
					ctx, s.accounting, s.db,
					`LET $retired = UPDATE $old_rid SET
						store_schema_version = $retired_schema,
						evidence_migration_version = $migration
						WHERE store_schema_version = $legacy_schema
							AND array::len(SELECT id FROM $new_rid LIMIT 1) = 1
						RETURN AFTER;
					RETURN $retired;`,
					map[string]any{
						"old_rid":        *row.RecID,
						"new_rid":        extractionAttemptID(scope),
						"retired_schema": retiredAttemptSchema,
						"migration":      evidenceMigrationVersion,
						"legacy_schema":  evidencePreUnitUpgradableStoreSchemaVersion,
					}, storeWrite(1),
				)
				if retireErr != nil {
					return fmt.Errorf(
						"retire colliding attempt for %s: %w", repo, retireErr)
				}
				retiredRow := false
				for _, result := range *retired {
					retiredRow = retiredRow || len(result.Result) == 1
				}
				if retiredRow {
					continue
				}
				stillLegacy, checkErr := storeQuery[[]struct {
					StoreSchema string `json:"store_schema_version"`
				}](ctx, s.accounting, s.db,
					`SELECT store_schema_version FROM $rid
						WHERE store_schema_version = $legacy_schema LIMIT 1`,
					map[string]any{
						"rid":           *row.RecID,
						"legacy_schema": evidencePreUnitUpgradableStoreSchemaVersion,
					}, storeRead(),
				)
				if checkErr != nil {
					return fmt.Errorf(
						"check unchanged attempt for %s: %w", repo, checkErr)
				}
				for _, result := range *stillLegacy {
					if len(result.Result) > 0 {
						return fmt.Errorf(
							"move attempt for %s made no progress without a destination collision",
							repo,
						)
					}
				}
			}
		}
	}
}

func (s *Surreal) migrateEvidencePins(ctx context.Context, oldRunID, runID string) error {
	for {
		results, err := storeQuery[[]evidencePinMigrationRec](ctx, s.accounting, s.db,
			`SELECT id, kind FROM evidence_pin WHERE run_id = $old_run_id
				ORDER BY id LIMIT $limit`, map[string]any{
				"old_run_id": oldRunID, "limit": evidenceMigrationBatchSize,
			}, storeRead())
		if err != nil {
			return err
		}
		var pins []evidencePinMigrationRec
		for _, result := range *results {
			pins = append(pins, result.Result...)
		}
		if len(pins) == 0 {
			return nil
		}

		canonical := make([]map[string]any, 0, len(pins))
		raw := make([]map[string]any, 0, len(pins))
		for _, pin := range pins {
			if pin.RecID == nil {
				return errors.New("pin has no physical record id")
			}
			kind, kindOK := migrationString(pin.Kind)
			if !kindOK || kind == "" || kind != strings.TrimSpace(kind) ||
				!utf8.ValidString(kind) || len(kind) > maxEvidenceIdentityBytes {
				raw = append(raw, map[string]any{"rid": *pin.RecID})
				continue
			}
			canonical = append(canonical, map[string]any{
				"old_rid": *pin.RecID, "new_rid": evidencePinRecordID(runID, kind),
				"pin_key": hashIdentity("pin_", runID, kind), "kind": kind,
			})
		}

		migrationResults, err := storeQuery[any](ctx, s.accounting, s.db,
			`BEGIN;
			FOR $p IN $canonical {
				LET $old_created_at = (SELECT VALUE created_at FROM $p.old_rid LIMIT 1)[0];
				DELETE $p.old_rid RETURN NONE;
				UPSERT $p.new_rid SET pin_key = $p.pin_key, run_id = $run_id, kind = $p.kind,
					created_at = IF created_at = NONE THEN ($old_created_at ?? time::now())
						ELSE created_at END RETURN NONE;
			};
			FOR $p IN $raw {
				UPDATE $p.rid SET run_id = $run_id RETURN NONE;
			};
			COMMIT;`, map[string]any{
				"canonical": canonical, "raw": raw, "run_id": runID,
			}, storeWrite(2*uint64(len(canonical))+uint64(len(raw))))
		if err != nil {
			return err
		}
		for i, result := range *migrationResults {
			if result.Error != nil {
				return fmt.Errorf("pin batch statement %d: %s", i, result.Error.Message)
			}
		}
	}
}

func migrationString(value any) (string, bool) {
	valueString, ok := value.(string)
	return valueString, ok
}

func migrationBool(value any) (bool, bool) {
	valueBool, ok := value.(bool)
	return valueBool, ok
}

func evidenceMigrationStateID() models.RecordID {
	return models.NewRecordID("store_migration", "evidence_runs")
}

func (s *Surreal) evidenceMigrationComplete(ctx context.Context) (bool, error) {
	results, err := storeQuery[[]evidenceMigrationStateRec](ctx, s.accounting, s.db,
		"SELECT id, version FROM $rid", map[string]any{"rid": evidenceMigrationStateID()}, storeRead())
	if err != nil {
		return false, err
	}
	for _, result := range *results {
		for _, row := range result.Result {
			if version, ok := migrationString(row.Version); ok && version == evidenceMigrationVersion {
				return true, nil
			}
		}
	}
	return false, nil
}

func evidenceMigrationPhysicalID(row evidenceRunMigrationRec) (models.RecordID, string, error) {
	if row.RecID == nil {
		return models.RecordID{}, "", errors.New("row has no physical record id")
	}
	id, ok := row.RecID.ID.(string)
	if !ok || strings.TrimSpace(id) == "" || !utf8.ValidString(id) || len(id) > maxEvidenceIdentityBytes {
		return models.RecordID{}, "", errors.New("row physical record id is not bounded UTF-8")
	}
	return *row.RecID, id, nil
}

func isLegacyEvidenceStoreSchema(schema string, present bool) bool {
	return !present || schema == "" ||
		slices.Contains(retiredEvidenceStoreSchemas, schema)
}

// evidenceWriterIsUpgradable reports whether a row's writer generation is one
// this binary migrates forward in place rather than quarantines.
func evidenceWriterIsUpgradable(schema string) bool {
	return schema == evidenceStoreSchemaVersion ||
		schema == evidencePreviousStoreSchemaVersion ||
		schema == evidenceLegacyUpgradableStoreSchemaVersion ||
		schema == evidencePreUnitUpgradableStoreSchemaVersion
}

// evidenceWriterCarriesUnitDigest reports whether a row's writer generation
// recorded a per-unit extraction scope. Generations before v8 predate focused
// units entirely, so their rows belong to the explicit whole-repository scope
// and an empty unit digest is the correct reading — not a malformed one.
func evidenceWriterCarriesUnitDigest(schema string) bool {
	return schema == evidenceStoreSchemaVersion ||
		schema == evidencePreviousStoreSchemaVersion ||
		schema == evidenceLegacyUpgradableStoreSchemaVersion
}

func validEvidenceRunStatus(status string) bool {
	return status == "staged" || status == "published" || status == "superseded" ||
		status == "aborted" || status == "deleting"
}

// migrateEvidenceRuns upgrades only formats this binary understands. Rows
// from the retracted implementation and from skipped intermediate writer
// generations (v3–v5, whose per-generation upgrade passes never ran on this
// store) are retired and quarantined — a stranded published row would
// otherwise hold its unique published_key forever and block every replacement
// publication. The immediately preceding compatible writer is upgraded in
// place. Unknown future writer/format pairs are deliberately neither decoded
// nor mutated.
//
// The physical record id is authoritative. Per-row migration markers make a
// crash resume monotonically; the global marker is written only after the
// bounded candidate scan is empty, so steady-state Open never scans run rows.
func (s *Surreal) migrateEvidenceRuns(ctx context.Context) error {
	complete, err := s.evidenceMigrationComplete(ctx)
	if err != nil {
		return fmt.Errorf("migrate evidence runs: read completion marker: %w", err)
	}
	if complete {
		return nil
	}

	for {
		results, err := storeQuery[[]evidenceRunMigrationRec](ctx, s.accounting, s.db,
			`SELECT id, run_id, repo, commit, unit_digest, domain, status, store_schema_version,
				evidence_format_version, evidence_migration_ambiguous_run_id,
				retention_quarantined, retention_phase
			FROM extraction_run
			WHERE store_schema_version = NONE
			   OR NOT (type::is_string(store_schema_version))
			   OR store_schema_version = ''
			   OR store_schema_version IN $legacy_schemas
			   OR (store_schema_version IN $upgradable_predecessors
				   AND (evidence_format_version = NONE
					OR NOT (type::is_string(evidence_format_version))
					OR evidence_format_version = ''
					OR evidence_format_version = $format))
			   OR (store_schema_version = $schema
				   AND (evidence_format_version = NONE
					OR NOT (type::is_string(evidence_format_version))
					OR evidence_format_version = ''
					OR (evidence_format_version = $format AND (
						evidence_migration_version = NONE
						OR evidence_migration_version != $migration
						OR run_id = NONE OR NOT (type::is_string(run_id))
						OR run_id = '' OR run_id != record::id(id)
						OR retention_quarantined = NONE
						OR retention_quarantined NOT IN [true, false]
						OR unit_digest = NONE
						OR NOT (type::is_string(unit_digest))
						OR status = NONE OR NOT (type::is_string(status))
							OR status NOT IN ['staged', 'published', 'superseded', 'aborted', 'deleting']
							OR (status = 'deleting' AND (
								retention_phase = NONE
								OR NOT (type::is_string(retention_phase))
								OR retention_phase NOT IN ['associations', 'assertions', 'chunks', 'finalize']))
							OR (status != 'deleting' AND retention_phase != NONE)
							OR (status = 'published' AND published_key = NONE)
							OR (status != 'published' AND published_key != NONE)
							OR (retention_quarantined = true AND published_key != NONE)
							OR (evidence_migration_ambiguous_run_id != NONE AND (
								NOT (type::is_string(evidence_migration_ambiguous_run_id))
								OR evidence_migration_ambiguous_run_id = ''
								OR retention_quarantined != true))
						))))
			ORDER BY id LIMIT $limit`, map[string]any{
				"limit": evidenceMigrationBatchSize, "schema": evidenceStoreSchemaVersion,
				"upgradable_predecessors": []string{
					evidencePreviousStoreSchemaVersion,
					evidenceLegacyUpgradableStoreSchemaVersion,
					evidencePreUnitUpgradableStoreSchemaVersion,
				},
				"legacy_schemas": retiredEvidenceStoreSchemas,
				"format":         evidenceFormatVersion,
				"migration":      evidenceMigrationVersion,
			}, storeRead())
		if err != nil {
			return fmt.Errorf("migrate evidence runs: list: %w", err)
		}
		var candidates []evidenceRunMigrationRec
		for _, result := range *results {
			candidates = append(candidates, result.Result...)
		}
		if len(candidates) == 0 {
			if err := s.migrateEvidenceAttempts(ctx); err != nil {
				return fmt.Errorf("migrate evidence runs: attempts: %w", err)
			}
			if _, err := storeQuery[any](ctx, s.accounting, s.db,
				`UPSERT $rid SET version = $version, completed_at = time::now() RETURN NONE`,
				map[string]any{"rid": evidenceMigrationStateID(), "version": evidenceMigrationVersion}, storeWrite(1)); err != nil {
				return fmt.Errorf("migrate evidence runs: write completion marker: %w", err)
			}
			return nil
		}

		for _, row := range candidates {
			rid, runID, idErr := evidenceMigrationPhysicalID(row)
			if idErr != nil {
				return fmt.Errorf("migrate evidence runs: %w", idErr)
			}
			schema, schemaPresent := migrationString(row.StoreSchema)
			legacy := isLegacyEvidenceStoreSchema(schema, schemaPresent)
			if !legacy && !evidenceWriterIsUpgradable(schema) {
				return fmt.Errorf("migrate evidence run %s: candidate has unknown writer schema", runID)
			}

			oldRunID, oldRunIDPresent := migrationString(row.RunID)
			oldRunIDUsable := oldRunIDPresent && oldRunID != "" && utf8.ValidString(oldRunID) &&
				len(oldRunID) <= maxEvidenceIdentityBytes
			rewriteRunID := oldRunIDUsable && oldRunID != runID

			format, formatPresent := migrationString(row.Format)
			knownWriter := evidenceWriterIsUpgradable(schema)
			malformedFormat := knownWriter && ((formatPresent && format == "") ||
				(!formatPresent && row.Format != nil))
			// The unit digest must be read for every generation that recorded
			// one, not only the current writer: reading it only at the current
			// generation would recompute a predecessor's published_key against
			// an empty unit and collide its focused publication with the
			// whole-repository slot for the same repository, commit, and domain.
			unitDigest := ""
			if evidenceWriterCarriesUnitDigest(schema) {
				var unitOK bool
				unitDigest, unitOK = migrationString(row.UnitDigest)
				if !unitOK || (unitDigest != "" && !validSHA256Digest(unitDigest)) {
					malformedFormat = true
					unitDigest = ""
				}
			}
			status, statusPresent := migrationString(row.Status)
			retentionPhase, retentionPhasePresent := migrationString(row.RetentionPhase)
			quarantined := legacy || malformedFormat
			ambiguousMarkerPresent := row.AmbiguousRunID != nil
			ambiguousRunID, hasAmbiguousRunID := migrationString(row.AmbiguousRunID)
			hasAmbiguousRunID = hasAmbiguousRunID && ambiguousRunID != "" &&
				utf8.ValidString(ambiguousRunID) && len(ambiguousRunID) <= maxEvidenceIdentityBytes
			quarantined = quarantined || ambiguousMarkerPresent
			if !legacy {
				if existing, ok := migrationBool(row.RetentionQuarantined); ok {
					quarantined = quarantined || existing
				} else if row.RetentionQuarantined != nil {
					quarantined = true
				}
			}

			if legacy {
				switch status {
				case "published":
					status = "superseded"
				case "superseded":
					status = "superseded"
				case "staged", "aborted":
					status = "aborted"
				default:
					status = "aborted"
				}
			} else if schema != evidenceStoreSchemaVersion && status == "deleting" {
				// Restart predecessor retention from the durable owner. Proof-row
				// deletes are idempotent, and the new ledger phase then drains zero
				// rows for a pre-accounting generation.
				status = "aborted"
				retentionPhase = ""
			} else if !statusPresent || !validEvidenceRunStatus(status) ||
				(status == "deleting" && (schema != evidenceStoreSchemaVersion ||
					!retentionPhasePresent ||
					(retentionPhase != "associations" && retentionPhase != "assertions" &&
						retentionPhase != "chunks" && retentionPhase != "finalize"))) {
				status = "aborted"
				retentionPhase = ""
				quarantined = true
			} else if schema != evidenceStoreSchemaVersion && status == "staged" {
				// Pre-T40.7 staged rows have neither a trusted chunk identity nor
				// reconstructible fact charges. Preserve visible terminal history,
				// but retire incomplete work for a clean exact-generation retry.
				status = "aborted"
				retentionPhase = ""
			} else if status != "deleting" && row.RetentionPhase != nil {
				retentionPhase = ""
				quarantined = true
			}

			ambiguousOwnership := false
			if rewriteRunID && !quarantined {
				owners, ownerErr := storeQuery[[]extractionRunIdentityRec](ctx, s.accounting, s.db,
					`SELECT id FROM extraction_run
						WHERE id != $rid AND (
							id = $old_rid OR run_id = $old_run_id
							OR evidence_migration_ambiguous_run_id = $old_run_id)
						LIMIT 1`, map[string]any{
						"rid": rid, "old_rid": extractionRunID(oldRunID), "old_run_id": oldRunID,
					}, storeRead())
				if ownerErr != nil {
					return fmt.Errorf("migrate evidence run %s: ownership lookup: %w", runID, ownerErr)
				}
				for _, result := range *owners {
					ambiguousOwnership = ambiguousOwnership || len(result.Result) > 0
				}
				if ambiguousOwnership {
					rewriteRunID = false
					quarantined = true
					ambiguousRunID = oldRunID
					hasAmbiguousRunID = true
				}
			}

			// A valid old string can be repaired transactionally across all proof
			// rows only when no other physical/claiming owner exists. Missing,
			// malformed, ambiguous, or staged identities are retired rather than
			// reopened for writes.
			if !legacy && oldRunID != runID && (!oldRunIDUsable || status == "staged") {
				quarantined = true
			}
			key := ""
			if status == "published" && !quarantined {
				repo, repoOK := migrationString(row.Repo)
				commit, commitOK := migrationString(row.Commit)
				domain, domainOK := migrationString(row.Domain)
				if !repoOK || !commitOK || !domainOK ||
					repo == "" || commit == "" || domain == "" ||
					!utf8.ValidString(repo) || !utf8.ValidString(commit) || !utf8.ValidString(domain) ||
					len(repo) > maxEvidenceIdentityBytes ||
					len(commit) > maxEvidenceIdentityBytes ||
					len(domain) > maxEvidenceIdentityBytes {
					status = "superseded"
					quarantined = true
				} else {
					canonicalKey := publishedKey(ExtractionScope{
						Repository: repo,
						Commit:     commit,
						UnitDigest: unitDigest,
						Domain:     domain,
					})
					owners, lookupErr := storeQuery[[]extractionRunIdentityRec](ctx, s.accounting, s.db,
						`SELECT id FROM extraction_run
							WHERE published_key = $published_key AND id != $rid LIMIT 1`, map[string]any{
							"rid": rid, "published_key": canonicalKey,
						}, storeRead())
					if lookupErr != nil {
						return fmt.Errorf("migrate evidence run %s: publication lookup: %w", runID, lookupErr)
					}
					ownerExists := false
					for _, result := range *owners {
						ownerExists = ownerExists || len(result.Result) > 0
					}
					if ownerExists {
						status = "superseded"
					} else {
						key = canonicalKey
					}
				}
			}
			if quarantined {
				switch status {
				case "published":
					status = "superseded"
				case "staged":
					status = "aborted"
				}
				// Pre-bound or otherwise untrusted rows retain their original
				// child/pin logical ids for audit. Only bounded compatible repairs
				// are eligible to relink proof rows.
				rewriteRunID = false
			}
			// Canonicalizing a terminal claimant while intentionally retaining its
			// children under a usable old logical id must reserve that id. Without
			// the marker, a canonical physical owner could read or sweep the
			// indistinguishable proof after this row stops directly claiming it.
			if oldRunIDUsable && oldRunID != runID && !rewriteRunID {
				if hasAmbiguousRunID && ambiguousRunID != oldRunID {
					return fmt.Errorf("migrate evidence run %s: conflicting ambiguity markers %q and %q",
						runID, ambiguousRunID, oldRunID)
				}
				ambiguousRunID = oldRunID
				hasAmbiguousRunID = true
			}

			if rewriteRunID {
				pinErr := s.migrateEvidencePins(ctx, oldRunID, runID)
				if pinErr != nil {
					return fmt.Errorf("migrate evidence run %s: pins: %w", runID, pinErr)
				}
			}

			vars := map[string]any{
				"rid": rid, "run_id": runID, "old_run_id": oldRunID,
				"rewrite_run_id": rewriteRunID, "status": status,
				"store_schema_version":       evidenceStoreSchemaVersion,
				"evidence_format_version":    evidenceFormatVersion,
				"evidence_migration_version": evidenceMigrationVersion,
				"unit_digest":                unitDigest,
				"retention_quarantined":      quarantined,
				"has_published_key":          key != "", "published_key": key,
				"has_ambiguous_run_id": hasAmbiguousRunID,
				"ambiguous_run_id":     ambiguousRunID,
				"has_retention_phase":  status == "deleting" && retentionPhase != "",
				"retention_phase":      retentionPhase,
			}
			updated, updateErr := storeQuery[[]evidenceMigrationStateRec](ctx, s.accounting, s.db,
				`BEGIN;
				LET $updated = UPDATE $rid SET run_id = $run_id, status = $status,
					unit_digest = $unit_digest,
					staged_fact_count = 0,
					staged_row_count = 0,
					staged_reference_count = 0,
					staged_chunk_count = 0,
					store_schema_version = $store_schema_version,
					evidence_format_version = $evidence_format_version,
					evidence_migration_version = $evidence_migration_version,
					retention_quarantined = $retention_quarantined,
					evidence_migration_ambiguous_run_id = IF $has_ambiguous_run_id
						THEN $ambiguous_run_id ELSE NONE END,
					retention_phase = IF $has_retention_phase
						THEN $retention_phase ELSE NONE END,
					published_key = IF $has_published_key THEN $published_key ELSE NONE END
					RETURN AFTER;
				UPDATE snapshot_evidence SET run_id = $run_id
					WHERE $rewrite_run_id AND run_id = $old_run_id RETURN NONE;
				UPDATE assertion SET run_id = $run_id
					WHERE $rewrite_run_id AND run_id = $old_run_id RETURN NONE;
				UPDATE evidence_chunk SET run_id = $run_id
					WHERE $rewrite_run_id AND run_id = $old_run_id RETURN NONE;
				RETURN $updated;
				COMMIT;`, vars, storeUnsupported())
			if updateErr != nil {
				return fmt.Errorf("migrate evidence run %s: %w", runID, updateErr)
			}
			progressed := false
			for _, result := range *updated {
				progressed = progressed || len(result.Result) == 1
			}
			if !progressed {
				return fmt.Errorf("migrate evidence run %s: physical record update made no progress", runID)
			}
		}
	}
}

func (s *Surreal) updateLegacyJob(ctx context.Context, id, set string, expected JobStatus, pairs ...any) error {
	vars := map[string]any{"id": id, "expected": string(expected)}
	for i := 0; i < len(pairs); i += 2 {
		vars[pairs[i].(string)] = pairs[i+1]
	}
	results, err := storeQuery[[]jobRec](ctx, s.accounting, s.db,
		"UPDATE type::record($id) SET "+set+" WHERE status = $expected RETURN AFTER", vars, storeWrite(1))
	if err != nil {
		return err
	}
	if len(firstNonEmpty(results)) == 0 {
		return fmt.Errorf("job %q changed during migration", id)
	}
	return nil
}

func (s *Surreal) Close(ctx context.Context) error {
	if s.engine != nil {
		s.engine.mu.Lock()
		defer s.engine.mu.Unlock()
		err := s.db.Close(ctx)
		s.engine.stopLocked()
		return err
	}
	err := s.db.Close(ctx)
	if s.stop != nil {
		s.stop()
	}
	return err
}

// Probe exercises the live connection without accessing user data.
func (s *Surreal) Probe(ctx context.Context) error {
	rows, err := storeQuery[bool](ctx, s.accounting, s.db, "RETURN true", nil, storeRead())
	if err != nil || rows == nil || len(*rows) != 1 || !(*rows)[0].Result {
		return errors.New("local store unavailable")
	}
	return nil
}

// --- repos ---

// repoID builds the record id repo:⟨name⟩; passing it as a typed param
// sidesteps escaping of names like "github.com/foo/bar".
func repoID(name string) models.RecordID { return models.NewRecordID("repo", name) }

func (s *Surreal) UpsertRepo(ctx context.Context, r Repo) error {
	incarnation, err := newLeaseToken()
	if err != nil {
		return err
	}
	_, err = storeQuery[any](ctx, s.accounting, s.db,
		`UPSERT $rid SET
			typed_incarnation = typed_incarnation ?? $typed_incarnation,
			typed_source_epoch = typed_source_epoch ?? 1,
			name = $name,
			display_name = $display_name,
			clone_url = $clone_url,
			web_url = $web_url,
			default_branch = $default_branch,
			is_fork = $is_fork,
			is_archived = $is_archived,
			is_public = $is_public,
			metadata = $metadata,
			pushed_at = $pushed_at,
			external_id = $external_id,
			external_code_host_type = $external_host_type,
			external_code_host_url = $external_host_url`,
		map[string]any{
			"rid":                repoID(r.Name),
			"typed_incarnation":  incarnation,
			"name":               r.Name,
			"display_name":       r.DisplayName,
			"clone_url":          r.CloneURL,
			"web_url":            r.WebURL,
			"default_branch":     r.DefaultBranch,
			"is_fork":            r.IsFork,
			"is_archived":        r.IsArchived,
			"is_public":          r.IsPublic,
			"metadata":           r.Metadata,
			"pushed_at":          r.PushedAt,
			"external_id":        r.ExternalID,
			"external_host_type": r.ExternalHostType,
			"external_host_url":  r.ExternalHostURL,
		}, storeWrite(1))
	return err
}

func (s *Surreal) GetRepo(ctx context.Context, name string) (*Repo, error) {
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return nil, err
	}
	results, err := storeQuery[[]Repo](ctx, s.accounting, s.db,
		"SELECT * FROM $rid",
		map[string]any{"rid": repoID(name)}, storeRead())
	if err != nil {
		return nil, err
	}
	rows := (*results)[0].Result
	if len(rows) == 0 {
		return nil, fmt.Errorf("repo %q: %w", name, ErrNotFound)
	}
	if err := validateRepoAnalysisUnit(&rows[0]); err != nil {
		return nil, err
	}
	return &rows[0], nil
}

func (s *Surreal) ListRepos(ctx context.Context) ([]Repo, error) {
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return nil, err
	}
	results, err := storeQuery[[]Repo](ctx, s.accounting, s.db, "SELECT * FROM repo ORDER BY name", nil, storeRead())
	if err != nil {
		return nil, err
	}
	repositories := (*results)[0].Result
	for index := range repositories {
		if err := validateRepoAnalysisUnit(&repositories[index]); err != nil {
			return nil, err
		}
	}
	return repositories, nil
}

func validateRepoAnalysisUnit(repository *Repo) error {
	if repository == nil {
		return errors.New("repository row is nil")
	}
	if err := repository.IndexedAnalysisUnit.Validate(repository.Name); err != nil {
		return fmt.Errorf(
			"repo %q: invalid committed analysis unit: %w",
			repository.Name, err,
		)
	}
	return nil
}

func (s *Surreal) DeleteRepo(ctx context.Context, name string) error {
	// The caller has already destroyed disk artifacts, so an unretried
	// optimistic-transaction conflict would roll the repo back to live while
	// its mirror and shards are gone. Retry like every other multi-statement
	// writer in this store.
	for attempt := 0; ; attempt++ {
		vars := map[string]any{
			"rid": repoID(name), "name": name,
			"state_reconcile_stage": ServiceStateV3ReconcileStage,
			"state_activate_stage":  ServiceStateV3ActivateStage,
			"relationship_v3_stage": ServiceRelationshipV3ScheduleStage,
		}
		observed, rows, err := s.deleteRepoCensus(ctx, vars)
		if err == nil {
			statement, recipe := deleteRepoLegacySQL, storeUnsupported()
			if rows <= restoreClearRows {
				vars["deletion"] = observed
				statement, recipe = deleteRepoSelectedSQL, storeWrite(rows)
			}
			_, err = storeQuery[any](ctx, s.accounting, s.db, statement, vars, recipe)
		}
		if err != nil && isRetryable(err) && ctx.Err() == nil && attempt+1 < maxQueueRetries {
			continue
		}
		return err
	}
}

// Overflow keeps the original ordinary atomic writer. A bounded observation
// does not justify paging this online cleanup after its disk artifacts are gone.
const deleteRepoLegacySQL = `BEGIN;
UPDATE extraction_run SET status = 'superseded', published_key = NONE
    WHERE repo = $name AND status = 'published' RETURN NONE;
UPDATE extraction_run SET status = 'aborted', published_key = NONE
    WHERE repo = $name AND status = 'staged' RETURN NONE;
DELETE extraction_attempt WHERE repo = $name RETURN NONE;
DELETE extraction_domain_outcome WHERE repo = $name RETURN NONE;
UPDATE extraction_job SET status = 'canceled', error = 'repository deleting',
    finished_at = time::now(), not_before = NONE, pending_key = NONE
    WHERE target = $name AND status = 'pending' RETURN NONE;
UPDATE candidate_manifest_job SET status = 'canceled', error = 'repository deleting',
    finished_at = time::now(), not_before = NONE, pending_key = NONE
    WHERE target = $name AND status = 'pending' RETURN NONE;
UPDATE resolver_catalog_job SET status = 'canceled', error = 'repository deleting',
    finished_at = time::now(), not_before = NONE, pending_key = NONE
    WHERE target = $name AND status = 'pending' RETURN NONE;
UPDATE caller_leaf_job SET status = 'canceled', error = 'repository deleting',
    finished_at = time::now(), not_before = NONE, pending_key = NONE
    WHERE target = $name AND status = 'pending' RETURN NONE;
UPDATE generation_schedule SET status = 'superseded', updated_at = time::now()
    WHERE repository = $name AND status = 'active'
        AND stage IN [$state_reconcile_stage, $state_activate_stage,
            $relationship_v3_stage, 'typed-index'] RETURN NONE;
UPDATE service_state_v3_plan SET state = 'superseded', updated_at = time::now()
    WHERE repository = $name AND state = 'running'
        AND phase IN ['reconcile', 'activate'] RETURN NONE;
DELETE generation_schedule_current WHERE repository = $name
    AND stage IN [$state_reconcile_stage, $state_activate_stage,
        $relationship_v3_stage, 'typed-index'] RETURN NONE;
DELETE candidate_manifest_publication WHERE repository = $name RETURN NONE;
DELETE resolver_catalog_publication WHERE repository = $name RETURN NONE;
DELETE caller_generation_publication WHERE repository = $name RETURN NONE;
DELETE caller_leaf_outcome WHERE repository = $name RETURN NONE;
DELETE caller_generation_admission WHERE repository = $name RETURN NONE;
UPDATE typed_index_job SET status = 'canceled', error = 'repository deleting', finished_at = time::now(), not_before = NONE, pending_key = NONE WHERE target = $name AND status = 'pending' RETURN NONE;
DELETE typed_index_intent WHERE repository = $name RETURN NONE;
DELETE typed_index_current WHERE repository = $name RETURN NONE;
DELETE repo_permission WHERE repo = $name RETURN NONE;
DELETE repo_connection WHERE repo = $name RETURN NONE;
DELETE $rid RETURN NONE;
COMMIT;`

// Each field is the complete bounded identity vector for exactly one original
// mutation predicate. The same source expression is evaluated before the read
// returns and inside the original atomic mutation boundary.
const deleteRepoCensusSQL = `
LET $delete_repo_census = {
 published_runs: (SELECT VALUE id FROM extraction_run WHERE repo = $name AND status = 'published' ORDER BY id LIMIT 513),
 staged_runs: (SELECT VALUE id FROM extraction_run WHERE repo = $name AND status = 'staged' ORDER BY id LIMIT 513),
 attempts: (SELECT VALUE id FROM extraction_attempt WHERE repo = $name ORDER BY id LIMIT 513),
 outcomes: (SELECT VALUE id FROM extraction_domain_outcome WHERE repo = $name ORDER BY id LIMIT 513),
 extraction_jobs: (SELECT VALUE id FROM extraction_job WHERE target = $name AND status = 'pending' ORDER BY id LIMIT 513),
 candidate_jobs: (SELECT VALUE id FROM candidate_manifest_job WHERE target = $name AND status = 'pending' ORDER BY id LIMIT 513),
 resolver_jobs: (SELECT VALUE id FROM resolver_catalog_job WHERE target = $name AND status = 'pending' ORDER BY id LIMIT 513),
 caller_jobs: (SELECT VALUE id FROM caller_leaf_job WHERE target = $name AND status = 'pending' ORDER BY id LIMIT 513),
 schedules: (SELECT VALUE id FROM generation_schedule WHERE repository = $name AND status = 'active'
  AND stage IN [$state_reconcile_stage, $state_activate_stage, $relationship_v3_stage, 'typed-index'] ORDER BY id LIMIT 513),
 plans: (SELECT VALUE id FROM service_state_v3_plan WHERE repository = $name AND state = 'running'
  AND phase IN ['reconcile', 'activate'] ORDER BY id LIMIT 513),
 currents: (SELECT VALUE id FROM generation_schedule_current WHERE repository = $name
  AND stage IN [$state_reconcile_stage, $state_activate_stage, $relationship_v3_stage, 'typed-index'] ORDER BY id LIMIT 513),
 candidates: (SELECT VALUE id FROM candidate_manifest_publication WHERE repository = $name ORDER BY id LIMIT 513),
 resolvers: (SELECT VALUE id FROM resolver_catalog_publication WHERE repository = $name ORDER BY id LIMIT 513),
 callers: (SELECT VALUE id FROM caller_generation_publication WHERE repository = $name ORDER BY id LIMIT 513),
 caller_outcomes: (SELECT VALUE id FROM caller_leaf_outcome WHERE repository = $name ORDER BY id LIMIT 513),
 caller_admissions: (SELECT VALUE id FROM caller_generation_admission WHERE repository = $name ORDER BY id LIMIT 513),
 typed_jobs: (SELECT VALUE id FROM typed_index_job WHERE target = $name AND status = 'pending' ORDER BY id LIMIT 513),
 typed_intents: (SELECT VALUE id FROM typed_index_intent WHERE repository = $name ORDER BY id LIMIT 513),
 typed_currents: (SELECT VALUE id FROM typed_index_current WHERE repository = $name ORDER BY id LIMIT 513),
 permissions: (SELECT VALUE id FROM repo_permission WHERE repo = $name ORDER BY id LIMIT 513),
 connections: (SELECT VALUE id FROM repo_connection WHERE repo = $name ORDER BY id LIMIT 513)
};
`

const deleteRepoSelectedSQL = "BEGIN;\n" + deleteRepoCensusSQL + `
IF $delete_repo_census != $deletion {
 THROW 'phebs-conflict: repository deletion census changed';
};
UPDATE $deletion.published_runs SET status = 'superseded', published_key = NONE
    WHERE repo = $name AND status = 'published' RETURN NONE;
UPDATE $deletion.staged_runs SET status = 'aborted', published_key = NONE
    WHERE repo = $name AND status = 'staged' RETURN NONE;
DELETE $deletion.attempts WHERE repo = $name RETURN NONE;
DELETE $deletion.outcomes WHERE repo = $name RETURN NONE;
UPDATE $deletion.extraction_jobs SET status = 'canceled', error = 'repository deleting',
    finished_at = time::now(), not_before = NONE, pending_key = NONE
    WHERE target = $name AND status = 'pending' RETURN NONE;
UPDATE $deletion.candidate_jobs SET status = 'canceled', error = 'repository deleting',
    finished_at = time::now(), not_before = NONE, pending_key = NONE
    WHERE target = $name AND status = 'pending' RETURN NONE;
UPDATE $deletion.resolver_jobs SET status = 'canceled', error = 'repository deleting',
    finished_at = time::now(), not_before = NONE, pending_key = NONE
    WHERE target = $name AND status = 'pending' RETURN NONE;
UPDATE $deletion.caller_jobs SET status = 'canceled', error = 'repository deleting',
    finished_at = time::now(), not_before = NONE, pending_key = NONE
    WHERE target = $name AND status = 'pending' RETURN NONE;
UPDATE $deletion.schedules SET status = 'superseded', updated_at = time::now()
    WHERE repository = $name AND status = 'active'
        AND stage IN [$state_reconcile_stage, $state_activate_stage,
            $relationship_v3_stage, 'typed-index'] RETURN NONE;
UPDATE $deletion.plans SET state = 'superseded', updated_at = time::now()
    WHERE repository = $name AND state = 'running'
        AND phase IN ['reconcile', 'activate'] RETURN NONE;
DELETE $deletion.currents WHERE repository = $name
    AND stage IN [$state_reconcile_stage, $state_activate_stage,
        $relationship_v3_stage, 'typed-index'] RETURN NONE;
DELETE $deletion.candidates WHERE repository = $name RETURN NONE;
DELETE $deletion.resolvers WHERE repository = $name RETURN NONE;
DELETE $deletion.callers WHERE repository = $name RETURN NONE;
DELETE $deletion.caller_outcomes WHERE repository = $name RETURN NONE;
DELETE $deletion.caller_admissions WHERE repository = $name RETURN NONE;
UPDATE $deletion.typed_jobs SET status = 'canceled', error = 'repository deleting', finished_at = time::now(), not_before = NONE, pending_key = NONE WHERE target = $name AND status = 'pending' RETURN NONE;
DELETE $deletion.typed_intents WHERE repository = $name RETURN NONE;
DELETE $deletion.typed_currents WHERE repository = $name RETURN NONE;
DELETE $deletion.permissions WHERE repo = $name RETURN NONE;
DELETE $deletion.connections WHERE repo = $name RETURN NONE;
DELETE $rid RETURN NONE;
COMMIT;`

type deleteRepoObservation struct {
	TypedJobs        []models.RecordID `json:"typed_jobs" cbor:"typed_jobs"`
	TypedIntents     []models.RecordID `json:"typed_intents" cbor:"typed_intents"`
	TypedCurrents    []models.RecordID `json:"typed_currents" cbor:"typed_currents"`
	PublishedRuns    []models.RecordID `json:"published_runs" cbor:"published_runs"`
	StagedRuns       []models.RecordID `json:"staged_runs" cbor:"staged_runs"`
	Attempts         []models.RecordID `json:"attempts" cbor:"attempts"`
	Outcomes         []models.RecordID `json:"outcomes" cbor:"outcomes"`
	ExtractionJobs   []models.RecordID `json:"extraction_jobs" cbor:"extraction_jobs"`
	CandidateJobs    []models.RecordID `json:"candidate_jobs" cbor:"candidate_jobs"`
	ResolverJobs     []models.RecordID `json:"resolver_jobs" cbor:"resolver_jobs"`
	CallerJobs       []models.RecordID `json:"caller_jobs" cbor:"caller_jobs"`
	Schedules        []models.RecordID `json:"schedules" cbor:"schedules"`
	Plans            []models.RecordID `json:"plans" cbor:"plans"`
	Currents         []models.RecordID `json:"currents" cbor:"currents"`
	Candidates       []models.RecordID `json:"candidates" cbor:"candidates"`
	Resolvers        []models.RecordID `json:"resolvers" cbor:"resolvers"`
	Callers          []models.RecordID `json:"callers" cbor:"callers"`
	CallerOutcomes   []models.RecordID `json:"caller_outcomes" cbor:"caller_outcomes"`
	CallerAdmissions []models.RecordID `json:"caller_admissions" cbor:"caller_admissions"`
	Permissions      []models.RecordID `json:"permissions" cbor:"permissions"`
	Connections      []models.RecordID `json:"connections" cbor:"connections"`
}

func (s *Surreal) deleteRepoCensus(ctx context.Context, vars map[string]any) (deleteRepoObservation, uint64, error) {
	if err := ctx.Err(); err != nil {
		return deleteRepoObservation{}, 0, err
	}
	results, err := storeQuery[[]deleteRepoObservation](ctx, s.accounting, s.db,
		deleteRepoCensusSQL+"RETURN [$delete_repo_census];", vars, storeRead())
	if err != nil {
		return deleteRepoObservation{}, 0, err
	}
	observations, err := generationCensusRows(ctx, results, 1)
	if err != nil {
		return deleteRepoObservation{}, 0, err
	}
	if len(observations) != 1 {
		return deleteRepoObservation{}, 0, errors.New("repository deletion census: invalid observation count")
	}
	observed := observations[0]
	rows := uint64(1) // the final supplied repo RID, even if its row is absent
	for _, field := range [...]struct {
		ids   []models.RecordID
		table string
	}{
		{observed.PublishedRuns, "extraction_run"}, {observed.StagedRuns, "extraction_run"},
		{observed.Attempts, "extraction_attempt"}, {observed.Outcomes, "extraction_domain_outcome"},
		{observed.ExtractionJobs, "extraction_job"}, {observed.CandidateJobs, "candidate_manifest_job"},
		{observed.ResolverJobs, "resolver_catalog_job"}, {observed.CallerJobs, "caller_leaf_job"},
		{observed.Schedules, "generation_schedule"}, {observed.Plans, "service_state_v3_plan"},
		{observed.Currents, "generation_schedule_current"}, {observed.Candidates, "candidate_manifest_publication"},
		{observed.Resolvers, "resolver_catalog_publication"}, {observed.Callers, "caller_generation_publication"},
		{observed.CallerOutcomes, "caller_leaf_outcome"}, {observed.CallerAdmissions, "caller_generation_admission"},
		{observed.TypedJobs, "typed_index_job"}, {observed.TypedIntents, "typed_index_intent"}, {observed.TypedCurrents, "typed_index_current"},
		{observed.Permissions, "repo_permission"}, {observed.Connections, "repo_connection"},
	} {
		if field.ids == nil || len(field.ids) > restoreClearRows+1 {
			return deleteRepoObservation{}, 0, errors.New("repository deletion census: invalid identity array")
		}
		if err := validateRestoreClearIDs(field.ids[:min(len(field.ids), restoreClearRows)], field.table, restoreClearRows); err != nil {
			return deleteRepoObservation{}, 0, err
		}
		if len(field.ids) > restoreClearRows {
			if err := validateRestoreClearIDs(field.ids[restoreClearRows:], field.table, 1); err != nil {
				return deleteRepoObservation{}, 0, err
			}
		}
		rows += uint64(len(field.ids))
	}
	if err := ctx.Err(); err != nil {
		return deleteRepoObservation{}, 0, err
	}
	return observed, rows, nil
}

// SetRepoDeleting retires complete caller authority when deletion begins. A
// true-to-false reactivation atomically coalesces a forced caller successor so
// a failed cleanup cannot make the repository live between state and queue
// commits; an already-active false-to-false refresh remains queue-neutral.
func (s *Surreal) SetRepoDeleting(ctx context.Context, name string, deleting bool) error {
	vars := map[string]any{
		"rid": repoID(name), "repository": name, "deleting": deleting,
		"caller_migration_rid":     callerGenerationPublicationMigrationID(),
		"caller_migration_version": callerGenerationPublicationMigrationVersion,
	}
	census, err := s.repoDeletingCensus(ctx, vars)
	if err != nil {
		return err
	}
	rows := uint64(1 + len(census.Callers)) // explicit repo UPDATE plus selected caller IDs
	reactivated := !deleting && len(census.Before) == 1 && *census.Before[0]
	if len(census.Callers) == 1 {
		rows++ // explicit repo revision UPDATE
	}
	if reactivated {
		rows += 2 // one caller successor body/ID and its explicit repo projection
	}
	descriptor := storeWrite(rows)
	prefix := "BEGIN;\n"
	retirement := "DELETE caller_generation_publication WHERE repository = $repository RETURN BEFORE"
	pending := `(SELECT id, created_at FROM caller_leaf_job
		WHERE pending_key = $repository AND status = 'pending'
		ORDER BY created_at LIMIT 1)[0].id`
	callerRevision := `(UPDATE $rid SET caller_publication_revision =
		(caller_publication_revision ?? 0) + 1 RETURN AFTER)`
	callerUpdate := `(UPDATE $pending_caller SET force = true,
		recovery_lease = NONE RETURN AFTER)`
	callerCreate := `(CREATE caller_leaf_job CONTENT {
		target: $repository,
		status: 'pending',
		attempts: 0,
		created_at: time::now(),
		pending_key: $repository,
		force: true
	} RETURN AFTER)`
	callerFanout := "IF $reactivated = false THEN [] ELSE IF $pending_caller != NONE THEN " + callerUpdate + " ELSE " + callerCreate + " END"
	projection := projectCallerJobSQL
	if rows > restoreClearRows {
		// Preserve ordinary atomic retirement; the selected lane cannot submit
		// an unbounded native predicate as an invented 512-row operand vector.
		descriptor = storeUnsupported()
	} else {
		vars["deleting_census"] = census
		vars["retiring_callers"] = census.Callers
		prefix += repoDeletingCensusSQL + `
IF $current_deleting_census != $deleting_census {
	THROW 'phebs-conflict: repository deletion census changed'
};
`
		retirement = "DELETE $retiring_callers RETURN BEFORE"
		pending = "$current_deleting_census.pending[0]"
		// The accepted source submission contains only its observed write
		// operands. An omitted branch cannot leave a fixed UPDATE/CREATE in
		// the submitted SQL while claiming that operand was never submitted.
		if len(census.Callers) != 1 {
			callerRevision = "[]"
		}
		switch {
		case !reactivated:
			callerFanout, projection = "[]", ""
		case len(census.Pending) == 1:
			callerFanout = "IF $reactivated THEN " + callerUpdate + " ELSE [] END"
		default:
			callerFanout = "IF $reactivated THEN " + callerCreate + " ELSE [] END"
		}
	}
	results, err := storeQuery[[]Repo](ctx, s.accounting, s.db,
		prefix+`
LET $caller_writer_ok = array::len(SELECT id FROM $caller_migration_rid
	WHERE version = $caller_migration_version LIMIT 1) = 1;
IF $caller_writer_ok = false {
	THROW 'phebs-permanent: caller-generation publication writer is not active'
};
LET $before = (SELECT deleting FROM $rid)[0];
LET $updated = UPDATE $rid SET deleting = $deleting RETURN AFTER;
LET $retired_caller = IF $deleting AND array::len($updated) = 1 THEN
	(`+retirement+`)
	ELSE [] END;
LET $caller_revision = IF array::len($retired_caller) = 1 THEN
	`+callerRevision+`
	ELSE [] END;
LET $final = IF array::len($retired_caller) = 1 THEN
	$caller_revision ELSE $updated END;
LET $reactivated = array::len($updated) = 1 AND $deleting = false
	AND ($before.deleting ?? false) = true;
LET $pending_caller = IF $reactivated THEN
	`+pending+`
	ELSE NONE END;
LET $caller_fanout = `+callerFanout+`;
LET $caller_projected = IF $reactivated AND array::len($caller_fanout) = 1
	THEN $caller_fanout[0] ELSE NONE END;`+projection+`
RETURN IF array::len($final) = 1
	AND (array::len($retired_caller) = 0
		OR array::len($caller_revision) = 1)
	AND ($reactivated = false OR array::len($caller_fanout) = 1)
	THEN $final ELSE [] END;
COMMIT;`,
		vars, descriptor)
	if err != nil {
		return err
	}
	if len(firstDomainRows(results)) == 0 {
		return fmt.Errorf("repo %q: %w", name, ErrNotFound)
	}
	return nil
}

// The identical native observation is repeated before the mutation. Only the
// deleting flag affects the branch: unrelated repo fields need no echo.
const repoDeletingCensusSQL = `
LET $deleting_before = SELECT VALUE (deleting ?? false) FROM $rid;
LET $current_deleting_census = {
	before: $deleting_before,
	callers: (SELECT VALUE id FROM caller_generation_publication
		WHERE $deleting AND array::len($deleting_before) = 1
			AND repository = $repository ORDER BY id LIMIT 513),
	pending: (SELECT VALUE id FROM (SELECT id, created_at FROM caller_leaf_job
		WHERE $deleting = false AND array::len($deleting_before) = 1
			AND $deleting_before[0] = true
			AND pending_key = $repository AND status = 'pending'
		ORDER BY created_at LIMIT 1))
};
`

type repoDeletingObservation struct {
	Before  []*bool           `json:"before" cbor:"before"`
	Callers []models.RecordID `json:"callers" cbor:"callers"`
	Pending []models.RecordID `json:"pending" cbor:"pending"`
}

func (s *Surreal) repoDeletingCensus(ctx context.Context, vars map[string]any) (repoDeletingObservation, error) {
	results, err := storeQuery[[]repoDeletingObservation](ctx, s.accounting, s.db,
		repoDeletingCensusSQL+"RETURN [$current_deleting_census];", vars, storeRead())
	if err != nil {
		return repoDeletingObservation{}, err
	}
	rows, err := generationCensusRows(ctx, results, 2)
	if err != nil {
		return repoDeletingObservation{}, err
	}
	if len(rows) != 1 || rows[0].Before == nil || len(rows[0].Before) > 1 ||
		len(rows[0].Before) == 1 && rows[0].Before[0] == nil ||
		rows[0].Callers == nil || len(rows[0].Callers) > restoreClearRows+1 || rows[0].Pending == nil {
		return repoDeletingObservation{}, errors.New("repository deletion census: invalid observation")
	}
	if len(rows[0].Callers) <= restoreClearRows {
		if err := validateRestoreClearIDs(rows[0].Callers, "caller_generation_publication", restoreClearRows); err != nil {
			return repoDeletingObservation{}, err
		}
	}
	if err := validateRestoreClearIDs(rows[0].Pending, string(JobCallerLeaf), 1); err != nil {
		return repoDeletingObservation{}, err
	}
	if err := ctx.Err(); err != nil {
		return repoDeletingObservation{}, err
	}
	return rows[0], nil
}

func (s *Surreal) SetRepoIndexed(ctx context.Context, name, commitHash string, at time.Time) error {
	return s.SetRepoIndexedRevisions(ctx, name, commitHash, []IndexedRevision{{
		Selector: "HEAD", Branch: "HEAD", Commit: commitHash,
	}}, at)
}

func (s *Surreal) SetRepoIndexedRevisions(ctx context.Context, name, defaultCommit string, revisions []IndexedRevision, at time.Time) error {
	return s.SetRepoIndexedState(ctx, name, defaultCommit, revisions, nil, at)
}

func (s *Surreal) SetRepoIndexedState(
	ctx context.Context,
	name, defaultCommit string,
	revisions []IndexedRevision,
	unit *analysisunit.State,
	at time.Time,
) error {
	for attempt := 0; ; attempt++ {
		err := s.setRepoIndexedStateOnce(ctx, name, defaultCommit, revisions, unit, at)
		conflict, known := repoIndexCensusConflict(err)
		if conflict && known &&
			ctx.Err() == nil && attempt+1 < maxQueueRetries {
			continue
		}
		return err
	}
}

func (s *Surreal) setRepoIndexedStateOnce(
	ctx context.Context,
	name,
	defaultCommit string,
	revisions []IndexedRevision,
	unit *analysisunit.State,
	at time.Time,
) error {
	if err := unit.Validate(name); err != nil {
		return fmt.Errorf("repo %q: analysis unit: %w", name, err)
	}
	vars := map[string]any{
		"rid": repoID(name), "name": name, "hash": defaultCommit,
		"revisions": revisions, "at": at, "unit_digest": "",
		"publication_rid":             candidateManifestPublicationID(name),
		"evidence_store_schema":       evidenceStoreSchemaVersion,
		"evidence_format":             evidenceFormatVersion,
		"evidence_migration":          evidenceMigrationVersion,
		"max_evidence_identity_bytes": maxEvidenceIdentityBytes,
		"caller_migration_rid":        callerGenerationPublicationMigrationID(),
		"caller_migration_version":    callerGenerationPublicationMigrationVersion,
	}
	if unit != nil {
		vars["unit"] = analysisunit.CloneState(unit)
		vars["unit_digest"] = unit.Digest
	}
	census, censusSQL, err := s.repoIndexCensus(ctx, vars, false)
	if err != nil {
		return err
	}
	rows := census.writeRows()
	descriptor := storeWrite(rows)
	fence := ""
	catalogDelete := "DELETE resolver_catalog_publication WHERE repository = $name"
	callerDelete := "DELETE caller_generation_publication WHERE repository = $name"
	candidateWrite := "IF $identity_changed { DELETE $publication_rid RETURN NONE };"
	publishedTarget, stagedTarget := "extraction_run", "extraction_run"
	attemptTarget, outcomeTarget := "extraction_attempt", "extraction_domain_outcome"
	evidenceWrite := repoIndexEvidenceWriteSQL
	callerWrite := repoIndexCallerWriteSQL
	if rows > restoreClearRows {
		// The ordinary lane keeps its original atomic predicates. Selected
		// accounting refuses before submitting an unknown/oversize target set.
		descriptor = storeUnsupported()
	} else {
		vars["index_census"] = census
		fence = censusSQL + repoIndexCensusFenceSQL
		catalogDelete, callerDelete = "DELETE $index_census.catalogs", "DELETE $index_census.callers"
		publishedTarget, stagedTarget = "$index_census.published", "$index_census.staged"
		attemptTarget, outcomeTarget = "$index_census.attempts", "$index_census.outcomes"
		if !*census.Branches.Retire {
			candidateWrite = ""
		}
		if !*census.Branches.Revision {
			evidenceWrite = "$updated"
		}
		if len(census.Callers) != 1 {
			callerWrite = "[]"
		}
	}
	unitValue := "NONE"
	if unit != nil {
		unitValue = "$unit"
	}
	fanout := repoIndexFanoutSQL(census, rows <= restoreClearRows)
	statement := `BEGIN;
LET $caller_writer_ok = array::len(SELECT id FROM $caller_migration_rid
	WHERE version = $caller_migration_version LIMIT 1) = 1;
IF $caller_writer_ok = false {
	THROW 'phebs-permanent: caller-generation publication writer is not active'
};` + fence + `
LET $before = (SELECT indexed_commit_hash, indexed_analysis_unit, typed_source_epoch FROM $rid)[0];
LET $typed_source_changed = ($before.indexed_commit_hash ?? '') != $hash
	OR $before.indexed_analysis_unit != ` + unitValue + `;
` + typedSourceEpochGuardSQL + `
LET $updated = UPDATE $rid SET typed_source_epoch = $typed_source_epoch, indexed_commit_hash = $hash,
	indexed_revisions = $revisions, indexed_analysis_unit = ` + unitValue + `,
	indexed_at = $at, latest_indexing_job_status = 'done' RETURN AFTER;
LET $scope_unchanged = ($before.indexed_commit_hash ?? '') = $hash
	AND ($before.indexed_analysis_unit.digest ?? '') = $unit_digest;
LET $same_scope_state_changed = array::len($updated) = 1
	AND $scope_unchanged
	AND $before.indexed_analysis_unit != ` + unitValue + `;
LET $identity_changed = array::len($updated) = 1
	AND ($scope_unchanged = false OR $same_scope_state_changed);
LET $retired_catalog = IF $identity_changed THEN
	(` + catalogDelete + ` RETURN BEFORE)
	ELSE [] END;
LET $retired_caller = IF $identity_changed THEN
	(` + callerDelete + ` RETURN BEFORE)
	ELSE [] END;
` + candidateWrite + `
IF $same_scope_state_changed {
	UPDATE ` + publishedTarget + ` SET status = 'superseded', published_key = NONE
		WHERE repo = $name AND commit = $hash AND unit_digest = $unit_digest
			AND status = 'published'
			AND store_schema_version = $evidence_store_schema
			AND evidence_format_version = $evidence_format
			AND retention_quarantined = false
			AND run_id = record::id(id)
			AND ` + evidenceRunHasNoAmbiguousClaimantSQL + ` RETURN NONE;
	UPDATE ` + stagedTarget + ` SET status = 'aborted', published_key = NONE
		WHERE repo = $name AND commit = $hash AND unit_digest = $unit_digest
			AND status = 'staged'
			AND store_schema_version = $evidence_store_schema
			AND evidence_format_version = $evidence_format
			AND retention_quarantined = false
			AND run_id = record::id(id)
			AND ` + evidenceRunHasNoAmbiguousClaimantSQL + ` RETURN NONE;
	DELETE ` + attemptTarget + `
		WHERE repo = $name AND commit = $hash AND unit_digest = $unit_digest
			AND store_schema_version = $evidence_store_schema
			AND evidence_format_version = $evidence_format
			AND evidence_migration_version = $evidence_migration
		RETURN NONE
	;
	DELETE ` + outcomeTarget + `
		WHERE repo = $name RETURN NONE
};
LET $final = IF $identity_changed THEN
	` + evidenceWrite + `
	ELSE $updated END;
LET $caller_revision = IF array::len($retired_caller) = 1 THEN
	` + callerWrite + `
	ELSE [] END;
` + fanout + `
RETURN IF array::len($final) = 1
	AND (array::len($retired_catalog) = 0
		OR array::len($catalog_fanout) = 1)
	AND (array::len($retired_caller) = 0
		OR array::len($caller_revision) = 1)
	THEN $final ELSE [] END;
COMMIT;`
	results, err := storeQuery[[]Repo](ctx, s.accounting, s.db,
		statement, vars, descriptor)
	if err != nil {
		return err
	}
	updated := firstDomainRows(results)
	if len(updated) == 0 {
		return fmt.Errorf("repo %q: %w", name, ErrNotFound)
	}
	if err := validateRepoAnalysisUnit(&updated[0]); err != nil {
		return err
	}
	return nil
}

func (s *Surreal) ClearRepoIndexState(ctx context.Context, name string) error {
	for attempt := 0; ; attempt++ {
		err := s.clearRepoIndexStateOnce(ctx, name)
		conflict, known := repoIndexCensusConflict(err)
		if conflict && known &&
			ctx.Err() == nil && attempt+1 < maxQueueRetries {
			continue
		}
		return err
	}
}

func (s *Surreal) clearRepoIndexStateOnce(ctx context.Context, name string) error {
	vars := map[string]any{
		"rid":                      repoID(name),
		"publication_rid":          candidateManifestPublicationID(name),
		"catalog_rid":              resolverCatalogPublicationID(name),
		"caller_rid":               callerGenerationPublicationID(name),
		"name":                     name,
		"caller_migration_rid":     callerGenerationPublicationMigrationID(),
		"caller_migration_version": callerGenerationPublicationMigrationVersion,
	}

	census, censusSQL, err := s.repoIndexCensus(ctx, vars, true)
	if err != nil {
		return err
	}
	rows := census.writeRows()
	descriptor := storeWrite(rows)
	fence := ""
	catalogDelete := "DELETE resolver_catalog_publication WHERE repository = $name"
	callerDelete := "DELETE caller_generation_publication WHERE repository = $name"
	candidateWrite := "IF array::len($updated) = 1 { DELETE $publication_rid RETURN NONE };"
	outcomeDelete := "DELETE extraction_domain_outcome WHERE repo = $name"
	evidenceWrite := repoIndexEvidenceWriteSQL
	callerWrite := repoIndexCallerWriteSQL
	if rows > restoreClearRows {
		descriptor = storeUnsupported()
	} else {
		vars["index_census"] = census
		fence = censusSQL + repoIndexCensusFenceSQL
		catalogDelete, callerDelete = "DELETE $index_census.catalogs", "DELETE $index_census.callers"
		outcomeDelete = "DELETE $index_census.outcomes"
		if !*census.Branches.Retire {
			candidateWrite = ""
		}
		if !*census.Branches.Revision {
			evidenceWrite = "$updated"
		}
		if len(census.Callers) != 1 {
			callerWrite = "[]"
		}
	}
	fanout := repoIndexFanoutSQL(census, rows <= restoreClearRows)
	statement := `BEGIN;
LET $caller_writer_ok = array::len(SELECT id FROM $caller_migration_rid
	WHERE version = $caller_migration_version LIMIT 1) = 1;
IF $caller_writer_ok = false {
	THROW 'phebs-permanent: caller-generation publication writer is not active'
};` + fence + `
LET $before = (SELECT indexed_commit_hash, indexed_analysis_unit, typed_source_epoch FROM $rid)[0];
LET $publication = (SELECT id FROM $publication_rid)[0];
LET $catalog = (SELECT id FROM $catalog_rid)[0];
LET $caller = (SELECT id FROM $caller_rid)[0];
LET $visibility_changed = ($before != NONE
	AND (($before.indexed_commit_hash ?? '') != ''
		OR $before.indexed_analysis_unit != NONE))
	OR $publication != NONE OR $catalog != NONE OR $caller != NONE;
LET $typed_source_changed = ($before.indexed_commit_hash ?? '') != ''
	OR $before.indexed_analysis_unit != NONE;
` + typedSourceEpochGuardSQL + `
LET $updated = UPDATE $rid SET typed_source_epoch = $typed_source_epoch, indexed_commit_hash = NONE, indexed_revisions = NONE,
	indexed_analysis_unit = NONE, indexed_at = NONE RETURN AFTER;
LET $retired_catalog = IF array::len($updated) = 1 THEN
	(` + catalogDelete + ` RETURN BEFORE)
	ELSE [] END;
LET $retired_caller = IF array::len($updated) = 1 THEN
	(` + callerDelete + ` RETURN BEFORE)
	ELSE [] END;
` + candidateWrite + `
IF array::len($updated) = 1 {
	` + outcomeDelete + ` RETURN NONE
};
LET $final = IF array::len($updated) = 1 AND $visibility_changed THEN
	` + evidenceWrite + `
	ELSE $updated END;
LET $caller_revision = IF array::len($retired_caller) = 1 THEN
	` + callerWrite + `
	ELSE [] END;
` + fanout + `
RETURN IF array::len($final) = 1
	AND (array::len($retired_catalog) = 0
		OR array::len($catalog_fanout) = 1)
	AND (array::len($retired_caller) = 0
		OR array::len($caller_revision) = 1)
	THEN $final ELSE [] END;
COMMIT;`
	results, err := storeQuery[[]Repo](ctx, s.accounting, s.db, statement, vars, descriptor)
	if err != nil {
		return err
	}
	if len(firstDomainRows(results)) == 0 {
		return fmt.Errorf("repo %q: %w", name, ErrNotFound)
	}
	return nil
}

// The concrete census keeps native branch/value semantics. The
// prior scope stays raw CBOR so an ordinary imported value is never coerced.
// Six ID arrays accept one overflow sentinel apiece, not a response-byte or
// scan bound. In particular the inherited ambiguous-run predicates still scan
// their actual claimant sets.
type repoIndexObservation struct {
	Before    []cbor.RawMessage  `json:"before" cbor:"before"`
	Branches  repoIndexBranches  `json:"branches" cbor:"branches"`
	Catalogs  []models.RecordID  `json:"catalogs" cbor:"catalogs"`
	Callers   []models.RecordID  `json:"callers" cbor:"callers"`
	Published []models.RecordID  `json:"published" cbor:"published"`
	Staged    []models.RecordID  `json:"staged" cbor:"staged"`
	Attempts  []models.RecordID  `json:"attempts" cbor:"attempts"`
	Outcomes  []models.RecordID  `json:"outcomes" cbor:"outcomes"`
	Pending   []repoIndexPending `json:"pending" cbor:"pending"`
}

type repoIndexBranches struct {
	Retire   *bool `json:"retire" cbor:"retire"`
	Repair   *bool `json:"repair" cbor:"repair"`
	Revision *bool `json:"revision" cbor:"revision"`
	Outcomes *bool `json:"outcomes" cbor:"outcomes"`
}

type repoIndexPending struct {
	ID         models.RecordID `json:"id" cbor:"id"`
	Projection models.RecordID `json:"projection" cbor:"projection"`
}

func (c repoIndexObservation) writeRows() uint64 {
	rows := uint64(1 + len(c.Catalogs) + len(c.Callers) + len(c.Published) +
		len(c.Staged) + len(c.Attempts) + len(c.Outcomes))
	if *c.Branches.Retire {
		rows++ // supplied candidate-publication pointer
	}
	if *c.Branches.Revision {
		rows++ // supplied repo evidence-revision UPDATE
	}
	if len(c.Callers) == 1 {
		rows++ // supplied repo caller-revision UPDATE
	}
	if len(c.Catalogs) == 1 {
		rows += 2 // actual pending ID or CREATE body, plus its supplied repo RID
	}
	return rows
}

const repoIndexPendingTargetSQL = `(SELECT id, created_at FROM resolver_catalog_job
		WHERE pending_key = $name AND status = 'pending'
		ORDER BY created_at LIMIT 1)[0].id`

const repoIndexEvidenceWriteSQL = `(UPDATE $rid
	SET evidence_revision = (evidence_revision ?? 0) + 1 RETURN AFTER)`

const repoIndexCallerWriteSQL = `(UPDATE $rid
	SET caller_publication_revision = (caller_publication_revision ?? 0) + 1 RETURN AFTER)`

// Bounded mutations submit only the actual echoed branch operands. In
// particular a pending UPDATE never carries an unused CREATE body, and an
// inactive fanout carries neither a job nor a projection write.
func repoIndexFanoutSQL(census repoIndexObservation, bounded bool) string {
	const update = `(UPDATE $pending_catalog SET force = true, recovery_lease = NONE RETURN AFTER)`
	const create = `(CREATE resolver_catalog_job CONTENT {
		target: $name, status: 'pending', attempts: 0,
		created_at: time::now(), pending_key: $name, force: true
	} RETURN AFTER)`
	if !bounded {
		return `
LET $pending_catalog = IF array::len($retired_catalog) = 1 THEN ` + repoIndexPendingTargetSQL + ` ELSE NONE END;
LET $catalog_fanout = IF array::len($retired_catalog) != 1 THEN []
	ELSE IF $pending_catalog != NONE THEN ` + update + ` ELSE ` + create + ` END;
` + projectResolverJobSQL
	}
	if len(census.Catalogs) != 1 {
		return "LET $pending_catalog = NONE; LET $catalog_fanout = [];"
	}
	write := create
	if len(census.Pending) == 1 {
		write = update
	}
	return `
LET $pending_catalog = IF array::len($retired_catalog) = 1 THEN $index_census.pending[0].id ELSE NONE END;
LET $catalog_fanout = IF array::len($retired_catalog) != 1 THEN [] ELSE ` + write + ` END;
` + repoIndexResolverProjectionSQL
}

// The pinned SDK joins native statement errors, including aborted statements
// before the actual THROW. Retry only an all-QueryError tree containing this
// exact conflict; any unknown/transport leaf keeps the outcome uncertain.
func repoIndexCensusConflict(err error) (conflict, known bool) {
	switch err := err.(type) {
	case *surrealdb.QueryError:
		if err == nil {
			return false, false
		}
		return err.Message == "phebs-conflict: repository index census changed" ||
			err.Message == "An error occurred: phebs-conflict: repository index census changed", true
	case interface{ Unwrap() []error }:
		for _, child := range err.Unwrap() {
			matched, complete := repoIndexCensusConflict(child)
			if !complete {
				return false, false
			}
			conflict = conflict || matched
		}
		return conflict, true
	default:
		return false, false
	}
}

const repoIndexCensusFenceSQL = `
IF $current_index_census != $index_census
	OR array::len(array::distinct($index_census.catalogs)) != array::len($index_census.catalogs)
	OR array::len(array::distinct($index_census.callers)) != array::len($index_census.callers)
	OR array::len(array::distinct($index_census.published)) != array::len($index_census.published)
	OR array::len(array::distinct($index_census.staged)) != array::len($index_census.staged)
	OR array::len(array::distinct($index_census.attempts)) != array::len($index_census.attempts)
	OR array::len(array::distinct($index_census.outcomes)) != array::len($index_census.outcomes) {
	THROW 'phebs-conflict: repository index census changed'
};
`

// Only the target expression differs from the shared domain projection. A
// coalesced legacy pending row can name a repo other than its pending_key.
const repoIndexResolverProjectionSQL = `
LET $resolver_projected = IF array::len($catalog_fanout) = 1
	THEN $catalog_fanout[0] ELSE NONE END;
IF $resolver_projected != NONE {
	UPDATE $index_projection
	SET latest_resolver_job = $resolver_projected.id,
		latest_resolver_job_created_at = $resolver_projected.created_at,
		latest_resolver_job_projection_version = 't40r1-resolver-job-latest-v1'
	WHERE latest_resolver_job_created_at = NONE
		OR latest_resolver_job_created_at < $resolver_projected.created_at
		OR (latest_resolver_job_created_at = $resolver_projected.created_at
			AND latest_resolver_job < $resolver_projected.id)
	RETURN NONE;
};`

func (s *Surreal) repoIndexCensus(ctx context.Context, vars map[string]any, clearing bool) (repoIndexObservation, string, error) {
	unitValue := "NONE"
	if _, ok := vars["unit"]; ok {
		unitValue = "$unit"
	}
	branches := `
LET $index_scope = ($index_before[0].indexed_commit_hash ?? '') = $hash
	AND ($index_before[0].indexed_analysis_unit.digest ?? '') = $unit_digest;
LET $index_repair = array::len($index_before) = 1 AND $index_scope
	AND $index_before[0].indexed_analysis_unit != ` + unitValue + `;
LET $index_branches = {
	retire: array::len($index_before) = 1 AND (!$index_scope OR $index_repair),
	repair: $index_repair,
	revision: array::len($index_before) = 1 AND (!$index_scope OR $index_repair),
	outcomes: $index_repair
};
`
	if clearing {
		branches = `
LET $index_scope = false;
LET $index_repair = false;
LET $index_branches = {
	retire: array::len($index_before) = 1,
	repair: false,
	revision: array::len($index_before) = 1 AND (
		($index_before[0].indexed_commit_hash ?? '') != ''
		OR $index_before[0].indexed_analysis_unit != NONE
		OR array::len(SELECT id FROM $publication_rid) != 0
		OR array::len(SELECT id FROM $catalog_rid) != 0
		OR array::len(SELECT id FROM $caller_rid) != 0),
	outcomes: array::len($index_before) = 1
};
`
	}
	evidenceSelections := `
	published: (SELECT VALUE id FROM extraction_run
		WHERE $index_branches.repair AND repo = $name AND commit = $hash AND unit_digest = $unit_digest
			AND status = 'published' AND store_schema_version = $evidence_store_schema
			AND evidence_format_version = $evidence_format AND retention_quarantined = false
			AND run_id = record::id(id) AND ` + evidenceRunHasNoAmbiguousClaimantSQL + `
		ORDER BY id LIMIT 513),
	staged: (SELECT VALUE id FROM extraction_run
		WHERE $index_branches.repair AND repo = $name AND commit = $hash AND unit_digest = $unit_digest
			AND status = 'staged' AND store_schema_version = $evidence_store_schema
			AND evidence_format_version = $evidence_format AND retention_quarantined = false
			AND run_id = record::id(id) AND ` + evidenceRunHasNoAmbiguousClaimantSQL + `
		ORDER BY id LIMIT 513),
	attempts: (SELECT VALUE id FROM extraction_attempt
		WHERE $index_branches.repair AND repo = $name AND commit = $hash AND unit_digest = $unit_digest
			AND store_schema_version = $evidence_store_schema AND evidence_format_version = $evidence_format
			AND evidence_migration_version = $evidence_migration ORDER BY id LIMIT 513),
`
	if clearing {
		evidenceSelections = "published: [], staged: [], attempts: [],"
	}
	sql := `
LET $index_before = SELECT indexed_commit_hash, indexed_analysis_unit FROM $rid;
` + branches + `
LET $index_catalogs = SELECT VALUE id FROM resolver_catalog_publication
	WHERE $index_branches.retire AND repository = $name ORDER BY id LIMIT 513;
LET $index_pending = SELECT id, type::record('repo', target) AS projection
	FROM (SELECT id, created_at, target FROM resolver_catalog_job
		WHERE array::len($index_catalogs) = 1 AND pending_key = $name AND status = 'pending'
		ORDER BY created_at LIMIT 1);
LET $current_index_census = {
	before: $index_before,
	branches: $index_branches,
	catalogs: $index_catalogs,
	callers: (SELECT VALUE id FROM caller_generation_publication
		WHERE $index_branches.retire AND repository = $name ORDER BY id LIMIT 513),
` + evidenceSelections + `
	outcomes: (SELECT VALUE id FROM extraction_domain_outcome
		WHERE $index_branches.outcomes AND repo = $name ORDER BY id LIMIT 513),
	pending: $index_pending
};
`
	results, err := storeQuery[[]repoIndexObservation](ctx, s.accounting, s.db,
		sql+"RETURN [$current_index_census];", vars, storeRead())
	if err != nil {
		return repoIndexObservation{}, "", err
	}
	rows, err := generationCensusRows(ctx, results, 7)
	if err != nil {
		return repoIndexObservation{}, "", err
	}
	if len(rows) != 1 || rows[0].Before == nil || len(rows[0].Before) > 1 ||
		rows[0].Branches.Retire == nil || rows[0].Branches.Repair == nil ||
		rows[0].Branches.Revision == nil || rows[0].Branches.Outcomes == nil ||
		rows[0].Pending == nil || len(rows[0].Pending) > 1 {
		return repoIndexObservation{}, "", errors.New("repository index census: invalid observation")
	}
	census := rows[0]
	if len(census.Before) == 1 && (len(census.Before[0]) == 0 || census.Before[0][0]>>5 != 5) ||
		len(census.Before) == 0 && (*census.Branches.Retire || *census.Branches.Repair ||
			*census.Branches.Revision || *census.Branches.Outcomes) ||
		!*census.Branches.Retire && (len(census.Catalogs) != 0 || len(census.Callers) != 0) ||
		!*census.Branches.Repair && (len(census.Published) != 0 || len(census.Staged) != 0 || len(census.Attempts) != 0) ||
		!*census.Branches.Outcomes && len(census.Outcomes) != 0 ||
		len(census.Catalogs) != 1 && len(census.Pending) != 0 ||
		clearing && (*census.Branches.Repair || *census.Branches.Retire != (len(census.Before) == 1) ||
			*census.Branches.Outcomes != *census.Branches.Retire) ||
		!clearing && (*census.Branches.Revision != *census.Branches.Retire ||
			*census.Branches.Outcomes != *census.Branches.Repair ||
			*census.Branches.Repair && !*census.Branches.Retire) {
		return repoIndexObservation{}, "", errors.New("repository index census: inconsistent branch")
	}
	for _, selection := range []struct {
		ids   []models.RecordID
		table string
	}{
		{census.Catalogs, "resolver_catalog_publication"},
		{census.Callers, "caller_generation_publication"},
		{census.Published, "extraction_run"}, {census.Staged, "extraction_run"},
		{census.Attempts, "extraction_attempt"}, {census.Outcomes, "extraction_domain_outcome"},
	} {
		if selection.ids == nil || len(selection.ids) > restoreClearRows+1 {
			return repoIndexObservation{}, "", errors.New("repository index census: invalid target array")
		}
		accepted := min(len(selection.ids), restoreClearRows)
		if err := validateRestoreClearIDs(selection.ids[:accepted], selection.table, restoreClearRows); err != nil {
			return repoIndexObservation{}, "", err
		}
		if accepted < len(selection.ids) {
			if err := validateRestoreClearIDs(selection.ids[accepted:], selection.table, 1); err != nil {
				return repoIndexObservation{}, "", err
			}
		}
	}
	vars["index_projection"] = vars["rid"] // a newly created successor uses the supplied name
	if len(census.Pending) == 1 {
		pending := census.Pending[0]
		if err := validateRestoreClearIDs([]models.RecordID{pending.ID}, string(JobResolverCatalog), 1); err != nil {
			return repoIndexObservation{}, "", err
		}
		if err := validateRestoreClearIDs([]models.RecordID{pending.Projection}, "repo", 1); err != nil {
			return repoIndexObservation{}, "", err
		}
		vars["index_projection"] = pending.Projection
	}
	if err := ctx.Err(); err != nil {
		return repoIndexObservation{}, "", err
	}
	return census, sql, nil
}

// --- connection membership + status ---

const repoConnectionSelection = "SELECT VALUE id FROM repo_connection WHERE connection = $conn ORDER BY id LIMIT 513"
const staleRepoConnectionSelection = "SELECT VALUE id FROM repo_connection WHERE connection NOT IN $keep ORDER BY id LIMIT 513"

// Membership replacement stays atomic. The extra read supplies real deletion
// operands; the transaction repeats it before deleting. Larger ordinary sets
// retain the legacy transaction, while selected mode cannot guess their size.
func (s *Surreal) repoConnectionCensus(ctx context.Context, selection string, vars map[string]any) ([]models.RecordID, error) {
	results, err := storeQuery[[]models.RecordID](ctx, s.accounting, s.db, selection, vars, storeRead())
	if err != nil {
		return nil, err
	}
	if results == nil || len(*results) != 1 || (*results)[0].Status != "OK" ||
		(*results)[0].Error != nil || (*results)[0].Result == nil {
		return nil, errors.New("connection membership census is unavailable")
	}
	ids := (*results)[0].Result
	if len(ids) > restoreClearRows+1 {
		return nil, errors.New("connection membership census exceeds sentinel")
	}
	if len(ids) <= restoreClearRows {
		if err := validateRestoreClearIDs(ids, "repo_connection", restoreClearRows); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return ids, nil
}

func (s *Surreal) SetRepoConnections(ctx context.Context, conn string, repos []string) error {
	// A successful empty listing clears old membership. SurrealQL FOR
	// requires an array, while a nil Go slice is encoded as NULL.
	if repos == nil {
		repos = []string{}
	}
	vars := map[string]any{"conn": conn, "repos": repos}
	ids, err := s.repoConnectionCensus(ctx, repoConnectionSelection, vars)
	if err != nil {
		return err
	}
	if len(ids) == 0 && len(repos) == 0 {
		return nil
	}
	statement := `
BEGIN;
DELETE repo_connection WHERE connection = $conn;
FOR $r IN $repos { CREATE repo_connection CONTENT { connection: $conn, repo: $r } };
COMMIT;`
	recipe := storeUnsupported()
	if len(ids) <= restoreClearRows && len(repos) <= restoreClearRows-len(ids) {
		vars["ids"] = ids
		statement = `BEGIN;
LET $actual = ` + repoConnectionSelection + `;
IF $actual != $ids OR array::len(array::distinct($ids)) != array::len($ids) {
 THROW 'phebs-conflict: connection membership census changed';
};
FOR $rid IN $ids { DELETE $rid RETURN NONE; };
FOR $r IN $repos { CREATE repo_connection CONTENT { connection: $conn, repo: $r } };
COMMIT;`
		recipe = storeWrite(uint64(len(ids) + len(repos)))
	}
	_, err = storeQuery[any](ctx, s.accounting, s.db, statement, vars, recipe)
	return err
}

func (s *Surreal) PruneConnections(ctx context.Context, keep []string) error {
	vars := map[string]any{"keep": keep}
	ids, err := s.repoConnectionCensus(ctx, staleRepoConnectionSelection, vars)
	if err != nil || len(ids) == 0 {
		return err
	}
	statement, recipe := "DELETE repo_connection WHERE connection NOT IN $keep", storeUnsupported()
	if len(ids) <= restoreClearRows {
		vars["ids"] = ids
		statement = `BEGIN;
LET $actual = ` + staleRepoConnectionSelection + `;
IF $actual != $ids OR array::len(array::distinct($ids)) != array::len($ids) {
 THROW 'phebs-conflict: connection prune census changed';
};
FOR $rid IN $ids { DELETE $rid RETURN NONE; };
COMMIT;`
		recipe = storeWrite(uint64(len(ids)))
	}
	_, err = storeQuery[any](ctx, s.accounting, s.db, statement, vars, recipe)
	return err
}

func (s *Surreal) GetRepoConnections(ctx context.Context, repo string) ([]string, error) {
	memb, err := storeQuery[[]struct {
		Connection string `json:"connection"`
	}](ctx, s.accounting, s.db, "SELECT connection FROM repo_connection WHERE repo = $repo",
		map[string]any{"repo": repo}, storeRead())
	if err != nil {
		return nil, err
	}
	// A missing ownership answer must never authorize orphan deletion.
	if memb == nil || len(*memb) != 1 || (*memb)[0].Status != "OK" || (*memb)[0].Error != nil || (*memb)[0].Result == nil {
		return nil, errors.New("invalid repository ownership result")
	}
	var conns []string
	for _, m := range (*memb)[0].Result {
		conns = append(conns, m.Connection)
	}
	return conns, nil
}

const indexingJobProjectionVersion = "t30.6n-indexing-job-latest-v1"
const extractionJobProjectionVersion = "t40r1-extraction-job-latest-v1"
const callerJobProjectionVersion = "t40r1-caller-job-latest-v1"
const resolverJobProjectionVersion = "t40r1-resolver-job-latest-v1"

type repoStatusRec struct {
	Repo
	ProjectedJob                         *jobRec `json:"projected_job"`
	LatestIndexJobProjectionVersion      string  `json:"latest_index_job_projection_version"`
	ProjectedExtractionJob               *jobRec `json:"projected_extraction_job"`
	LatestExtractionJobProjectionVersion string  `json:"latest_extraction_job_projection_version"`
	ProjectedCallerJob                   *jobRec `json:"projected_caller_job"`
	LatestCallerJobProjectionVersion     string  `json:"latest_caller_job_projection_version"`
	ProjectedResolverJob                 *jobRec `json:"projected_resolver_job"`
	LatestResolverJobProjectionVersion   string  `json:"latest_resolver_job_projection_version"`
}

var _ CallerJobProjectionStore = (*Surreal)(nil)

func callerJobProjection(row repoStatusRec) (JobProjectionState, *CallerJobProjection) {
	if row.LatestCallerJobProjectionVersion != callerJobProjectionVersion ||
		row.ProjectedCallerJob == nil {
		return JobProjectionUnavailable, nil
	}
	job := row.ProjectedCallerJob.toJob(JobCallerLeaf)
	if job.ID == "" || job.Target != row.Name || job.TargetTruncated {
		return JobProjectionUnavailable, nil
	}
	return JobProjectionExact, &CallerJobProjection{
		Status: job.Status, Attempts: job.Attempts,
	}
}

func resolverJobProjection(row repoStatusRec) (JobProjectionState, *ResolverJobProjection) {
	if row.LatestResolverJobProjectionVersion != resolverJobProjectionVersion ||
		row.ProjectedResolverJob == nil {
		return JobProjectionUnavailable, nil
	}
	job := row.ProjectedResolverJob.toJob(JobResolverCatalog)
	if job.ID == "" || job.Target != row.Name || job.TargetTruncated {
		return JobProjectionUnavailable, nil
	}
	return JobProjectionExact, &ResolverJobProjection{
		Status: job.Status, Attempts: job.Attempts,
	}
}

// GetResolverJobProjection reads only one repository's creation-linked
// resolver-catalog job — the caller pipeline's immediate upstream — with the
// same single-record discipline as the caller read.
func (s *Surreal) GetResolverJobProjection(
	ctx context.Context,
	repository string,
) (JobProjectionState, *ResolverJobProjection, error) {
	results, err := storeQuery[[]repoStatusRec](ctx, s.accounting, s.db, `
		SELECT name, latest_resolver_job_projection_version, {
			id: latest_resolver_job,
			target: IF type::is_string(latest_resolver_job.target)
				THEN string::slice(latest_resolver_job.target, 0, $max_target_characters)
				ELSE '' END,
			target_truncated: IF type::is_string(latest_resolver_job.target)
				THEN string::len(latest_resolver_job.target) > $max_target_characters
				ELSE false END,
			status: latest_resolver_job.status,
			attempts: latest_resolver_job.attempts,
			created_at: latest_resolver_job.created_at
		} AS projected_resolver_job FROM $repository`, map[string]any{
		"repository":            repoID(repository),
		"max_target_characters": MaxJobHistoryTargetCharacters,
	}, storeRead())
	if err != nil {
		return JobProjectionUnavailable, nil, fmt.Errorf(
			"get resolver job projection: %w", err,
		)
	}
	if results == nil || len(*results) != 1 {
		return JobProjectionUnavailable, nil, errors.New(
			"get resolver job projection: invalid query result",
		)
	}
	rows := (*results)[0].Result
	if len(rows) == 0 {
		return JobProjectionUnavailable, nil, fmt.Errorf(
			"repo %q: %w", repository, ErrNotFound,
		)
	}
	state, projection := resolverJobProjection(rows[0])
	return state, projection, nil
}

// GetCallerJobProjection reads only one repository's creation-linked caller
// job. It never scans caller history or materializes unrelated repositories.
func (s *Surreal) GetCallerJobProjection(
	ctx context.Context,
	repository string,
) (JobProjectionState, *CallerJobProjection, error) {
	results, err := storeQuery[[]repoStatusRec](ctx, s.accounting, s.db, `
		SELECT name, latest_caller_job_projection_version, {
			id: latest_caller_job,
			target: IF type::is_string(latest_caller_job.target)
				THEN string::slice(latest_caller_job.target, 0, $max_target_characters)
				ELSE '' END,
			target_truncated: IF type::is_string(latest_caller_job.target)
				THEN string::len(latest_caller_job.target) > $max_target_characters
				ELSE false END,
			status: latest_caller_job.status,
			attempts: latest_caller_job.attempts,
			created_at: latest_caller_job.created_at
		} AS projected_caller_job FROM $repository`, map[string]any{
		"repository":            repoID(repository),
		"max_target_characters": MaxJobHistoryTargetCharacters,
	}, storeRead())
	if err != nil {
		return JobProjectionUnavailable, nil, fmt.Errorf(
			"get caller job projection: %w", err,
		)
	}
	if results == nil || len(*results) != 1 {
		return JobProjectionUnavailable, nil, errors.New(
			"get caller job projection: invalid query result",
		)
	}
	rows := (*results)[0].Result
	if len(rows) == 0 {
		return JobProjectionUnavailable, nil, fmt.Errorf(
			"repo %q: %w", repository, ErrNotFound,
		)
	}
	state, projection := callerJobProjection(rows[0])
	return state, projection, nil
}

// RepoStatuses joins current repos and membership with one prospective record
// link per repo. It never reads the indexing-job table as history. A repository
// without this writer generation's CREATE projection is explicitly unavailable
// until a new indexing job establishes current authority.
func (s *Surreal) RepoStatuses(ctx context.Context) ([]RepoStatus, error) {
	repoResults, err := storeQuery[[]repoStatusRec](ctx, s.accounting, s.db,
		`SELECT *, {
			id: latest_index_job,
			target: IF type::is_string(latest_index_job.target)
				THEN string::slice(latest_index_job.target, 0, $max_target_characters)
				ELSE '' END,
			target_truncated: IF type::is_string(latest_index_job.target)
				THEN string::len(latest_index_job.target) > $max_target_characters
				ELSE false END,
			status: latest_index_job.status,
			attempts: latest_index_job.attempts,
			error: IF type::is_string(latest_index_job.error)
				THEN string::slice(latest_index_job.error, 0, $max_error_characters)
				ELSE '' END,
			error_truncated: IF type::is_string(latest_index_job.error)
				THEN string::len(latest_index_job.error) > $max_error_characters
				ELSE false END,
			created_at: latest_index_job.created_at,
			not_before: latest_index_job.not_before,
			claimed_by: IF type::is_string(latest_index_job.claimed_by)
				THEN string::slice(latest_index_job.claimed_by, 0, $max_claimed_by_characters)
				ELSE '' END,
			claimed_by_truncated: IF type::is_string(latest_index_job.claimed_by)
				THEN string::len(latest_index_job.claimed_by) > $max_claimed_by_characters
				ELSE false END,
			claimed_at: latest_index_job.claimed_at,
			heartbeat_at: latest_index_job.heartbeat_at,
			finished_at: latest_index_job.finished_at,
			force: latest_index_job.force
		} AS projected_job, {
			id: latest_extraction_job,
			target: IF type::is_string(latest_extraction_job.target)
				THEN string::slice(latest_extraction_job.target, 0, $max_target_characters)
				ELSE '' END,
			target_truncated: IF type::is_string(latest_extraction_job.target)
				THEN string::len(latest_extraction_job.target) > $max_target_characters
				ELSE false END,
			status: latest_extraction_job.status,
			attempts: latest_extraction_job.attempts,
			error: IF type::is_string(latest_extraction_job.error)
				THEN string::slice(latest_extraction_job.error, 0, $max_error_characters)
				ELSE '' END,
			error_truncated: IF type::is_string(latest_extraction_job.error)
				THEN string::len(latest_extraction_job.error) > $max_error_characters
				ELSE false END,
			created_at: latest_extraction_job.created_at
		} AS projected_extraction_job, {
			id: latest_caller_job,
			target: IF type::is_string(latest_caller_job.target)
				THEN string::slice(latest_caller_job.target, 0, $max_target_characters)
				ELSE '' END,
			target_truncated: IF type::is_string(latest_caller_job.target)
				THEN string::len(latest_caller_job.target) > $max_target_characters
				ELSE false END,
			status: latest_caller_job.status,
			attempts: latest_caller_job.attempts,
			created_at: latest_caller_job.created_at
		} AS projected_caller_job, {
			id: latest_resolver_job,
			target: IF type::is_string(latest_resolver_job.target)
				THEN string::slice(latest_resolver_job.target, 0, $max_target_characters)
				ELSE '' END,
			target_truncated: IF type::is_string(latest_resolver_job.target)
				THEN string::len(latest_resolver_job.target) > $max_target_characters
				ELSE false END,
			status: latest_resolver_job.status,
			attempts: latest_resolver_job.attempts,
			created_at: latest_resolver_job.created_at
		} AS projected_resolver_job
		FROM repo ORDER BY name`, map[string]any{
			"max_target_characters":     MaxJobHistoryTargetCharacters,
			"max_error_characters":      MaxJobHistoryErrorCharacters,
			"max_claimed_by_characters": MaxJobHistoryClaimedByCharacters,
		}, storeRead())
	if err != nil {
		return nil, err
	}
	repos := (*repoResults)[0].Result
	for index := range repos {
		if err := validateRepoAnalysisUnit(&repos[index].Repo); err != nil {
			return nil, err
		}
	}
	memb, err := storeQuery[[]struct {
		Connection string `json:"connection"`
		Repo       string `json:"repo"`
	}](ctx, s.accounting, s.db, "SELECT connection, repo FROM repo_connection", nil, storeRead())
	if err != nil {
		return nil, err
	}
	conns := map[string][]string{}
	for _, m := range (*memb)[0].Result {
		conns[m.Repo] = append(conns[m.Repo], m.Connection)
	}

	statuses := make([]RepoStatus, len(repos))
	for i, row := range repos {
		state := JobProjectionUnavailable
		var latest *Job
		if row.LatestIndexJobProjectionVersion == indexingJobProjectionVersion &&
			row.ProjectedJob != nil {
			job := row.ProjectedJob.toJob(JobIndex)
			if job.ID != "" && job.Target == row.Name {
				state = JobProjectionExact
				latest = &job
			}
		}
		extractionState := JobProjectionUnavailable
		var extraction *ExtractionJobProjection
		if row.LatestExtractionJobProjectionVersion == extractionJobProjectionVersion &&
			row.ProjectedExtractionJob != nil {
			job := row.ProjectedExtractionJob.toJob(JobExtract)
			if job.ID != "" && job.Target == row.Name && !job.TargetTruncated && !job.ErrorTruncated {
				extractionState = JobProjectionExact
				extraction = &ExtractionJobProjection{Status: job.Status, Attempts: job.Attempts}
				if refusal, ok := pipelinerefusal.ParseDurableErrorText(job.Error); ok {
					extraction.Refusal = &refusal
				}
			}
		}
		callerState, caller := callerJobProjection(row)
		resolverState, resolver := resolverJobProjection(row)
		statuses[i] = RepoStatus{
			Repo:                   row.Repo,
			Connections:            conns[row.Name],
			Orphaned:               len(conns[row.Name]) == 0,
			LastIndexJob:           latest,
			LastIndexJobState:      state,
			LastExtractionJob:      extraction,
			LastExtractionJobState: extractionState,
			LastCallerJob:          caller,
			LastCallerJobState:     callerState,
			LastResolverJob:        resolver,
			LastResolverJobState:   resolverState,
			AnalysisUnit:           analysisunit.CloneState(row.IndexedAnalysisUnit),
		}
	}
	return statuses, nil
}

// --- jobs ---

// jobRec pairs Job's fields with the SurrealDB record id for decoding.
type jobRec struct {
	Job
	RecID *models.RecordID `json:"id"`
}

func (j jobRec) toJob(kind JobKind) Job {
	out := j.Job
	out.Kind = kind
	if j.RecID != nil {
		out.ID = j.RecID.String()
	}
	return out
}

// projectExtractionJobSQL projects the exact extraction successor returned by
// candidate publication. That transaction can create or coalesce the row, so
// the returned row rather than job-table history is the current writer proof.
const projectExtractionJobSQL = `
LET $extraction_projected = IF array::len($fanout) = 1
	THEN $fanout[0] ELSE NONE END;
IF $extraction_projected != NONE {
	UPDATE type::record('repo', $extraction_projected.target)
	SET latest_extraction_job = $extraction_projected.id,
		latest_extraction_job_created_at = $extraction_projected.created_at,
		latest_extraction_job_projection_version = 't40r1-extraction-job-latest-v1'
	WHERE latest_extraction_job_created_at = NONE
		OR latest_extraction_job_created_at < $extraction_projected.created_at
		OR (latest_extraction_job_created_at = $extraction_projected.created_at
			AND latest_extraction_job < $extraction_projected.id)
	RETURN NONE;
};`

// projectCallerJobSQL mirrors the generic caller projection for domain
// transactions that create or coalesce a
// caller successor outside the generic queue. Projecting the exact returned
// pending row also repairs a pre-projection job after an upgrade.
const projectCallerJobSQL = `
IF $caller_projected != NONE {
	UPDATE type::record('repo', $repository)
	SET latest_caller_job = $caller_projected.id,
		latest_caller_job_created_at = $caller_projected.created_at,
		latest_caller_job_projection_version = 't40r1-caller-job-latest-v1'
	WHERE latest_caller_job_created_at = NONE
		OR latest_caller_job_created_at < $caller_projected.created_at
		OR (latest_caller_job_created_at = $caller_projected.created_at
			AND latest_caller_job < $caller_projected.id)
	RETURN NONE;
};`

// projectResolverJobSQL mirrors projectCallerJobSQL for the seven domain
// transactions that mint or coalesce resolver-catalog successors through the
// shared $pending_catalog/$catalog_fanout shape (candidate manifest
// publication and retirement, indexed-state transitions and clearing,
// evidence chunks, extraction-run publication). It is site-agnostic: the
// fan-out row's own target names the repository, and projecting the coalesced
// row also repairs an exact pre-cutover pending successor.
const projectResolverJobSQL = `
LET $resolver_projected = IF array::len($catalog_fanout) = 1
	THEN $catalog_fanout[0] ELSE NONE END;
IF $resolver_projected != NONE {
	UPDATE type::record('repo', $resolver_projected.target)
	SET latest_resolver_job = $resolver_projected.id,
		latest_resolver_job_created_at = $resolver_projected.created_at,
		latest_resolver_job_projection_version = 't40r1-resolver-job-latest-v1'
	WHERE latest_resolver_job_created_at = NONE
		OR latest_resolver_job_created_at < $resolver_projected.created_at
		OR (latest_resolver_job_created_at = $resolver_projected.created_at
			AND latest_resolver_job < $resolver_projected.id)
	RETURN NONE;
};`

func (s *Surreal) CreateJob(ctx context.Context, kind JobKind, target string) (*Job, error) {
	created := time.Now().UTC()
	results, err := storeQuery[[]jobRec](ctx, s.accounting, s.db,
		`BEGIN;
LET $created_job = (CREATE type::table($table) CONTENT {
			target: $target, status: 'pending', attempts: 0,
			created_at: $created, pending_key: $target, force: false
		} RETURN AFTER)[0];`+queueProjectionSQL(kind, false)+`
RETURN [$created_job];
COMMIT;`,
		map[string]any{"table": string(kind), "target": target, "created": created}, storeWrite(queueJobWriteRows(kind, false)))
	if err != nil {
		return nil, err
	}
	rows := firstNonEmpty(results)
	if len(rows) == 0 {
		return nil, fmt.Errorf("create %s: empty result", kind)
	}
	out := rows[0].toJob(kind)
	return &out, nil
}

// The kind and observed branch are source-owned. Emit exactly one applicable
// repo projection, never the other kinds' inactive UPDATE operands.
func queueProjectionSQL(kind JobKind, pending bool) string {
	field, version := "", ""
	switch kind {
	case JobIndex:
		if pending {
			return ""
		}
		field, version = "latest_index_job", "t30.6n-indexing-job-latest-v1"
	case JobExtract:
		field, version = "latest_extraction_job", "t40r1-extraction-job-latest-v1"
	case JobCallerLeaf:
		field, version = "latest_caller_job", "t40r1-caller-job-latest-v1"
	case JobResolverCatalog:
		field, version = "latest_resolver_job", "t40r1-resolver-job-latest-v1"
	default:
		return ""
	}
	row, guard := "$created_job", "$created_job != NONE"
	if pending {
		row, guard = "$job[0]", "$created_job = NONE AND array::len($job) = 1"
	}
	return fmt.Sprintf(`
IF $table = '%s' AND %s {
	UPDATE type::record('repo', $target)
	SET %s = %s.id,
		%s_created_at = %s.created_at,
		%s_projection_version = '%s'
	WHERE %s_created_at = NONE
		OR %s_created_at < %s.created_at
		OR (%s_created_at = %s.created_at
			AND %s < %s.id)
	RETURN NONE;
};`, kind, guard, field, row, field, row, field, version,
		field, field, row, field, row, field, row)
}

const queuePendingSelection = `SELECT id, created_at FROM type::table($table)
    WHERE pending_key = $target AND status = 'pending'
    ORDER BY created_at LIMIT 1`

const queueRecoverySelection = `SELECT id, created_at FROM type::table($table)
    WHERE pending_key = $target AND status = 'pending' AND recovery_lease = $lease
    ORDER BY created_at LIMIT 1`

// The generic projection recipes use the supplied $target, not a returned
// job's target. Existing index jobs deliberately do not establish a projection.
func queueJobWriteRows(kind JobKind, pending bool) uint64 {
	rows := uint64(1) // supplied pending RID or the single CREATE body
	if kind == JobExtract || kind == JobCallerLeaf || kind == JobResolverCatalog || kind == JobIndex && !pending {
		rows++
	}
	return rows
}

func (s *Surreal) queuePendingIDs(ctx context.Context, kind JobKind, target, recoveryLease string) ([]models.RecordID, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	query := queuePendingSelection
	if recoveryLease != "" {
		query = queueRecoverySelection
	}
	results, err := storeQuery[[]jobRec](ctx, s.accounting, s.db, query,
		map[string]any{"table": string(kind), "target": target, "lease": recoveryLease}, storeRead())
	if err != nil {
		return nil, err
	}
	if results == nil || len(*results) != 1 || (*results)[0].Status != "OK" || (*results)[0].Error != nil || (*results)[0].Result == nil || len((*results)[0].Result) > 1 {
		return nil, errors.New("invalid pending job census")
	}
	ids := make([]models.RecordID, 0, len((*results)[0].Result))
	for _, row := range (*results)[0].Result {
		if row.RecID == nil {
			return nil, errors.New("pending job census has no record ID")
		}
		ids = append(ids, *row.RecID)
	}
	if err := validateRestoreClearIDs(ids, string(kind), 1); err != nil {
		return nil, err
	}
	return ids, ctx.Err()
}

func enqueuePendingSQL(kind JobKind, pending bool) string {
	write := `IF $pending = NONE THEN (CREATE type::table($table) CONTENT {
        target: $target,
        status: 'pending',
        attempts: 0,
        created_at: time::now(),
        pending_key: $target,
        force: $force
    } RETURN AFTER) ELSE [] END`
	if pending {
		write = `IF $pending != NONE THEN (UPDATE $pending SET force = IF $force THEN true ELSE force END,
		recovery_lease = NONE, not_before = NONE RETURN AFTER) ELSE [] END`
	}
	return `
BEGIN;
LET $actual_pending = (` + queuePendingSelection + `)[0].id;
IF $actual_pending != $pending_ids[0] {
    THROW 'phebs-conflict: pending job census changed';
};
LET $pending = $pending_ids[0];
LET $job = ` + write + `;
LET $created_job = IF $pending = NONE THEN $job[0] ELSE NONE END;` + queueProjectionSQL(kind, pending) + `
RETURN $job;
COMMIT;`
}

const maxQueueRetries = 64

// EnqueuePending atomically ensures that target has one immediately claimable
// pending job. A fresh event clears an existing retry backoff while preserving
// its consumed attempt count. An already-running job is deliberately ignored:
// the pending row is its single successor, preserving events that arrive after
// the worker took its snapshot.
func (s *Surreal) EnqueuePending(ctx context.Context, kind JobKind, target string, force bool) (*Job, error) {
	for attempt := 0; ; attempt++ {
		ids, err := s.queuePendingIDs(ctx, kind, target, "")
		if err != nil {
			if isRetryableEnqueue(err) && ctx.Err() == nil && attempt+1 < maxQueueRetries {
				continue
			}
			return nil, err
		}
		results, err := storeQuery[[]jobRec](ctx, s.accounting, s.db, enqueuePendingSQL(kind, len(ids) != 0),
			map[string]any{"table": string(kind), "target": target, "force": force, "pending_ids": ids}, storeWrite(queueJobWriteRows(kind, len(ids) != 0)))
		if err != nil {
			if isRetryableEnqueue(err) && ctx.Err() == nil && attempt+1 < maxQueueRetries {
				continue
			}
			return nil, err
		}
		rows := firstNonEmpty(results)
		if len(rows) == 0 {
			return nil, fmt.Errorf("enqueue %s %q: empty result", kind, target)
		}
		job := rows[0].toJob(kind)
		return &job, nil
	}
}

func ensureJobSuccessorSQL(kind JobKind, pending bool) string {
	write := `IF $owned != NONE AND $pending = NONE THEN (CREATE type::table($table) CONTENT {
        target: $target,
        status: 'pending',
        attempts: 0,
        created_at: time::now(),
        pending_key: $target,
        force: $force,
        recovery_lease: $lease
    } RETURN AFTER) ELSE [] END`
	if pending {
		write = `IF $owned != NONE AND $pending != NONE THEN (UPDATE $pending SET force = IF $force THEN true ELSE force END RETURN AFTER) ELSE [] END`
	}
	return `
BEGIN;
LET $owned = (SELECT id FROM type::record($id)
    WHERE status = 'running' AND lease_token = $lease AND claimed_by = $who)[0].id;
LET $actual_pending = (` + queuePendingSelection + `)[0].id;
IF $owned != NONE AND $actual_pending != $pending_ids[0] {
    THROW 'phebs-conflict: pending job census changed';
};
LET $pending = $pending_ids[0];
LET $job = ` + write + `;
LET $created_job = IF $owned != NONE AND $pending = NONE THEN $job[0] ELSE NONE END;` + queueProjectionSQL(kind, pending) + `
RETURN $job;
COMMIT;`
}

// EnsureJobSuccessor creates a crash-recovery successor owned by this active
// lease. It deliberately does not claim an already-pending event as recovery
// work: that row may represent fresher candidate/resolver authority. A later
// ordinary EnqueuePending clears ownership even when it only coalesces into the
// same row, giving final-attempt failure a safe compare-and-set boundary. Every
// returned error carries SuccessorRetry because a transport/context failure may
// arrive after the transaction committed; the provenance-aware final transition
// is safe whether the tagged row exists or not.
func (s *Surreal) EnsureJobSuccessor(
	ctx context.Context,
	job Job,
	force bool,
) (*Job, error) {
	if job.ID == "" || job.LeaseToken == "" || job.ClaimedBy == "" ||
		job.Kind == "" || job.Target == "" {
		return nil, WithSuccessorRetry(fmt.Errorf(
			"job %q: %w", job.ID, ErrLeaseLost,
		))
	}
	vars := map[string]any{
		"id": job.ID, "table": string(job.Kind), "target": job.Target,
		"lease": job.LeaseToken, "who": job.ClaimedBy, "force": force,
	}
	for attempt := 0; ; attempt++ {
		ids, err := s.queuePendingIDs(ctx, job.Kind, job.Target, "")
		if err != nil {
			if isRetryableEnqueue(err) && ctx.Err() == nil && attempt+1 < maxQueueRetries {
				continue
			}
			return nil, WithSuccessorRetry(err)
		}
		vars["pending_ids"] = ids
		results, err := storeQuery[[]jobRec](
			ctx, s.accounting, s.db, ensureJobSuccessorSQL(job.Kind, len(ids) != 0), vars, storeWrite(queueJobWriteRows(job.Kind, len(ids) != 0)),
		)
		if err != nil {
			if isRetryableEnqueue(err) && ctx.Err() == nil &&
				attempt+1 < maxQueueRetries {
				continue
			}
			return nil, WithSuccessorRetry(err)
		}
		rows := firstNonEmpty(results)
		if len(rows) == 0 {
			return nil, WithSuccessorRetry(fmt.Errorf(
				"job %q: %w", job.ID, ErrLeaseLost,
			))
		}
		out := rows[0].toJob(job.Kind)
		return &out, nil
	}
}

// JobHistoryScanRows caps a physical page before applying a status filter.
const JobHistoryScanRows = 256
const jobHistoryScanRows = JobHistoryScanRows

// ValidateJobPageQuery enforces the same cursor scope on every backend.
func ValidateJobPageQuery(query JobPageQuery) error {
	if !validJobKind(query.Kind) {
		return fmt.Errorf("list jobs: invalid kind %q", query.Kind)
	}
	if !validJobStatus(query.Status, true) {
		return fmt.Errorf("list jobs: invalid status %q", query.Status)
	}
	if query.Limit < 1 || query.Limit > MaxJobHistoryPageRows {
		return fmt.Errorf(
			"list jobs: limit must be from 1 through %d",
			MaxJobHistoryPageRows,
		)
	}
	if query.After != nil {
		if query.After.Kind != query.Kind || query.After.Status != query.Status ||
			!validJobCursorID(query.After.ID) {
			return errors.New("list jobs: cursor does not match query scope")
		}
	}
	return nil
}

const boundedJobHistoryFields = `id,
	IF type::is_string(target)
		THEN string::slice(target, 0, $max_target_characters)
		ELSE '' END AS target,
	IF type::is_string(target)
		THEN string::len(target) > $max_target_characters
		ELSE false END AS target_truncated,
	status, attempts,
	IF type::is_string(error)
		THEN string::slice(error, 0, $max_error_characters)
		ELSE '' END AS error,
	IF type::is_string(error)
		THEN string::len(error) > $max_error_characters
		ELSE false END AS error_truncated,
	created_at, not_before,
	IF type::is_string(claimed_by)
		THEN string::slice(claimed_by, 0, $max_claimed_by_characters)
		ELSE '' END AS claimed_by,
	IF type::is_string(claimed_by)
		THEN string::len(claimed_by) > $max_claimed_by_characters
		ELSE false END AS claimed_by_truncated,
	claimed_at, heartbeat_at, finished_at, force`

var _ JobHistoryStore = (*Surreal)(nil)

// ListJobsPage scans one fixed record-id window, then applies the optional
// status filter in Go. Filtering in Surreal would either scan the complete
// historical status index at a late cursor or scan forward without a physical
// bound when the requested status is sparse. Continuations use SurrealDB's
// record-range syntax so the storage engine seeks to the cursor instead of
// filtering a table scan from its first key; LIMIT bounds the forward scan and
// no server-side sort is required.
func (s *Surreal) ListJobsPage(ctx context.Context, query JobPageQuery) (*JobPage, error) {
	if err := ValidateJobPageQuery(query); err != nil {
		return nil, err
	}
	vars := map[string]any{
		"table": string(query.Kind), "scan_limit": jobHistoryScanRows + 1,
		"max_target_characters":     MaxJobHistoryTargetCharacters,
		"max_error_characters":      MaxJobHistoryErrorCharacters,
		"max_claimed_by_characters": MaxJobHistoryClaimedByCharacters,
	}
	statement := `SELECT ` + boundedJobHistoryFields + `
		FROM type::table($table) ORDER BY id LIMIT $scan_limit`
	if query.After != nil {
		cursorRecord := models.NewRecordID(string(query.Kind), query.After.ID)
		statement = `SELECT ` + boundedJobHistoryFields + `
			FROM ` + cursorRecord.String() + `>..
			ORDER BY id LIMIT $scan_limit`
	}
	results, err := storeQuery[[]jobRec](ctx, s.accounting, s.db, statement, vars, storeRead())
	if err != nil {
		return nil, err
	}
	var scanned []jobRec
	for _, result := range *results {
		scanned = append(scanned, result.Result...)
	}
	hasMore := len(scanned) > jobHistoryScanRows
	if hasMore {
		scanned = scanned[:jobHistoryScanRows]
	}

	page := &JobPage{Jobs: make([]Job, 0, query.Limit)}
	var lastReturnedID string
	for _, row := range scanned {
		if query.Status != "" && row.Status != query.Status {
			continue
		}
		cursorID, cursorErr := jobRecordCursorID(row)
		if cursorErr != nil {
			return nil, fmt.Errorf("list jobs: %w", cursorErr)
		}
		if len(page.Jobs) == query.Limit {
			page.Next = &JobCursor{
				Kind: query.Kind, Status: query.Status, ID: lastReturnedID,
			}
			return page, nil
		}
		page.Jobs = append(page.Jobs, row.toJob(query.Kind))
		lastReturnedID = cursorID
	}
	if hasMore {
		cursorID, cursorErr := jobRecordCursorID(scanned[len(scanned)-1])
		if cursorErr != nil {
			return nil, fmt.Errorf("list jobs: %w", cursorErr)
		}
		page.Next = &JobCursor{
			Kind: query.Kind, Status: query.Status, ID: cursorID,
		}
	}
	return page, nil
}

// ListJobs is a fixed-window compatibility helper for tests and small
// diagnostic callers. It never continues across history implicitly; callers
// requiring complete traversal must use ListJobsPage and its explicit cursor.
func (s *Surreal) ListJobs(ctx context.Context, kind JobKind, status JobStatus) ([]Job, error) {
	page, err := s.ListJobsPage(ctx, JobPageQuery{
		Kind: kind, Status: status, Limit: MaxJobHistoryPageRows,
	})
	if err != nil {
		return nil, err
	}
	if page.Next != nil {
		return nil, fmt.Errorf("list %s jobs: %w", kind, ErrResultLimit)
	}
	return page.Jobs, nil
}

func validJobStatus(status JobStatus, allowEmpty bool) bool {
	if status == "" {
		return allowEmpty
	}
	switch status {
	case StatusPending, StatusClaimed, StatusRunning,
		StatusDone, StatusFailed, StatusCanceled:
		return true
	default:
		return false
	}
}

func validJobCursorID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, character := range id {
		if character >= 'a' && character <= 'z' ||
			character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' ||
			character == '-' || character == '_' {
			continue
		}
		return false
	}
	return true
}

func jobRecordCursorID(row jobRec) (string, error) {
	if row.RecID == nil {
		return "", errors.New("job row has no record id")
	}
	id, ok := row.RecID.ID.(string)
	if row.RecID.Table == "" || !ok || !validJobCursorID(id) {
		return "", errors.New("job row has an unsupported record id")
	}
	return id, nil
}

// claimSQL retains the original T1.3 one-query recipe for its comparison
// spike. ClaimJob now separates its read-only selection from the conditional
// write: the native engine otherwise opens a write transaction even when
// this RETURN takes the empty arm.
const claimSQL = `
LET $cand = (SELECT id, created_at FROM type::table($table)
    WHERE status = 'pending' AND (not_before = NONE OR not_before <= time::now())
    ORDER BY created_at LIMIT 1)[0].id;
RETURN IF $cand != NONE THEN
    (UPDATE $cand SET status = 'claimed', claimed_by = $who, lease_token = $lease, pending_key = NONE,
     claimed_at = time::now(), heartbeat_at = time::now(), recovery_lease = NONE
     WHERE status = 'pending' RETURN AFTER)
ELSE [] END;`

const claimCandidateSQL = `SELECT id, created_at FROM type::table($table)
    WHERE status = 'pending' AND (not_before = NONE OR not_before <= time::now())
    ORDER BY created_at LIMIT 1`

// Recheck the same pending predicate as the original optimistic UPDATE.
// Eligibility is sampled at selection; not_before is deliberately not a new
// update-time predicate. A lost race returns no row and restarts selection.
const claimSelectedJobSQL = `UPDATE $cand
SET status = 'claimed', claimed_by = $who, lease_token = $lease, pending_key = NONE,
    claimed_at = time::now(), heartbeat_at = time::now(), recovery_lease = NONE
WHERE status = 'pending' RETURN AFTER`

// MaxBoundedJobClaimAttempts caps complete selection iterations, including
// read conflicts and positive selections whose one-row write loses a race.
// Only the prospective bounded-claims constructor enables this ceiling.
const MaxBoundedJobClaimAttempts = maxQueueRetries

// ClaimJob atomically claims the oldest pending job of kind for who. It
// retries internally on lost races and returns ErrNotFound when no eligible
// candidate remains, before allocating a lease or submitting a write.
// Opted-in exhaustion preserves the final query error, or returns ErrConflict
// for a successful zero-row write; it does not invent an empty queue.
func (s *Surreal) ClaimJob(ctx context.Context, kind JobKind, who string) (*Job, error) {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		res, err := storeQuery[[]jobRec](ctx, s.accounting, s.db, claimCandidateSQL,
			map[string]any{"table": string(kind)}, storeRead())
		if err != nil {
			if isRetryable(err) && (!s.boundedJobClaims || attempt+1 < MaxBoundedJobClaimAttempts) {
				continue
			}
			return nil, err
		}
		rows := firstNonEmpty(res)
		if len(rows) == 0 {
			return nil, fmt.Errorf("no pending %s: %w", kind, ErrNotFound)
		}
		if len(rows) != 1 {
			return nil, errors.New("claim candidate query returned multiple jobs")
		}
		if _, err := jobRecordCursorID(rows[0]); err != nil {
			return nil, fmt.Errorf("claim candidate: %w", err)
		}
		if rows[0].RecID.Table != string(kind) {
			return nil, errors.New("claim candidate belongs to another job kind")
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		lease, err := newLeaseToken()
		if err != nil {
			return nil, err
		}
		res, err = storeQuery[[]jobRec](ctx, s.accounting, s.db, claimSelectedJobSQL,
			map[string]any{"cand": *rows[0].RecID, "who": who, "lease": lease}, storeWrite(1))
		if err != nil {
			if isRetryable(err) && (!s.boundedJobClaims || attempt+1 < MaxBoundedJobClaimAttempts) {
				continue
			}
			return nil, err
		}
		rows = firstNonEmpty(res)
		if len(rows) > 0 {
			j := rows[0].toJob(kind)
			return &j, nil
		}
		if s.boundedJobClaims && attempt+1 >= MaxBoundedJobClaimAttempts {
			return nil, fmt.Errorf("claim %s selection attempts exhausted: %w", kind, ErrConflict)
		}
	}
}

func newLeaseToken() (string, error) {
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", fmt.Errorf("generate job lease: %w", err)
	}
	return hex.EncodeToString(token[:]), nil
}

// firstNonEmpty returns the first statement result carrying rows; the RETURN
// statement's position differs with and without BEGIN..COMMIT.
func firstNonEmpty(res *[]surrealdb.QueryResult[[]jobRec]) []jobRec {
	for _, r := range *res {
		if len(r.Result) > 0 {
			return r.Result
		}
	}
	return nil
}

// permanentErrMarker prefixes THROW messages for deterministic rule
// violations. Without it, THROW text like "conflicting attributes" matches
// the transient substrings below and a permanent error is retried to the cap.
const permanentErrMarker = "phebs-permanent:"

func isRetryable(err error) bool {
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, permanentErrMarker) {
		return false
	}
	return strings.Contains(msg, "conflict") || strings.Contains(msg, "retry")
}

func isRetryableEnqueue(err error) bool {
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, permanentErrMarker) {
		return false
	}
	return isRetryable(err) ||
		strings.Contains(msg, "unique") || strings.Contains(msg, "already contains")
}

func (s *Surreal) countPending(ctx context.Context, kind JobKind) (int, error) {
	res, err := storeQuery[[]struct {
		Count int `json:"count"`
	}](ctx, s.accounting, s.db,
		"SELECT count() AS count FROM type::table($table) WHERE status = 'pending' AND (not_before = NONE OR not_before <= time::now()) GROUP ALL",
		map[string]any{"table": string(kind)}, storeRead())
	if err != nil {
		return 0, err
	}
	rows := (*res)[0].Result
	if len(rows) == 0 {
		return 0, nil
	}
	return rows[0].Count, nil
}

// HeartbeatJob refreshes a running lease. A zero-row update is never benign:
// the row may have been reaped and reclaimed, so the old worker must stop.
func (s *Surreal) HeartbeatJob(ctx context.Context, job Job) error {
	return s.updateLease(ctx, job,
		"UPDATE type::record($id) SET heartbeat_at = time::now() WHERE status = 'running' AND lease_token = $lease AND claimed_by = $who RETURN AFTER",
		nil)
}

// RequeueJob returns a failed execution to the queue with attempts+1 and a
// backoff gate; claim state is cleared.
func (s *Surreal) RequeueJob(ctx context.Context, job Job, errMsg string, notBefore time.Time) error {
	return s.returnToPending(ctx, job, errMsg, notBefore, true, nil)
}

func failJobWithSuccessorSQL(pending bool) string {
	successor := "LET $failed_successor = [];"
	write := `IF $owned != NONE AND $successor = NONE THEN (UPDATE type::record($id) SET status = 'failed', attempts = $attempts,
        error = $err, not_before = NONE, finished_at = time::now(),
        lease_token = NONE, pending_key = NONE
     WHERE status = 'running' AND lease_token = $lease AND claimed_by = $who
     RETURN AFTER) ELSE [] END`
	if pending {
		successor = `LET $failed_successor = IF $owned != NONE AND $successor != NONE THEN
    (UPDATE $successor SET status = 'failed', attempts = $attempts,
        error = $err, not_before = NONE, finished_at = time::now(),
        pending_key = NONE RETURN AFTER)
ELSE [] END;
`
		write = `IF $owned != NONE AND $successor != NONE THEN (UPDATE type::record($id) SET status = 'canceled', error = $superseded,
        finished_at = time::now(), lease_token = NONE, pending_key = NONE
     WHERE status = 'running' AND lease_token = $lease AND claimed_by = $who
     RETURN AFTER) ELSE [] END`
	}
	return `
BEGIN;
LET $owned = (SELECT id FROM type::record($id)
    WHERE status = 'running' AND lease_token = $lease AND claimed_by = $who)[0].id;
LET $actual_successor = (` + queueRecoverySelection + `)[0].id;
IF $owned != NONE AND $actual_successor != $pending_ids[0] {
    THROW 'phebs-conflict: pending job census changed';
};
LET $successor = $pending_ids[0];
` + successor + `
RETURN ` + write + `;
COMMIT;`
}

// FailJobWithSuccessor exhausts an error returned after the handler created a
// pending successor. It may consume only a row still carrying this exact
// active lease's recovery provenance. An ordinary enqueue clears that field,
// so fresher coalesced work survives while the exhausted active row fails.
func (s *Surreal) FailJobWithSuccessor(
	ctx context.Context,
	job Job,
	errMsg string,
) error {
	if job.ID == "" || job.LeaseToken == "" || job.ClaimedBy == "" {
		return fmt.Errorf("job %q: %w", job.ID, ErrLeaseLost)
	}
	vars := map[string]any{
		"id": job.ID, "table": string(job.Kind), "target": job.Target,
		"lease": job.LeaseToken, "who": job.ClaimedBy,
		"attempts":   job.Attempts + 1,
		"err":        errMsg,
		"superseded": "attempts exhausted by pending successor: " + errMsg,
	}
	for attempt := 0; ; attempt++ {
		ids, err := s.queuePendingIDs(ctx, job.Kind, job.Target, job.LeaseToken)
		if err != nil {
			if isRetryableEnqueue(err) && ctx.Err() == nil && attempt+1 < maxQueueRetries {
				continue
			}
			return err
		}
		vars["pending_ids"] = ids
		results, err := storeQuery[[]jobRec](
			ctx, s.accounting, s.db, failJobWithSuccessorSQL(len(ids) != 0), vars, storeWrite(1+uint64(len(ids))),
		)
		if err != nil {
			if isRetryableEnqueue(err) && ctx.Err() == nil &&
				attempt+1 < maxQueueRetries {
				continue
			}
			return err
		}
		if !queryContainsJob(results, job.ID) {
			return fmt.Errorf("job %q: %w", job.ID, ErrLeaseLost)
		}
		return nil
	}
}

// ReleaseJob is the shutdown path: work returns to pending immediately without
// being counted as a failed attempt.
func (s *Surreal) ReleaseJob(ctx context.Context, job Job, errMsg string) error {
	return s.returnToPending(ctx, job, errMsg, time.Time{}, false, nil)
}

func deferJobSQL(pending bool) string {
	successor := "LET $preserved_successor = [];"
	write := `IF $owned != NONE AND $successor = NONE THEN (UPDATE type::record($id) SET status = 'pending', error = $err,
		not_before = $nb, created_at = time::now(), claimed_by = NONE, claimed_at = NONE,
        heartbeat_at = NONE, lease_token = NONE, recovery_lease = NONE,
        finished_at = NONE, pending_key = $target
     WHERE status IN ['claimed', 'running'] AND lease_token = $lease AND claimed_by = $who
     RETURN AFTER) ELSE [] END`
	if pending {
		successor = `LET $preserved_successor = IF $owned != NONE AND $successor != NONE THEN
    (UPDATE $successor SET force = IF $force THEN true ELSE force END RETURN AFTER)
ELSE [] END;
`
		write = `IF $owned != NONE AND $successor != NONE THEN (UPDATE type::record($id) SET status = 'canceled', error = $superseded,
        finished_at = time::now(), lease_token = NONE, pending_key = NONE
     WHERE status IN ['claimed', 'running'] AND lease_token = $lease AND claimed_by = $who
     RETURN AFTER) ELSE [] END`
	}
	return `
BEGIN;
LET $owned = (SELECT id FROM type::record($id)
    WHERE status IN ['claimed', 'running'] AND lease_token = $lease AND claimed_by = $who)[0].id;
LET $actual_successor = (` + queuePendingSelection + `)[0].id;
IF $owned != NONE AND $actual_successor != $pending_ids[0] {
    THROW 'phebs-conflict: pending job census changed';
};
LET $successor = $pending_ids[0];
` + successor + `
RETURN ` + write + `;
COMMIT;`
}

// DeferJob returns an upstream-blocked active lease to pending without
// consuming an attempt. If a real freshness event arrived while the handler
// was running, its separate pending successor wins unchanged and immediately;
// the stale active row is only canceled. The returned time is the exact
// persisted not_before fence; zero means that successor won. A deferred row
// moves to the pending queue tail so an older blocked target cannot starve
// siblings that were already ready.
func (s *Surreal) DeferJob(
	ctx context.Context,
	job Job,
	errMsg string,
	delay time.Duration,
) (time.Time, error) {
	if job.ID == "" || job.LeaseToken == "" || job.ClaimedBy == "" ||
		job.Kind == "" || job.Target == "" || delay <= 0 {
		return time.Time{}, fmt.Errorf("job %q: %w", job.ID, ErrLeaseLost)
	}
	for attempt := 0; ; attempt++ {
		notBefore := time.Now().UTC().Add(delay)
		vars := map[string]any{
			"id": job.ID, "table": string(job.Kind), "target": job.Target,
			"lease": job.LeaseToken, "who": job.ClaimedBy, "force": job.Force,
			"err": errMsg, "nb": notBefore,
			"superseded": "superseded by pending freshness event: " + errMsg,
		}
		ids, err := s.queuePendingIDs(ctx, job.Kind, job.Target, "")
		if err != nil {
			if isRetryableEnqueue(err) && ctx.Err() == nil && attempt+1 < maxQueueRetries {
				continue
			}
			return time.Time{}, err
		}
		vars["pending_ids"] = ids
		results, err := storeQuery[[]jobRec](ctx, s.accounting, s.db, deferJobSQL(len(ids) != 0), vars, storeWrite(1+uint64(len(ids))))
		if err != nil {
			if isRetryableEnqueue(err) && ctx.Err() == nil &&
				attempt+1 < maxQueueRetries {
				continue
			}
			return time.Time{}, err
		}
		persisted, found := queryJobByID(results, job.ID, job.Kind)
		if !found {
			return time.Time{}, fmt.Errorf("job %q: %w", job.ID, ErrLeaseLost)
		}
		if persisted.Status == StatusCanceled {
			return time.Time{}, nil
		}
		if persisted.Status != StatusPending || persisted.NotBefore == nil {
			return time.Time{}, fmt.Errorf("job %q: invalid deferred state", job.ID)
		}
		return *persisted.NotBefore, nil
	}
}

func queryJobByID(
	results *[]surrealdb.QueryResult[[]jobRec],
	id string,
	kind JobKind,
) (Job, bool) {
	for _, result := range *results {
		for _, row := range result.Result {
			if row.RecID != nil && row.RecID.String() == id &&
				(row.Status == StatusPending || row.Status == StatusCanceled) {
				return row.toJob(kind), true
			}
		}
	}
	return Job{}, false
}

type heartbeatFence struct {
	observed time.Time
	cutoff   time.Time
}

// Compare heartbeat instants as epoch nanoseconds. Plain time.Time query
// parameters do not round-trip as Surreal datetime values for equality.
func returnToPendingSQL(pending bool) string {
	successor := "LET $merged = [];"
	write := `IF $owned != NONE AND $successor = NONE THEN (UPDATE type::record($id) SET status = 'pending', attempts = $attempts, error = $err,
        not_before = IF $increment THEN $nb ELSE NONE END,
        claimed_by = NONE, claimed_at = NONE, heartbeat_at = NONE,
        lease_token = NONE, recovery_lease = NONE,
        finished_at = NONE, pending_key = $target
     WHERE status IN ['claimed', 'running'] AND lease_token = $lease AND claimed_by = $who
     AND ($reaping = false OR (time::nano(heartbeat_at) = $heartbeat_nanos AND heartbeat_at < $cutoff))
     RETURN AFTER) ELSE [] END`
	if pending {
		successor = `LET $merged = IF $owned != NONE AND $successor != NONE THEN
    (UPDATE $successor SET
        force = IF $force THEN true ELSE force END,
        attempts = IF $increment THEN $attempts ELSE attempts END,
        error = $err,
        not_before = IF $increment THEN $nb ELSE NONE END,
        recovery_lease = NONE
     RETURN AFTER)
ELSE [] END;
`
		write = `IF $owned != NONE AND $successor != NONE THEN (UPDATE type::record($id) SET status = 'canceled', error = $superseded,
        finished_at = time::now(), lease_token = NONE, pending_key = NONE
     WHERE status IN ['claimed', 'running'] AND lease_token = $lease AND claimed_by = $who
     AND ($reaping = false OR (time::nano(heartbeat_at) = $heartbeat_nanos AND heartbeat_at < $cutoff))
     RETURN AFTER) ELSE [] END`
	}
	return `
BEGIN;
LET $owned = (SELECT id FROM type::record($id)
    WHERE status IN ['claimed', 'running'] AND lease_token = $lease AND claimed_by = $who
    AND ($reaping = false OR (time::nano(heartbeat_at) = $heartbeat_nanos AND heartbeat_at < $cutoff)))[0].id;
LET $actual_successor = (` + queuePendingSelection + `)[0].id;
IF $owned != NONE AND $actual_successor != $pending_ids[0] {
    THROW 'phebs-conflict: pending job census changed';
};
LET $successor = $pending_ids[0];
` + successor + `
RETURN ` + write + `;
COMMIT;`
}

func (s *Surreal) returnToPending(ctx context.Context, job Job, errMsg string, notBefore time.Time, increment bool, fence *heartbeatFence) error {
	if job.ID == "" || job.LeaseToken == "" || job.ClaimedBy == "" {
		return fmt.Errorf("job %q: %w", job.ID, ErrLeaseLost)
	}
	vars := map[string]any{
		"id":              job.ID,
		"table":           string(job.Kind),
		"target":          job.Target,
		"lease":           job.LeaseToken,
		"who":             job.ClaimedBy,
		"force":           job.Force,
		"attempts":        job.Attempts + btoi(increment),
		"increment":       increment,
		"err":             errMsg,
		"superseded":      "superseded by pending successor: " + errMsg,
		"nb":              notBefore,
		"reaping":         fence != nil,
		"heartbeat_nanos": int64(0),
		"cutoff":          time.Time{},
	}
	if fence != nil {
		vars["heartbeat_nanos"] = fence.observed.UnixNano()
		vars["cutoff"] = fence.cutoff
	}
	for attempt := 0; ; attempt++ {
		ids, err := s.queuePendingIDs(ctx, job.Kind, job.Target, "")
		if err != nil {
			if isRetryableEnqueue(err) && ctx.Err() == nil && attempt+1 < maxQueueRetries {
				continue
			}
			return err
		}
		vars["pending_ids"] = ids
		results, err := storeQuery[[]jobRec](ctx, s.accounting, s.db, returnToPendingSQL(len(ids) != 0), vars, storeWrite(1+uint64(len(ids))))
		if err != nil {
			if isRetryableEnqueue(err) && ctx.Err() == nil && attempt+1 < maxQueueRetries {
				continue
			}
			return err
		}
		if !queryContainsJob(results, job.ID) {
			return fmt.Errorf("job %q: %w", job.ID, ErrLeaseLost)
		}
		return nil
	}
}

func queryContainsJob(results *[]surrealdb.QueryResult[[]jobRec], id string) bool {
	for _, result := range *results {
		for _, row := range result.Result {
			if row.RecID != nil && row.RecID.String() == id {
				return true
			}
		}
	}
	return false
}

func btoi(value bool) int {
	if value {
		return 1
	}
	return 0
}

// ObsoletePendingSyncs reads pending names only, without walking terminal
// job history or exposing truncated diagnostic targets to cancellation.
func (s *Surreal) ObsoletePendingSyncs(ctx context.Context, keep []string) ([]string, error) {
	rows, err := storeQuery[[]string](ctx, s.accounting, s.db, `SELECT VALUE target FROM connection_sync_job
 WHERE status = 'pending' AND target NOT IN $keep LIMIT 128`, map[string]any{"keep": keep}, storeRead())
	if err != nil {
		return nil, err
	}
	if rows == nil || len(*rows) != 1 || (*rows)[0].Status != "OK" || (*rows)[0].Error != nil {
		return nil, errors.New("invalid obsolete sync census")
	}
	return (*rows)[0].Result, nil
}

func (s *Surreal) CancelPendingJobs(ctx context.Context, kind JobKind, target string) (int, error) {
	vars := map[string]any{"table": string(kind), "target": target, "limit": restoreClearRows + 1, "reason": PendingCancellationReason(kind)}
	selected, err := storeQuery[[]models.RecordID](ctx, s.accounting, s.db, cancelPendingJobSelection, vars, storeRead())
	if err != nil {
		return 0, err
	}
	if selected == nil || len(*selected) != 1 || (*selected)[0].Status != "OK" || (*selected)[0].Error != nil || (*selected)[0].Result == nil {
		return 0, errors.New("invalid pending cancellation census")
	}
	ids := (*selected)[0].Result
	if len(ids) > restoreClearRows+1 {
		return 0, errors.New("pending cancellation census exceeds its bound")
	}
	if err := validateRestoreClearIDs(ids[:min(len(ids), restoreClearRows)], string(kind), restoreClearRows); err != nil {
		return 0, err
	}
	if len(ids) > restoreClearRows {
		if err := validateRestoreClearIDs(ids[restoreClearRows:], string(kind), 1); err != nil {
			return 0, err
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	statement := `UPDATE type::table($table) SET status = 'canceled', error = $reason,
		 finished_at = time::now(), not_before = NONE, pending_key = NONE
		 WHERE target = $target AND status = 'pending' RETURN AFTER`
	recipe := storeUnsupported()
	if len(ids) <= restoreClearRows {
		statement = cancelPendingJobsSelectedSQL
		vars["ids"] = ids
		recipe = storeWrite(uint64(len(ids)))
	}
	results, err := storeQuery[[]jobRec](ctx, s.accounting, s.db, statement, vars, recipe)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, result := range *results {
		n += len(result.Result)
	}
	return n, nil
}

const cancelPendingJobSelection = `SELECT VALUE id FROM type::table($table)
    WHERE target = $target AND status = 'pending' ORDER BY id LIMIT $limit`

const cancelPendingJobsSelectedSQL = `BEGIN;
LET $actual = ` + cancelPendingJobSelection + `;
IF $actual != $ids OR array::len(array::distinct($ids)) != array::len($ids) {
    THROW 'phebs-conflict: pending cancellation census changed';
};
UPDATE $ids SET status = 'canceled', error = $reason,
    finished_at = time::now(), not_before = NONE, pending_key = NONE
    WHERE target = $target AND status = 'pending' RETURN AFTER;
COMMIT;`

const maxJobReapRows = 256

// ReapStale rescues one fixed active-row batch whose worker died:
// claimed/running rows without a recent heartbeat go back to pending
// (attempts+1), or to failed once maxAttempts is exhausted. The status index
// and limit avoid terminal history and an active-set sort/materialization;
// later runner polls drain further stale batches. A separately pending crash-
// recovery successor is intentionally left fresh on final reap: process death
// cannot reveal whether the worker crossed its install boundary, and
// StaleAfter paces another turn. Returns how many rows it touched.
// ponytail: staleness cutoff computed on the Go clock vs server-side
// heartbeats — same host today (supervised child); revisit for fleet mode.
func (s *Surreal) ReapStale(ctx context.Context, kind JobKind, staleAfter time.Duration, maxAttempts int) (int, error) {
	if !validJobKind(kind) {
		return 0, fmt.Errorf("reap stale jobs: invalid kind %q", kind)
	}
	cutoff := time.Now().UTC().Add(-staleAfter)
	statement := fmt.Sprintf(`SELECT id, target, status, attempts, heartbeat_at,
		claimed_by, lease_token, force FROM %s WITH INDEX %s_status
		WHERE status IN ['claimed', 'running']
			AND heartbeat_at != NONE AND heartbeat_at < $cutoff
		LIMIT $limit`, kind, kind)
	results, err := storeQuery[[]jobRec](ctx, s.accounting, s.db,
		statement, map[string]any{"cutoff": cutoff, "limit": maxJobReapRows}, storeRead())
	if err != nil {
		return 0, err
	}
	rows := (*results)[0].Result
	n, varErr := 0, error(nil)
	for _, row := range rows {
		job := row.toJob(kind)
		err := s.reapOne(ctx, job, cutoff, maxAttempts)
		switch {
		case err == nil:
			n++
		case errors.Is(err, ErrLeaseLost):
			// The worker recovered or another reaper won the race.
		default:
			if varErr == nil {
				varErr = err
			}
		}
	}
	return n, varErr
}

func (s *Surreal) reapOne(ctx context.Context, job Job, cutoff time.Time, maxAttempts int) error {
	if job.HeartbeatAt == nil {
		return fmt.Errorf("job %q has no observed heartbeat: %w", job.ID, ErrLeaseLost)
	}
	fence := &heartbeatFence{observed: *job.HeartbeatAt, cutoff: cutoff}
	if job.Attempts+1 >= maxAttempts {
		return s.updateLease(ctx, job,
			`UPDATE type::record($id) SET status = 'failed',
			 error = 'reaped: stale claim, attempts exhausted', finished_at = time::now(),
			 lease_token = NONE, pending_key = NONE
			 WHERE status IN ['claimed', 'running'] AND lease_token = $lease AND claimed_by = $who
			 AND time::nano(heartbeat_at) = $heartbeat_nanos AND heartbeat_at < $cutoff
			 RETURN AFTER`,
			map[string]any{"heartbeat_nanos": fence.observed.UnixNano(), "cutoff": fence.cutoff})
	}
	return s.returnToPending(ctx, job, "reaped: stale claim", time.Now().UTC(), true, fence)
}

func (s *Surreal) SetJobStatus(ctx context.Context, job Job, status JobStatus, errMsg string) error {
	var sql string
	switch status {
	case StatusRunning:
		sql = `UPDATE type::record($id) SET status = 'running', error = $err
			WHERE status = 'claimed' AND lease_token = $lease AND claimed_by = $who RETURN AFTER`
	case StatusDone, StatusFailed:
		sql = `UPDATE type::record($id) SET status = $status, error = $err,
			finished_at = time::now(), lease_token = NONE, pending_key = NONE
			WHERE status = 'running' AND lease_token = $lease AND claimed_by = $who RETURN AFTER`
	default:
		return fmt.Errorf("invalid leased job transition to %q", status)
	}
	return s.updateLease(ctx, job, sql,
		map[string]any{"status": string(status), "err": errMsg})
}

func (s *Surreal) updateLease(ctx context.Context, job Job, sql string, extra map[string]any) error {
	if job.ID == "" || job.LeaseToken == "" || job.ClaimedBy == "" {
		return fmt.Errorf("job %q: %w", job.ID, ErrLeaseLost)
	}
	vars := map[string]any{"id": job.ID, "lease": job.LeaseToken, "who": job.ClaimedBy}
	for key, value := range extra {
		vars[key] = value
	}
	results, err := storeQuery[[]jobRec](ctx, s.accounting, s.db, sql, vars, storeWrite(1))
	if err != nil {
		return err
	}
	if len(firstNonEmpty(results)) == 0 {
		return fmt.Errorf("job %q: %w", job.ID, ErrLeaseLost)
	}
	return nil
}
