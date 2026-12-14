package postgres

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/bmeddeb/phebs/internal/pipelinerefusal"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

const projectionSchema = `
CREATE TABLE phebs.current_job(
 repo text COLLATE "C" REFERENCES phebs.repo(name) ON DELETE CASCADE,
 kind text COLLATE "C" NOT NULL,
 id text COLLATE "C" NOT NULL, created_at bigint[] NOT NULL,
 PRIMARY KEY(repo,kind), FOREIGN KEY(kind,id) REFERENCES phebs.job(kind,id)
);
GRANT SELECT,INSERT,UPDATE ON phebs.current_job TO phebs_runtime`

func project(ctx context.Context, tx pgx.Tx, j *store.Job) error {
	switch j.Kind {
	case store.JobIndex, store.JobExtract, store.JobCallerLeaf, store.JobResolverCatalog:
	default:
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO phebs.current_job AS c(repo,kind,id,created_at)
  SELECT name,$2,$3,$4 FROM phebs.repo WHERE name=$1
  ON CONFLICT(repo,kind) DO UPDATE SET id=excluded.id,created_at=excluded.created_at
  WHERE (c.created_at,c.id)<(excluded.created_at,excluded.id)`, j.Target, j.Kind, strings.TrimPrefix(j.ID, string(j.Kind)+":"), instant(&j.CreatedAt))
	if err != nil {
		return failure(ctx, errJob)
	}
	return nil
}

// Fetch at most four current job links per repo, without scanning history.
const currentJobs = `(SELECT jsonb_agg(jsonb_build_object(
 'kind',j.kind,'id',j.id,'status',j.status,'attempts',j.attempts,
 'message',left(j.error,$1),'truncated',length(j.error)>$1,
 'worker',left(j.claimed_by,$2),'workertruncated',length(j.claimed_by)>$2,
 'created',j.created_at,'gate',j.not_before,'claimed',j.claimed_at,
 'heartbeat',j.heartbeat_at,'finished',j.finished_at,'force',j.force))
 FROM phebs.current_job c JOIN phebs.job j USING(kind,id)
 WHERE c.repo=r.name AND j.target=r.name AND length(j.target)<=$3)`

type projection struct {
	Kind                                        store.JobKind
	ID                                          string
	Status                                      store.JobStatus
	Attempts                                    int
	Message, Worker                             string
	Truncated, WorkerTruncated, Force           bool
	Created, Gate, Claimed, Heartbeat, Finished []int64
}

func applyJobs(st *store.RepoStatus, data []byte) error {
	if data == nil {
		return nil
	}
	var jobs []projection
	if err := json.Unmarshal(data, &jobs); err != nil {
		return errJob
	}
	for _, p := range jobs {
		switch p.Kind {
		case store.JobIndex:
			j := &store.Job{ID: string(p.Kind) + ":" + p.ID, Kind: p.Kind, Target: st.Name, Status: p.Status, Attempts: p.Attempts,
				Error: p.Message, ErrorTruncated: p.Truncated, ClaimedBy: p.Worker, ClaimedByTruncated: p.WorkerTruncated, Force: p.Force}
			created, err := fromInstant(p.Created)
			if err != nil || created == nil {
				return errJob
			}
			j.CreatedAt = *created
			if j.NotBefore, err = fromInstant(p.Gate); err != nil {
				return err
			}
			if j.ClaimedAt, err = fromInstant(p.Claimed); err != nil {
				return err
			}
			if j.HeartbeatAt, err = fromInstant(p.Heartbeat); err != nil {
				return err
			}
			if j.FinishedAt, err = fromInstant(p.Finished); err != nil {
				return err
			}
			st.LastIndexJobState, st.LastIndexJob = store.JobProjectionExact, j
		case store.JobExtract:
			if p.Truncated {
				continue
			}
			st.LastExtractionJobState = store.JobProjectionExact
			st.LastExtractionJob = &store.ExtractionJobProjection{Status: p.Status, Attempts: p.Attempts}
			if r, ok := pipelinerefusal.ParseDurableErrorText(p.Message); ok {
				st.LastExtractionJob.Refusal = &r
			}
		case store.JobCallerLeaf:
			st.LastCallerJobState = store.JobProjectionExact
			st.LastCallerJob = &store.CallerJobProjection{Status: p.Status, Attempts: p.Attempts}
		case store.JobResolverCatalog:
			st.LastResolverJobState = store.JobProjectionExact
			st.LastResolverJob = &store.ResolverJobProjection{Status: p.Status, Attempts: p.Attempts}
		}
	}
	return nil
}
