package postgres

import (
	"context"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/jackc/pgx/v5"
)

// Offline migrations and the runtime session exclude one another.
const ownershipLock int64 = 72844077

// Append only. The first migration creates the version record. The second
// reserves the installation identity and fencing counter used by PHEBS-78.
var migrations = []string{
	`CREATE TABLE phebs.schema_version (
   singleton boolean PRIMARY KEY CHECK (singleton),
   version integer NOT NULL CHECK (version >= 0)
 );
 INSERT INTO phebs.schema_version VALUES (true, 0);
 GRANT SELECT ON phebs.schema_version TO phebs_runtime`,
	`CREATE TABLE phebs.installation (
   singleton boolean PRIMARY KEY CHECK (singleton),
   identity uuid,
   epoch bigint NOT NULL CHECK (epoch >= 0)
 );
 INSERT INTO phebs.installation VALUES (true, NULL, 0);
 GRANT SELECT, UPDATE (identity,epoch) ON phebs.installation TO phebs_runtime`,
	`UPDATE phebs.installation SET identity=gen_random_uuid() WHERE identity IS NULL AND epoch=0;
 ALTER TABLE phebs.installation ALTER COLUMN identity SET NOT NULL;
 REVOKE UPDATE(identity) ON phebs.installation FROM phebs_runtime`,
	repositorySchema,
	queueSchema,
	projectionSchema,
	authSchema,
	permissionSchema,
	eventSchema,
	generationSchema,
	publicationSchema,
	evidenceSchema,
	callerSchema,
	serviceSchema,
	typedIntentSchema,
	typedRequestSchema,
	typedExecutionSchema,
	proofSchema,
	retentionSchema,
}

// SchemaVersion is the version installed by a successful offline migration.
func SchemaVersion() int { return len(migrations) }

// Migrate runs offline on its own connection. The migration and version
// advance commit together. A new invocation reads the committed version even
// if the previous client lost its connection while committing.
func Migrate(ctx context.Context, s config.Storage) error {
	return migrate(ctx, s, migrations)
}

func migrate(ctx context.Context, s config.Storage, steps []string) error {
	ctx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	c, err := poolConfig(s, migrator)
	if err != nil {
		return err
	}
	conn, err := pgx.ConnectConfig(ctx, c.ConnConfig)
	if err != nil {
		return failure(ctx, errConnection)
	}
	defer closeSession(conn)
	if err := c.AfterConnect(ctx, conn); err != nil {
		return failure(ctx, errConnection)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return failure(ctx, errMigration)
	}
	// Closing this dedicated connection also rolls back any failed attempt.
	// Acquire before inspecting the catalog, including on simultaneous first use.
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", ownershipLock); err != nil {
		return failure(ctx, errMigration)
	}
	if err := refusePendingRestore(ctx, tx); err != nil {
		return err
	}
	var exists bool
	if err = tx.QueryRow(ctx, "SELECT to_regclass('phebs.schema_version') IS NOT NULL").Scan(&exists); err != nil {
		return failure(ctx, errMigration)
	}
	var version int
	if exists {
		if err = tx.QueryRow(ctx, "SELECT version FROM phebs.schema_version WHERE singleton").Scan(&version); err != nil || version < 1 || version > len(steps) {
			return failure(ctx, errSchema)
		}
	}
	for i := version; i < len(steps); i++ {
		if _, err = tx.Exec(ctx, steps[i]); err != nil {
			return failure(ctx, errMigration)
		}
		if steps[i] == retentionSchema {
			if err := indexCatalogHistory(ctx, tx); err != nil {
				return failure(ctx, errMigration)
			}
		}
		tag, err := tx.Exec(ctx, "UPDATE phebs.schema_version SET version=$1 WHERE singleton AND version=$2", i+1, i)
		if err != nil || tag.RowsAffected() != 1 {
			return failure(ctx, errMigration)
		}
	}
	if len(steps) == len(migrations) {
		if err := checkSchema(ctx, tx); err != nil {
			return err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return failure(ctx, errMigration)
	}
	return nil
}

