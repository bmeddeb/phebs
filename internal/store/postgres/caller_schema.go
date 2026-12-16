package postgres

// Immutable execution state survives a control-only repair. Publication
// belongs to the live resolver and its retirement advances the counter once,
// including on a cascading candidate delete or an offline restore clear.
const callerSchema = `
-- Keep evidence keyset comparisons byte-ordered on upgraded fixtures too.
ALTER TABLE phebs.evidence_run ALTER COLUMN id TYPE text COLLATE "C";
ALTER TABLE phebs.evidence_atom ALTER COLUMN id TYPE text COLLATE "C";
ALTER TABLE phebs.evidence_attempt ALTER COLUMN run_id TYPE text COLLATE "C";
ALTER TABLE phebs.evidence_occurrence ALTER COLUMN run_id TYPE text COLLATE "C", ALTER COLUMN atom TYPE text COLLATE "C";
ALTER TABLE phebs.evidence_assertion ALTER COLUMN run_id TYPE text COLLATE "C";
ALTER TABLE phebs.evidence_chunk ALTER COLUMN run_id TYPE text COLLATE "C", ALTER COLUMN id TYPE text COLLATE "C";
ALTER TABLE phebs.evidence_root ALTER COLUMN run_id TYPE text COLLATE "C", ALTER COLUMN prior TYPE text COLLATE "C";
ALTER TABLE phebs.evidence_pin ALTER COLUMN run_id TYPE text COLLATE "C";

ALTER TABLE phebs.repo ADD COLUMN caller_revision bigint NOT NULL DEFAULT 0 CHECK(caller_revision>=0);
CREATE TABLE phebs.caller_outcome (
 repo text COLLATE "C" REFERENCES phebs.repo(name) ON DELETE CASCADE,
 generation text COLLATE "C" NOT NULL, domain text COLLATE "C" NOT NULL, prefix text COLLATE "C" NOT NULL,
 succeeded boolean NOT NULL, payload bytea NOT NULL,
 PRIMARY KEY(repo,generation,domain,prefix)
);
CREATE TABLE phebs.caller_admission (
 repo text COLLATE "C" REFERENCES phebs.repo(name) ON DELETE CASCADE,
 generation text COLLATE "C" NOT NULL, payload bytea NOT NULL,
 PRIMARY KEY(repo,generation)
);
CREATE TABLE phebs.caller_publication (
 repo text COLLATE "C" PRIMARY KEY REFERENCES phebs.resolver_catalog(repo) ON DELETE CASCADE,
 generation text COLLATE "C" NOT NULL, pair_count integer NOT NULL CHECK(pair_count>=0),
 canonical_bytes bigint NOT NULL CHECK(canonical_bytes>=0),
 summary bytea NOT NULL, pairs bytea NOT NULL,
 CHECK(pair_count=json_array_length(convert_from(pairs,'UTF8')::json))
);
CREATE FUNCTION phebs.retire_caller() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 UPDATE phebs.repo SET caller_revision=caller_revision+1 WHERE name=OLD.repo;
 RETURN OLD;
END
$$;
CREATE TRIGGER caller_retired AFTER DELETE ON phebs.caller_publication
 FOR EACH ROW EXECUTE FUNCTION phebs.retire_caller();
GRANT SELECT,INSERT,DELETE ON phebs.caller_outcome,phebs.caller_admission TO phebs_runtime;
GRANT SELECT,INSERT,UPDATE,DELETE ON phebs.caller_publication TO phebs_runtime`
