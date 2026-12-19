package postgres

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/bmeddeb/phebs/internal/readaccounting"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/typedindex"
	"github.com/jackc/pgx/v5"
)

// Immutable parent and successor survive repository deletion. The live
// selection belongs to one incarnation. Growth is installation-wide and
// cannot be forfeited by replacing an intent, lease, or current pointer.
const typedExecutionSchema = `
CREATE UNIQUE INDEX typed_root_key ON phebs.typed_index_request(root);
CREATE UNIQUE INDEX typed_attempt_key ON phebs.typed_index_attempt(id);
ALTER TABLE phebs.typed_index_attempt ADD COLUMN held boolean NOT NULL DEFAULT false,
 ADD CHECK (held=COALESCE((convert_from(body,'UTF8')::jsonb #>> '{growth,state}')='held',false));
CREATE UNIQUE INDEX typed_single_holder ON phebs.typed_index_attempt(held) WHERE held;
CREATE TABLE phebs.typed_index_plan (
 repo text COLLATE "C" NOT NULL, root text NOT NULL, digest text NOT NULL,
 successor text UNIQUE NOT NULL, body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 8192),
 PRIMARY KEY(repo,root), FOREIGN KEY(repo,root) REFERENCES phebs.typed_index_request(repo,root)
);
CREATE TABLE phebs.typed_index_current (
 repo text COLLATE "C" PRIMARY KEY REFERENCES phebs.repo(name) ON DELETE CASCADE,
 root text NOT NULL, attempt text NOT NULL, body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 4096),
 FOREIGN KEY(repo,root,attempt) REFERENCES phebs.typed_index_attempt(repo,root,id)
);
CREATE UNIQUE INDEX typed_plan_key ON phebs.typed_index_plan(root);
CREATE INDEX typed_running_schedule ON phebs.generation_schedule(repository,stage,generation) WHERE running>0;
GRANT SELECT,INSERT ON phebs.typed_index_plan TO phebs_runtime;
GRANT SELECT,INSERT,UPDATE ON phebs.typed_index_current TO phebs_runtime;
`

type typedBinding struct {
	store.TypedIndexWork
	authority typedAuthority
}

type typedPlanRow store.TypedPlanRecord

const typedPlanFields = `r.root,r.source_epoch,r.body,COALESCE(p.digest,''),COALESCE(p.successor,''),p.body`
const retainedTypedRootSQL = `SELECT ` + typedPlanFields + ` FROM phebs.typed_index_request r
 LEFT JOIN phebs.typed_index_plan p USING(repo,root)
 WHERE r.repo=$1 AND r.root IN ($2,(SELECT root FROM phebs.typed_index_plan WHERE repo=$1 AND successor=$2))`

const typedRootSQL = retainedTypedRootSQL + ` AND NOT EXISTS(SELECT FROM phebs.typed_retirement t WHERE t.root=r.root)`

func (r typedPlanRow) bind(ctx context.Context, a typedAuthority) (typedBinding, error) {
	var b typedBinding
	if r.Epoch != a.epoch {
		return b, typedindex.Stale
	}
	if _, err := store.DecodeTypedPlanningRequest(a.source.Repository, r.Root, string(r.Body), r.Epoch); err != nil {
		return b, err
	}
	parent, _, err := a.intent.AdmitPlanningRequest(ctx, a.source, a.profile, r.Body)
	if err != nil {
		return b, err
	}
	if parent.Digest() != r.Root {
		return b, typedindex.Invalid
	}
	b.authority = a
	b.Parent, b.Admission, b.RootDigest = parent, parent, r.Root
	if r.Execution != nil {
		child, raw, err := b.successor(ctx, r.Plan)
		if err != nil {
			return b, err
		}
		if child.Digest() != r.Successor || !bytes.Equal(raw, r.Execution) {
			return b, typedindex.Invalid
		}
		b.Admission, b.PlanDigest = child, r.Plan
	}
	return b, nil
}

func (b typedBinding) successor(ctx context.Context, digest string) (typedindex.Admission, []byte, error) {
	req, err := typedindex.PlannedSuccessor(ctx, b.Parent, digest)
	if err != nil {
		return typedindex.Admission{}, nil, err
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return typedindex.Admission{}, nil, typedindex.Invalid
	}
	a := b.authority
	child, err := typedindex.Admit(ctx, typedindex.Authority{Enabled: true, Administrator: true, Source: a.source,
		Profile:        typedindex.Epoch{Number: uint64(a.intent.ProfileEpoch), Digest: a.intent.ProfileDigest},
		UniverseDigest: a.intent.UniverseDigest, ParentRequestDigest: b.RootDigest, PlanDigest: digest}, a.profile, raw)
	return child, raw, err
}

func (s *Store) SealTypedIndexPlan(ctx context.Context, c store.GenerationChunk, plan typedindex.PackagePlan) (typedindex.Admission, error) {
	var child typedindex.Admission
	err := s.mutateTyped(ctx, c, func(ctx context.Context, tx pgx.Tx, b typedBinding, a *store.TypedIndexAttemptRecord) error {
		if a.Stage != store.TypedPlanning {
			return typedindex.Stale
		}
		if _, err := typedindex.DecodePackagePlan(ctx, b.Parent, plan.Bytes(), plan.Digest()); err != nil {
			return err
		}
		next, raw, err := b.successor(ctx, plan.Digest())
		if err != nil {
			return err
		}
		child = next
		if b.PlanDigest != "" {
			if b.PlanDigest != plan.Digest() || next.Digest() != b.Admission.Digest() {
				return typedindex.Stale
			}
		} else {
			if err := readaccounting.Charge(ctx, readaccounting.StoreWriteAttempt, 1); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO phebs.typed_index_plan(repo,root,digest,successor,body) VALUES($1,$2,$3,$4,$5)`, c.Repository, c.Generation, plan.Digest(), next.Digest(), raw); err != nil {
				return failure(ctx, errRepository)
			}
			body, err := b.authority.intent.EncodeDesired(next.Digest())
			if err != nil {
				return err
			}
			if err := saveTypedIntent(ctx, tx, c.Repository, body); err != nil {
				return err
			}
		}
		a.Request, a.Stage = next.Digest(), store.TypedExecution
		a.States[1], a.States[2] = "complete", "running"
		return nil
	})
	if err != nil {
		return typedindex.Admission{}, err
	}
	return child, nil
}