type querier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func checkSchema(ctx context.Context, q querier) error {
	var ok bool
	err := q.QueryRow(ctx, `SELECT v.version=$1 AND i.epoch>=0 AND i.identity IS NOT NULL
   AND NOT has_column_privilege('phebs_runtime','phebs.installation','identity','UPDATE')
   AND has_column_privilege('phebs_runtime','phebs.installation','epoch','UPDATE')
   AND NOT has_table_privilege('phebs_runtime','phebs.schema_version','INSERT,UPDATE,DELETE,TRUNCATE')
   AND NOT has_table_privilege('phebs_runtime','phebs.installation','INSERT,DELETE,TRUNCATE')
   AND has_table_privilege('phebs_runtime','phebs.repo','SELECT')
   AND has_table_privilege('phebs_runtime','phebs.repo_connection','SELECT')
   AND has_table_privilege('phebs_runtime','phebs.job','SELECT')
   AND to_regclass('phebs.pending_target') IS NOT NULL
   AND has_table_privilege('phebs_runtime','phebs.current_job','SELECT')
   AND has_table_privilege('phebs_runtime','phebs.auth_user','SELECT')
   AND has_table_privilege('phebs_runtime','phebs.api_key','SELECT')
   AND has_table_privilege('phebs_runtime','phebs.auth_session','SELECT')
   AND has_table_privilege('phebs_runtime','phebs.auth_setup','SELECT')
   AND EXISTS(SELECT FROM phebs.auth_setup WHERE singleton)
   AND has_table_privilege('phebs_runtime','phebs.repo_permission','SELECT')
   AND has_table_privilege('phebs_runtime','phebs.repo_permission','INSERT')
   AND has_table_privilege('phebs_runtime','phebs.repo_permission','DELETE')
   AND has_table_privilege('phebs_runtime','phebs.audit_event','SELECT')
   AND has_table_privilege('phebs_runtime','phebs.audit_event','INSERT')
   AND has_table_privilege('phebs_runtime','phebs.audit_event','DELETE')
   AND NOT has_table_privilege('phebs_runtime','phebs.audit_event','UPDATE,TRUNCATE')
   AND has_table_privilege('phebs_runtime','phebs.usage_event','SELECT')
   AND has_table_privilege('phebs_runtime','phebs.usage_event','INSERT')
   AND has_table_privilege('phebs_runtime','phebs.usage_event','DELETE')
   AND NOT has_table_privilege('phebs_runtime','phebs.usage_event','UPDATE,TRUNCATE')
   AND has_table_privilege('phebs_runtime','phebs.proof_bundle','SELECT')
   AND has_table_privilege('phebs_runtime','phebs.proof_bundle','INSERT')
   AND has_table_privilege('phebs_runtime','phebs.proof_bundle','DELETE')
   AND NOT has_table_privilege('phebs_runtime','phebs.proof_bundle','UPDATE,TRUNCATE')
   AND has_column_privilege('phebs_runtime','phebs.proof_bundle','retained_sec','UPDATE')
   AND has_column_privilege('phebs_runtime','phebs.proof_bundle','retained_ns','UPDATE')
   AND has_table_privilege('phebs_runtime','phebs.typed_index_plan','SELECT')
   AND has_table_privilege('phebs_runtime','phebs.typed_index_plan','INSERT')
   AND NOT has_table_privilege('phebs_runtime','phebs.typed_index_plan','UPDATE,TRUNCATE')
   AND has_table_privilege('phebs_runtime','phebs.typed_index_request','SELECT')
   AND has_table_privilege('phebs_runtime','phebs.typed_index_request','INSERT')
   AND NOT has_table_privilege('phebs_runtime','phebs.typed_index_request','UPDATE,TRUNCATE')
   AND NOT EXISTS (
     SELECT FROM (VALUES ('phebs.generation_repo'), ('phebs.generation_schedule'), ('phebs.generation_chunk'),
                         ('phebs.typed_index_intent'), ('phebs.typed_index_attempt'), ('phebs.typed_index_state'), ('phebs.typed_index_current')) t(name)
     WHERE NOT has_table_privilege('phebs_runtime',name,'SELECT')
        OR NOT has_table_privilege('phebs_runtime',name,'INSERT')
        OR NOT has_table_privilege('phebs_runtime',name,'UPDATE')
        OR has_table_privilege('phebs_runtime',name,'TRUNCATE')
 OR has_table_privilege('phebs_runtime',name,'DELETE')<>(name IN ('phebs.typed_index_attempt','phebs.typed_index_state','phebs.generation_schedule','phebs.generation_chunk')))
 AND NOT EXISTS(SELECT FROM (VALUES ('phebs.job'),('phebs.typed_index_plan'),('phebs.typed_index_request'),('phebs.catalog_edge')) t(name)
 WHERE NOT has_table_privilege('phebs_runtime',name,'DELETE'))
 AND has_table_privilege('phebs_runtime','phebs.lifecycle_cursor','UPDATE')
 AND has_table_privilege('phebs_runtime','phebs.service_drain','UPDATE')
 AND has_table_privilege('phebs_runtime','phebs.typed_retirement','INSERT')
 AND has_column_privilege('phebs_runtime','phebs.catalog_history','collecting','UPDATE')
 AND has_column_privilege('phebs_runtime','phebs.evidence_run','pins','SELECT')
 AND has_column_privilege('phebs_runtime','phebs.evidence_atom','guard','UPDATE')
 AND NOT has_column_privilege('phebs_runtime','phebs.evidence_atom','payload','UPDATE')
   AND NOT EXISTS (
     SELECT FROM (VALUES ('phebs.candidate_manifest'), ('phebs.resolver_catalog'), ('phebs.resolver_declaration')) t(name)
     WHERE NOT has_table_privilege('phebs_runtime',name,'SELECT')
        OR NOT has_table_privilege('phebs_runtime',name,'INSERT')
        OR NOT has_table_privilege('phebs_runtime',name,'DELETE')
        OR has_table_privilege('phebs_runtime',name,'UPDATE,TRUNCATE'))
   AND NOT EXISTS (
     SELECT FROM (VALUES ('phebs.evidence_run',true),('phebs.evidence_assertion',true),
       ('phebs.evidence_attempt',true),('phebs.evidence_outcome',true),('phebs.evidence_root',true),
       ('phebs.evidence_atom',false),('phebs.evidence_occurrence',false),('phebs.evidence_chunk',false),
       ('phebs.evidence_pin',false)) t(name,mutable)
     WHERE NOT has_table_privilege('phebs_runtime',name,'SELECT')
        OR NOT has_table_privilege('phebs_runtime',name,'INSERT')
        OR NOT has_table_privilege('phebs_runtime',name,'DELETE')
        OR has_table_privilege('phebs_runtime',name,'UPDATE') <> mutable
        OR has_table_privilege('phebs_runtime',name,'TRUNCATE'))
   AND NOT EXISTS (
     SELECT FROM (VALUES ('phebs.caller_outcome',false),('phebs.caller_admission',false),
       ('phebs.caller_publication',true), ('phebs.service_object',false),
       ('phebs.service_authority',false), ('phebs.service_candidate',true), ('phebs.service_plan',true),
       ('phebs.service_summary',false), ('phebs.service_state',false), ('phebs.service_reference',false),
       ('phebs.service_selector',true)) t(name,mutable)
     WHERE NOT has_table_privilege('phebs_runtime',name,'SELECT')
        OR NOT has_table_privilege('phebs_runtime',name,'INSERT')
        OR NOT has_table_privilege('phebs_runtime',name,'DELETE')
        OR has_table_privilege('phebs_runtime',name,'UPDATE') <> mutable
        OR has_table_privilege('phebs_runtime',name,'TRUNCATE'))
   AND EXISTS(SELECT FROM pg_trigger WHERE tgrelid='phebs.caller_publication'::regclass
     AND tgname='caller_retired' AND tgenabled IN ('O','A'))
   AND to_regclass('phebs.generation_current') IS NOT NULL
   AND pg_typeof(i.identity)='uuid'::regtype AND pg_typeof(i.epoch)='bigint'::regtype
   FROM phebs.schema_version v CROSS JOIN phebs.installation i
   WHERE v.singleton AND i.singleton`, len(migrations)).Scan(&ok)
	if err != nil || !ok {
		return failure(ctx, errSchema)
	}
	return nil
}
