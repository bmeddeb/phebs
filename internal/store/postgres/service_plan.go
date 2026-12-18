package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	sc "github.com/bmeddeb/phebs/internal/servicecatalog"
	v3 "github.com/bmeddeb/phebs/internal/servicecatalogv3"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

const reconcilePhase = "reconcile"
const activatePhase = "activate"

func getServicePlan(ctx context.Context, q querier, repo, phase string) (store.ServiceStateV3Plan, error) {
	var p store.ServiceStateV3Plan
	var raw []byte
	var digest string
	err := q.QueryRow(ctx, "SELECT schedule,payload FROM phebs.service_plan WHERE repo=$1 AND phase=$2", repo, phase).Scan(&digest, &raw)
	if err != nil {
		return p, serviceErr(ctx, err)
	}
	if !decodeCaller(raw, &p) || p.Repository != repo || p.ScheduleDigest != digest || p.Phase != phase || p.Validate() != nil {
		return p, store.ErrInvalidServiceStateV3
	}
	return p, nil
}

func saveServicePlan(ctx context.Context, tx pgx.Tx, p store.ServiceStateV3Plan) error {
	if err := p.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return errService
	}
	return serviceExec(ctx, tx, `INSERT INTO phebs.service_plan VALUES($1,$2,$3,$4) ON CONFLICT(repo,phase)
 DO UPDATE SET schedule=excluded.schedule,payload=excluded.payload`, p.Repository, p.Phase, p.ScheduleDigest, raw)
}

