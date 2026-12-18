package postgres

// The projection is only a link to a job, never a lease. Expiring a terminal
// row removes its link atomically. A concurrent replacement has a different id.
const retentionSchema = `
CREATE TABLE phebs.lifecycle_cursor(owner text COLLATE "C" PRIMARY KEY, cursor text NOT NULL, revision bigint NOT NULL CHECK(revision>0),trim_count integer CHECK(trim_count BETWEEN 0 AND 16));
GRANT SELECT,INSERT,UPDATE ON phebs.lifecycle_cursor TO phebs_runtime;
ALTER TABLE phebs.current_job DROP CONSTRAINT current_job_kind_id_fkey,
 ADD FOREIGN KEY(kind,id) REFERENCES phebs.job(kind,id) ON DELETE CASCADE;
CREATE INDEX current_job_history ON phebs.current_job(kind,id);
CREATE INDEX job_expiry ON phebs.job(kind,finished_at,id) WHERE status IN ('done','failed','canceled') AND finished_at IS NOT NULL;
CREATE INDEX schedule_rollback ON phebs.generation_schedule(repository,stage,updated_at DESC,digest DESC) WHERE status<>'active';
CREATE INDEX schedule_history ON phebs.generation_schedule(digest) WHERE status<>'active';
CREATE INDEX chunk_running ON phebs.generation_chunk(digest) WHERE status='running';
CREATE INDEX schedule_root ON phebs.generation_schedule(repository,stage,generation);
CREATE INDEX service_plan_schedule ON phebs.service_plan(schedule);
GRANT DELETE ON phebs.job,phebs.generation_schedule,phebs.generation_chunk,
 phebs.typed_index_attempt,phebs.typed_index_state,phebs.typed_index_plan,phebs.typed_index_request TO phebs_runtime;
CREATE TABLE phebs.typed_retirement(root text PRIMARY KEY REFERENCES phebs.typed_index_request(root) ON DELETE CASCADE);
GRANT SELECT,INSERT ON phebs.typed_retirement TO phebs_runtime;

-- A constant column permits row locking without UPDATE on immutable bytes.
ALTER TABLE phebs.evidence_atom ADD COLUMN guard boolean NOT NULL DEFAULT true CHECK(guard);
GRANT UPDATE(guard) ON phebs.evidence_atom TO phebs_runtime;
ALTER TABLE phebs.evidence_run ADD COLUMN pins bigint NOT NULL DEFAULT 0 CHECK(pins>=0);
UPDATE phebs.evidence_run r SET pins=n FROM (SELECT run_id,count(*) n FROM phebs.evidence_pin GROUP BY run_id) p WHERE r.id=p.run_id;
CREATE FUNCTION phebs.pin_delta() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='DELETE' THEN
  UPDATE phebs.evidence_run SET pins=pins-1 WHERE id=OLD.run_id;
 ELSE
  UPDATE phebs.evidence_run SET pins=pins+1 WHERE id=NEW.run_id;
 END IF;
 RETURN NULL;
END $$;
CREATE TRIGGER evidence_pin_delta AFTER INSERT OR DELETE ON phebs.evidence_pin FOR EACH ROW EXECUTE FUNCTION phebs.pin_delta();
ALTER TABLE phebs.evidence_run ADD COLUMN roots integer NOT NULL DEFAULT 0 CHECK(roots>=0);
UPDATE phebs.evidence_run r SET roots=n FROM (
 SELECT ref,count(*) n FROM (SELECT run_id AS ref FROM phebs.evidence_root UNION ALL SELECT prior FROM phebs.evidence_root) x
 WHERE ref IS NOT NULL GROUP BY ref) refs WHERE r.id=ref;
CREATE FUNCTION phebs.root_delta() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP<>'INSERT' THEN
  UPDATE phebs.evidence_run SET roots=roots-1 WHERE id IN (OLD.run_id,OLD.prior);
 END IF;
 IF TG_OP<>'DELETE' THEN
  UPDATE phebs.evidence_run SET roots=roots+1 WHERE id IN (NEW.run_id,NEW.prior);
 END IF;
 RETURN NULL;
END $$;
CREATE TRIGGER evidence_root_delta AFTER INSERT OR DELETE OR UPDATE OF run_id,prior ON phebs.evidence_root
 FOR EACH ROW EXECUTE FUNCTION phebs.root_delta();
CREATE INDEX partition_unrooted ON phebs.evidence_run(started,id) WHERE pins=0 AND roots=0 AND seal<>'';
CREATE INDEX evidence_unpinned ON phebs.evidence_run((status='deleting') DESC,started,id)
 WHERE pins=0 AND status IN ('deleting','aborted','superseded');
CREATE INDEX session_retention ON phebs.auth_session(expiry,token_hash);
CREATE INDEX proof_inventory ON phebs.evidence_pin(run_id,owner_key) WHERE owner LIKE 'proof-bundle:%';
CREATE INDEX other_inventory ON phebs.evidence_pin(run_id,owner_key) WHERE owner NOT LIKE 'proof-bundle:%';
CREATE INDEX evidence_stale ON phebs.evidence_run(started,id) WHERE pins=0 AND status='staged' AND NOT active AND seal='';

CREATE INDEX service_ref_root ON phebs.service_reference(root);
CREATE INDEX service_candidate_root ON phebs.service_candidate(root);
CREATE TABLE phebs.catalog_history(
 digest text COLLATE "C" PRIMARY KEY REFERENCES phebs.service_object ON DELETE CASCADE,
 repo text COLLATE "C" NOT NULL, backend text NOT NULL, recorded timestamptz NOT NULL DEFAULT statement_timestamp(),
 authority text COLLATE "C" REFERENCES phebs.service_authority, collecting boolean NOT NULL DEFAULT false, logical_bytes bigint NOT NULL CHECK(logical_bytes>=0));
CREATE INDEX catalog_authority ON phebs.catalog_history(authority);
CREATE TABLE phebs.service_drain(
 repo text COLLATE "C" PRIMARY KEY REFERENCES phebs.repo(name) ON DELETE CASCADE,
 service_key text COLLATE "C" NOT NULL,revision bigint NOT NULL);
GRANT SELECT,INSERT,UPDATE,DELETE ON phebs.service_drain TO phebs_runtime;
CREATE INDEX catalog_scan ON phebs.catalog_history(backend,digest);
CREATE INDEX catalog_floor ON phebs.catalog_history(repo,backend,recorded DESC,digest DESC) WHERE NOT collecting;
CREATE TABLE phebs.catalog_edge(
 root text COLLATE "C" REFERENCES phebs.catalog_history, member text COLLATE "C" REFERENCES phebs.service_object,
 PRIMARY KEY(root,member));
CREATE INDEX catalog_member ON phebs.catalog_edge(member);
GRANT SELECT,INSERT,UPDATE(collecting) ON phebs.catalog_history TO phebs_runtime;
GRANT SELECT,INSERT,DELETE ON phebs.catalog_edge TO phebs_runtime;
ALTER TABLE phebs.service_state ADD COLUMN desired_root text, ADD COLUMN active_root text;
ALTER TABLE phebs.service_summary ADD COLUMN desired_root text, ADD COLUMN active_root text;
CREATE FUNCTION phebs.service_roots() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE v jsonb := convert_from(NEW.payload,'UTF8')::jsonb;
BEGIN
 NEW.desired_root:=coalesce(v->>'DesiredCatalogGeneration',v->>'CatalogGeneration');
 NEW.active_root:=v->>'ActiveCatalogGeneration';
 RETURN NEW;
END $$;
CREATE TRIGGER state_roots BEFORE INSERT OR UPDATE ON phebs.service_state FOR EACH ROW EXECUTE FUNCTION phebs.service_roots();
CREATE TRIGGER summary_roots BEFORE INSERT OR UPDATE ON phebs.service_summary FOR EACH ROW EXECUTE FUNCTION phebs.service_roots();
UPDATE phebs.service_state SET payload=payload;
UPDATE phebs.service_summary SET payload=payload;
CREATE INDEX state_desired ON phebs.service_state(desired_root);
CREATE INDEX state_active ON phebs.service_state(active_root);
CREATE INDEX summary_desired ON phebs.service_summary(desired_root);
CREATE INDEX summary_active ON phebs.service_summary(active_root);
`
