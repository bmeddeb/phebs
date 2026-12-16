package postgres

// Rows are sparse versions. A summary is the commit point for a complete
// reconciliation. A selector pins one exact summary across later writes.
const serviceSchema = `
CREATE TABLE phebs.service_object(
 digest text COLLATE "C" PRIMARY KEY, payload bytea NOT NULL
);
CREATE TABLE phebs.service_authority(
 identity text COLLATE "C" PRIMARY KEY, logical_digest text NOT NULL
);
CREATE TABLE phebs.service_candidate(
 repo text COLLATE "C" REFERENCES phebs.repo(name) ON DELETE CASCADE,
 backend text NOT NULL, root text COLLATE "C" REFERENCES phebs.service_object NOT NULL,
 revision bigint NOT NULL CHECK(revision>0), published timestamptz NOT NULL,
 PRIMARY KEY(repo,backend)
);
CREATE TABLE phebs.service_plan(
 repo text COLLATE "C" REFERENCES phebs.repo(name) ON DELETE CASCADE,
 phase text NOT NULL, schedule text REFERENCES phebs.generation_schedule NOT NULL,
 payload bytea NOT NULL, PRIMARY KEY(repo,phase)
);
CREATE TABLE phebs.service_summary(
 repo text COLLATE "C" REFERENCES phebs.repo(name) ON DELETE CASCADE,
 backend text NOT NULL, revision bigint CHECK(revision>0), digest text NOT NULL,
 payload bytea NOT NULL, PRIMARY KEY(repo,backend,revision)
);
CREATE TABLE phebs.service_state(
 repo text COLLATE "C" REFERENCES phebs.repo(name) ON DELETE CASCADE,
 backend text NOT NULL, service_key text COLLATE "C", revision bigint CHECK(revision>0),
 payload bytea NOT NULL, PRIMARY KEY(repo,backend,service_key,revision)
);
CREATE INDEX service_page ON phebs.service_state(repo,backend,service_key,revision DESC);
CREATE TABLE phebs.service_reference(
 generation text COLLATE "C" PRIMARY KEY, repo text COLLATE "C" REFERENCES phebs.repo(name) ON DELETE CASCADE NOT NULL,
 root text COLLATE "C" REFERENCES phebs.service_object NOT NULL, payload bytea NOT NULL
);
CREATE TABLE phebs.service_selector(
 repo text COLLATE "C" PRIMARY KEY REFERENCES phebs.repo(name) ON DELETE CASCADE,
 backend text NOT NULL, revision bigint NOT NULL, payload bytea NOT NULL,
 FOREIGN KEY(repo,backend,revision) REFERENCES phebs.service_summary
);
GRANT SELECT,INSERT,DELETE ON phebs.service_object,phebs.service_authority,phebs.service_summary,phebs.service_state,phebs.service_reference TO phebs_runtime;
GRANT SELECT,INSERT,UPDATE,DELETE ON phebs.service_candidate,phebs.service_plan,phebs.service_selector TO phebs_runtime`