// Reconciliation may have a private prefix at the next summary revision.
// Activation prefixes already have committed summaries and can be superseded.
func retireServiceActivation(ctx context.Context, tx pgx.Tx, repo string) error {
	p, err := getServicePlan(ctx, tx, repo, reconcilePhase)
	if err == nil && p.State == "running" {
		if err := lockGenerationRepo(ctx, tx, repo); err != nil {
			return err
		}
		sched, err := scanSchedule(tx.QueryRow(ctx, currentSchedule+" FOR UPDATE", repo, store.ServiceStateV3ReconcileStage))
		if err != nil || sched.Digest != p.ScheduleDigest || sched.Failed == 0 || sched.Running != 0 {
			return store.ErrConflict
		}
		// A different catalog cannot repair this prefix. Discard only the
		// unpublished revision, under the same lock as pointer replacement.
		var committed uint64
		if err := tx.QueryRow(ctx, "SELECT coalesce(max(revision),0) FROM phebs.service_summary WHERE repo=$1 AND backend='v3'", repo).Scan(&committed); err != nil {
			return serviceErr(ctx, err)
		}
		if committed != p.SummaryControlRevision {
			return store.ErrConflict
		}
		if err := discardServiceRevisions(ctx, tx, "phebs.service_state", repo, committed); err != nil {
			return err
		}
		if err := serviceExec(ctx, tx, retireGeneration+"digest=$1", p.ScheduleDigest); err != nil {
			return err
		}
		if err := serviceExec(ctx, tx, "DELETE FROM phebs.service_plan WHERE repo=$1 AND phase='reconcile'", repo); err != nil {
			return err
		}
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	a, err := getServicePlan(ctx, tx, repo, activatePhase)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := lockGenerationRepo(ctx, tx, repo); err != nil {
		return err
	}
	if err := serviceExec(ctx, tx, retireGeneration+"digest=$1", a.ScheduleDigest); err != nil {
		return err
	}
	return serviceExec(ctx, tx, "DELETE FROM phebs.service_plan WHERE repo=$1 AND phase='activate'", repo)
}

func (s *Store) BeginServiceStateV3Reconcile(ctx context.Context, repo string) (store.ServiceStateV3Begin, error) {
	return s.beginServicePlan(ctx, repo, reconcilePhase, "", store.ServiceStateV3ReconcileStage)
}
func (s *Store) BeginServiceStateV3Activation(ctx context.Context, repo, search string) (store.ServiceStateV3Begin, error) {
	if !store.ValidCallerGenerationDigest(search) {
		return store.ServiceStateV3Begin{}, store.ErrInvalidServiceStateV3
	}
	return s.beginServicePlan(ctx, repo, activatePhase, search, store.ServiceStateV3ActivateStage)
}

func (s *Store) beginServicePlan(ctx context.Context, repo, phase, search, stage string) (store.ServiceStateV3Begin, error) {
	var out store.ServiceStateV3Begin
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		r, err := lockPublicationRepo(ctx, tx, repo)
		if err != nil || r.Deleting {
			return store.ErrConflict
		}
		c, err := servicePointer(ctx, tx, repo)
		if err != nil {
			return err
		}
		summary, err := serviceSummary(ctx, tx, repo, segmented, 0, "")
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		matches := summary.CatalogGeneration == c.RootDigest && summary.CatalogControlRevision == c.ControlRevision
		if phase == activatePhase && !matches {
			return store.ErrConflict
		}
		prior, err := getServicePlan(ctx, tx, repo, phase)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		same := prior.CatalogRoot == c.RootDigest && prior.CatalogControlRevision == c.ControlRevision && prior.SearchGeneration == search
		if matches && (phase == reconcilePhase || same && prior.State == "activated" && prior.SummaryDigest == summary.SummaryDigest) {
			out.Noop = true
			return nil
		}
		now := time.Now().UTC().Truncate(time.Second)
		root, err := serviceRoot(ctx, tx, repo, c.RootDigest)
		if err != nil {
			return err
		}
		plan := store.ServiceStateV3Plan{
			Schema: store.ServiceStatePlanSchema, Repository: repo, Phase: phase, SearchGeneration: search, State: "running",
			CatalogRoot: c.RootDigest, CatalogControlRevision: c.ControlRevision, CatalogServiceCount: root.Services,
			LiveServiceCount: summary.LiveServiceCount, CurrentCount: summary.CurrentCount, StaleCount: summary.StaleCount,
			UnavailableCount: summary.UnavailableCount, ConflictCount: summary.ConflictCount, TombstoneCount: summary.TombstoneCount,
			SummaryControlRevision: summary.ControlRevision, SummaryDigest: summary.SummaryDigest,
			ServiceMemberChunks: len(root.ServiceMembers), CreatedAt: now, UpdatedAt: now}
		if phase == reconcilePhase && summary.LiveServiceCount > 0 && (!same || prior.State != "running") {
			needed, err := serviceRemovalsNeeded(ctx, tx, root, summary)
			if err != nil {
				return err
			}
			if needed {
				plan.RemovalChunks = (summary.LiveServiceCount + store.MaxServiceStateV3ChunkRows - 1) / store.MaxServiceStateV3ChunkRows
			}
		}
		plan.TotalChunks = plan.ServiceMemberChunks + plan.RemovalChunks + 1
		if same && prior.State == "running" {
			if err := lockGenerationRepo(ctx, tx, repo); err != nil {
				return err
			}
			sched, err := scanSchedule(tx.QueryRow(ctx, currentSchedule+" FOR UPDATE", repo, stage))
			if err != nil || sched.Digest != prior.ScheduleDigest {
				return store.ErrGenerationStale
			}
			if sched.Status == store.GenerationScheduleActive && sched.Failed == 0 {
				out.Plan, out.Schedule = &prior, sched
				return nil
			}
			plan = prior
			plan.BaseChunk = prior.NextChunk
			plan.Repair++
		}
		for ; plan.Repair <= store.MaxGenerationAttempts; plan.Repair++ {
			plan.Digest = plan.Identity()
			spec := store.GenerationScheduleSpec{Repository: repo, Stage: stage, Generation: plan.Digest, ResourceClass: store.GenerationResourceCPU,
				TotalItems: int64(plan.TotalChunks - plan.BaseChunk), ChunkItems: 1, MaxAttempts: store.MaxGenerationAttempts, RepositoryTokens: 1}
			digest, err := store.GenerationScheduleDigest(spec)
			if err != nil {
				return err
			}
			schedule, err := enqueueScheduleTx(ctx, tx, spec, digest)
			if errors.Is(err, store.ErrGenerationStale) {
				continue
			}
			if err != nil {
				return err
			}
			plan.ScheduleDigest = digest
			if err := saveServicePlan(ctx, tx, plan); err != nil {
				return err
			}
			out.Plan, out.Schedule = &plan, schedule
			return nil
		}
		return store.ErrGenerationExhausted
	})
	if err != nil {
		return store.ServiceStateV3Begin{}, err
	}
	return out, nil
}

