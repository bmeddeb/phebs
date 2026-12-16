package postgres

// Scope hashes keep large user-supplied strings out of index keys. A run
// owns all its rows except immutable atoms, which are shared across repos.
// Retain runs across repo deletion so a pinned proof can still resolve.
const evidenceSchema = `
CREATE TABLE phebs.evidence_run (
 id text PRIMARY KEY, repo text COLLATE "C" NOT NULL, scope text NOT NULL,
 head text NOT NULL, unit text NOT NULL, domain text COLLATE "C" NOT NULL,
 started timestamptz NOT NULL, metadata bytea NOT NULL,
 status text NOT NULL DEFAULT 'staged' CHECK(status IN ('staged','published','aborted','superseded','deleting')),
 candidate text NOT NULL, binding bytea, plan text NOT NULL, seal text NOT NULL DEFAULT '', seal_hash bytea, refused boolean NOT NULL DEFAULT false,
 active boolean NOT NULL, facts bigint NOT NULL DEFAULT 0, rows_count bigint NOT NULL DEFAULT 0,
 refs bigint NOT NULL DEFAULT 0, chunks bigint NOT NULL DEFAULT 0,
 CHECK(facts>=0 AND rows_count>=0 AND refs>=0 AND chunks>=0),
 CHECK((seal='')=(seal_hash IS NULL)),
 CHECK(NOT active OR (status='staged' AND seal='' AND plan<>'')),
 CHECK(seal='' OR (status='staged' AND plan<>'' AND NOT active))
);
CREATE UNIQUE INDEX evidence_published ON phebs.evidence_run(scope) WHERE status='published';
CREATE INDEX evidence_live ON phebs.evidence_run(repo) WHERE status IN ('staged','published');
CREATE INDEX evidence_expiry ON phebs.evidence_run(status,started,id);
CREATE TABLE phebs.evidence_attempt (
 scope text PRIMARY KEY, repo text NOT NULL, run_id text NOT NULL UNIQUE,
 status text NOT NULL, payload bytea NOT NULL
);
CREATE INDEX evidence_attempt_repo ON phebs.evidence_attempt(repo);
CREATE TABLE phebs.evidence_outcome (
 repo text NOT NULL REFERENCES phebs.repo(name) ON DELETE CASCADE,
 domain text NOT NULL, scope text NOT NULL, repair boolean NOT NULL, payload bytea NOT NULL,
 PRIMARY KEY(repo,domain)
);
CREATE TABLE phebs.evidence_atom (id text PRIMARY KEY, payload bytea NOT NULL);
CREATE TABLE phebs.evidence_occurrence (
 run_id text NOT NULL REFERENCES phebs.evidence_run, id text COLLATE "C" NOT NULL,
 atom text NOT NULL REFERENCES phebs.evidence_atom, payload bytea NOT NULL,
 PRIMARY KEY(run_id,id)
);
CREATE INDEX evidence_locator ON phebs.evidence_occurrence(run_id,atom,id);
CREATE INDEX evidence_shared ON phebs.evidence_occurrence(atom);
CREATE TABLE phebs.evidence_assertion (
 run_id text NOT NULL REFERENCES phebs.evidence_run, id text COLLATE "C" NOT NULL,
 predicate bytea NOT NULL, subject bytea NOT NULL, object_value bytea NOT NULL, lineage bytea NOT NULL,
 unresolved boolean NOT NULL, refs integer NOT NULL CHECK(refs>0), payload bytea NOT NULL,
 PRIMARY KEY(run_id,id)
);
CREATE INDEX evidence_reverse ON phebs.evidence_assertion(run_id,md5(predicate),md5(object_value));
CREATE TABLE phebs.evidence_chunk (
 run_id text NOT NULL REFERENCES phebs.evidence_run, id text NOT NULL, digest text NOT NULL,
 facts bigint NOT NULL CHECK(facts>=0), rows_count bigint NOT NULL CHECK(rows_count>=0), refs bigint NOT NULL CHECK(refs>=0),
 PRIMARY KEY(run_id,id)
);
CREATE TABLE phebs.evidence_root (
 repo text NOT NULL REFERENCES phebs.repo(name) ON DELETE CASCADE,
 domain text NOT NULL, run_id text NOT NULL UNIQUE REFERENCES phebs.evidence_run,
 prior text REFERENCES phebs.evidence_run, projection bytea NOT NULL, payload bytea NOT NULL,
 PRIMARY KEY(repo,domain)
);
CREATE INDEX evidence_prior ON phebs.evidence_root(prior);
CREATE TABLE phebs.evidence_pin (
 run_id text NOT NULL REFERENCES phebs.evidence_run, owner text NOT NULL,
 owner_key bytea NOT NULL, partitioned boolean NOT NULL, PRIMARY KEY(run_id,owner_key)
);
GRANT SELECT,INSERT,DELETE ON phebs.evidence_atom,phebs.evidence_occurrence,
 phebs.evidence_chunk,phebs.evidence_pin TO phebs_runtime;
GRANT SELECT,INSERT,UPDATE,DELETE ON phebs.evidence_run,phebs.evidence_assertion,
 phebs.evidence_attempt,phebs.evidence_outcome,phebs.evidence_root TO phebs_runtime`