func (s *Store) ProcessServiceStateV3Chunk(ctx context.Context, claim store.GenerationChunk) (store.ServiceStateV3ChunkResult, error) {
	var result store.ServiceStateV3ChunkResult
	phase := reconcilePhase
	if claim.Stage == store.ServiceStateV3ActivateStage {
		phase = activatePhase
	} else if claim.Stage != store.ServiceStateV3ReconcileStage {
		return result, store.ErrGenerationLeaseLost
	}
	if !validClaim(claim) || claim.ResourceClass != store.GenerationResourceCPU || claim.Length != 1 {
		return result, store.ErrGenerationLeaseLost
	}
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		repo := claim.Repository
		r, err := lockPublicationRepo(ctx, tx, repo)
		if err != nil || r.Deleting {
			return store.ErrConflict
		}
		if err := lockGenerationRepo(ctx, tx, repo); err != nil {
			return err
		}
		var current bool
		var maxAttempts int
		var receipt string
		c, err := scanChunk(tx.QueryRow(ctx, lockedChunk, claim.ID, repo), &current, &maxAttempts, &receipt)
		if err != nil || c.LeaseToken != claim.LeaseToken || c.ClaimedBy != claim.ClaimedBy || c.Generation != claim.Generation ||
			c.ScheduleDigest != claim.ScheduleDigest || c.Offset != claim.Offset || c.Stage != claim.Stage || c.Attempt != claim.Attempt || !validClaim(*c) {
			return store.ErrGenerationLeaseLost
		}
		if !current {
			return store.ErrGenerationStale
		}
		p, err := getServicePlan(ctx, tx, repo, phase)
		if err != nil {
			return err
		}
		if p.ScheduleDigest != c.ScheduleDigest || p.Digest != c.Generation {
			return store.ErrGenerationStale
		}
		index := p.BaseChunk + int(c.Offset)
		if index < p.NextChunk {
			result.Settled = p.NextChunk == p.TotalChunks
			return nil
		}
		if index != p.NextChunk || p.State != "running" {
			return store.ErrConflict
		}
		ptr, err := servicePointer(ctx, tx, repo)
		if err != nil || ptr.RootDigest != p.CatalogRoot || ptr.ControlRevision != p.CatalogControlRevision {
			return store.ErrConflict
		}
		root, err := serviceRoot(ctx, tx, repo, p.CatalogRoot)
		if err != nil {
			return err
		}
		summary, err := serviceSummary(ctx, tx, repo, segmented, 0, "")
		if err != nil && (!errors.Is(err, store.ErrNotFound) || p.SummaryControlRevision != 0) {
			return err
		}
		if summary.ControlRevision != p.SummaryControlRevision || summary.SummaryDigest != p.SummaryDigest {
			return store.ErrConflict
		}
		if index == p.TotalChunks-1 {
			result.Settled = true
			return finishServicePlan(ctx, tx, p, root, summary)
		}
		result, err = projectServiceChunk(ctx, tx, p, root, summary)
		return err
	})
	if err != nil {
		return store.ServiceStateV3ChunkResult{}, err
	}
	// The final prefix is durable. A retry of this same lease also
	// reaches cleanup if a worker stopped between batches.
	if result.Settled {
		if err := s.cleanupServiceVersions(ctx, claim.Repository); err != nil {
			return store.ServiceStateV3ChunkResult{}, err
		}
	}
	return result, nil
}

func finishServicePlan(ctx context.Context, tx pgx.Tx, p store.ServiceStateV3Plan, root v3.Root, prior sc.RepositoryState) error {
	now := time.Now().UTC().Truncate(time.Second)
	next := prior
	p.NextChunk++
	p.UpdatedAt = now
	if p.Phase == activatePhase {
		// A receipt for the last member is insufficient if an accepted
		// service is still pending in the latest committed snapshot.
		var pending bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM (
 SELECT convert_from(payload,'UTF8')::json AS data FROM (`+priorStates+serviceOrder+`) v
 ) s WHERE NOT (data->>'Removed')::boolean AND data->>'Disposition'=$4
 AND data->>'Status' IS DISTINCT FROM $5)`, p.Repository, segmented, prior.ControlRevision, sc.DispositionAccepted, sc.StatusCurrent).Scan(&pending)
		if err != nil {
			return serviceErr(ctx, err)
		}
		if pending || prior.StaleCount != 0 {
			return store.ErrConflict
		}
		source, err := v3.SourceGenerationDigest(root)
		if err != nil {
			return err
		}
		p.State = "activated"
		next.ActiveCatalogGeneration, next.ActiveSourceGeneration, next.ActiveSearchGeneration = root.Digest, source, p.SearchGeneration
		if prior.ActiveCatalogGeneration == root.Digest && prior.ActiveSourceGeneration == source && prior.ActiveSearchGeneration == p.SearchGeneration {
			return saveServicePlan(ctx, tx, p)
		}
	} else {
		p.State = "reconciled"
		next.Schema = v3.RepositoryStateSchema
		next.Repository = p.Repository
		next.CatalogGeneration, next.CatalogControlRevision, next.CatalogServiceCount = root.Digest, p.CatalogControlRevision, root.Services
		next.LiveServiceCount, next.CurrentCount, next.StaleCount = p.LiveServiceCount, p.CurrentCount, p.StaleCount
		next.UnavailableCount, next.ConflictCount, next.TombstoneCount = p.UnavailableCount, p.ConflictCount, p.TombstoneCount
		if prior.ActiveCatalogGeneration == root.Digest {
			next.ActiveCatalogGeneration, next.ActiveSourceGeneration, next.ActiveSearchGeneration = "", "", ""
		}
	}
	next.ControlRevision++
	next.UpdatedAt = now
	if err := v3.SetRepositoryStateDigest(&next); err != nil {
		return err
	}
	if err := v3.ValidateRepositoryState(next, true); err != nil {
		return err
	}
	p.SummaryDigest, p.SummaryControlRevision = next.SummaryDigest, next.ControlRevision
	if err := putSummary(ctx, tx, segmented, next); err != nil {
		return err
	}
	return saveServicePlan(ctx, tx, p)
}

func replayServiceSchedule(ctx context.Context, tx pgx.Tx, spec store.GenerationScheduleSpec, digest, phase string) (*store.GenerationSchedule, error) {
	// A single statement observes the plan and current pointer together.
	g, err := scanSchedule(tx.QueryRow(ctx, currentSchedule+` AND digest IN
        (SELECT schedule FROM phebs.service_plan WHERE repo=$1 AND phase=$3)`, spec.Repository, spec.Stage, phase))
	if errors.Is(err, store.ErrNotFound) {
		var known bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM phebs.service_plan WHERE repo=$1 AND phase=$2)
            OR EXISTS(SELECT FROM phebs.generation_schedule WHERE digest=$3)`, spec.Repository, phase, digest).Scan(&known); err != nil {
			return nil, errService
		}
		if !known {
			return nil, store.ErrGenerationUnsupportedStage
		}
		return nil, store.ErrGenerationStale
	}
	if err != nil {
		return nil, err
	}
	if g.Digest != digest || g.Status != store.GenerationScheduleActive || g.Failed != 0 {
		return nil, store.ErrGenerationStale
	}
	return g, nil
}
