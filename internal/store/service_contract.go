package store

import (
	"context"
	"time"

	"github.com/bmeddeb/phebs/internal/servicecatalog"
	"github.com/bmeddeb/phebs/internal/servicecatalogv3"
)

// The two adapters use the same identity, projection and prefix rules.
const (
	ServiceStatePlanSchema = serviceStateV3PlanSchema
	ServiceStateScanLimit  = maxServiceStateScanPage
)

func (p ServiceStateV3Plan) Identity() string {
	return serviceStateV3PlanDigest(p.Repository, p.Phase, p.CatalogRoot, p.CatalogControlRevision, p.SearchGeneration, p.Repair)
}
func (p ServiceStateV3Plan) Validate() error     { return validateServiceStateV3Plan(p) }
func (s ServiceRuntimeSelector) Validate() error { return validateServiceRuntimeSelector(s) }
func (s *ServiceRuntimeSelector) Seal() error {
	s.Digest = serviceRuntimeSelectorDigest(*s)
	return s.Validate()
}
func (r ServiceCatalogV3RelationshipReference) Validate() error {
	return validateServiceCatalogV3RelationshipReference(r)
}

// ServiceStateV3Delta carries changed rows only. Prior is the exact version
// observed under the repository lock. An empty prior key means a new row.
type ServiceStateV3Delta struct {
	Prior, Next servicecatalog.ServiceState
}

func (p ServiceStateV3Plan) Project(prior servicecatalog.ServiceState, projection *servicecatalog.ServiceProjection, priorRoot *servicecatalogv3.Root, now time.Time) (servicecatalog.ServiceState, bool, error) {
	exists := prior.ServiceKey != ""
	if p.Phase == serviceStateV3Activate {
		if !exists || projection == nil || servicecatalogv3.IsLegacyServiceState(prior) || verifyServiceStateV3Projection(prior, *projection) != nil {
			return prior, false, ErrInvalidServiceStateV3
		}
		if projection.Removed || projection.Service.Disposition != servicecatalog.DispositionAccepted || prior.Status == servicecatalog.StatusCurrent && prior.ActiveDesiredGeneration == prior.DesiredGeneration && prior.ActiveSourceGeneration == prior.DesiredSourceGeneration && prior.ActiveCatalogGeneration == prior.DesiredCatalogGeneration {
			return prior, false, nil
		}
		next := prior
		next.ActiveDesiredGeneration = prior.DesiredGeneration
		next.ActiveSourceGeneration = prior.DesiredSourceGeneration
		next.ActiveCatalogGeneration = prior.DesiredCatalogGeneration
		next.ActiveSearchGeneration = ""
		next.Status = servicecatalog.StatusCurrent
		next.ControlRevision++
		next.ChangedAt = now
		err := servicecatalogv3.SetServiceStateDigest(&next)
		return next, true, err
	}
	var next servicecatalog.ServiceState
	var err error
	if projection == nil {
		next, err = implicitRemovedServiceStateV3(prior, now)
	} else {
		var changed bool
		next, changed, err = projectServiceStateV3(*projection, prior, exists, now)
		if !changed || err != nil {
			return next, changed, err
		}
	}
	if err == nil && prior.ActiveDesiredGeneration != "" && prior.ActiveDesiredGeneration == prior.DesiredGeneration && next.ActiveDesiredGeneration == prior.ActiveDesiredGeneration && next.ActiveDesiredGeneration != next.DesiredGeneration {
		if priorRoot == nil {
			return next, false, ErrConflict
		}
		next.ActiveCatalogGeneration = priorRoot.Digest
		next.ActiveSourceGeneration, err = servicecatalogv3.SourceGenerationDigest(*priorRoot)
		if err == nil {
			err = servicecatalogv3.SetServiceStateDigest(&next)
		}
	}
	return next, true, err
}

type ServiceStateV3Prefix struct {
	Plan    ServiceStateV3Plan
	Summary *servicecatalog.RepositoryState
	Rows    []servicecatalog.ServiceState
}

func (p ServiceStateV3Plan) Prefixes(ctx context.Context, delta []ServiceStateV3Delta, read int, cursor string, summary *servicecatalog.RepositoryState) ([]ServiceStateV3Prefix, error) {
	changes := make([]serviceStateV3Change, len(delta))
	for i, d := range delta {
		changes[i] = serviceStateV3Change{prior: d.Prior, existed: d.Prior.ServiceKey != "", update: serviceStateUpdate{State: d.Next}}
	}
	writes, n, err := serviceStateV3ChunkWrites(ctx, p, changes, read, cursor, summary, nil, false)
	if err != nil {
		return nil, err
	}
	out := make([]ServiceStateV3Prefix, n)
	for i := range out {
		out[i].Plan = writes[i].plan
		out[i].Summary = writes[i].summary
		for _, u := range writes[i].updates {
			out[i].Rows = append(out[i].Rows, u.State)
		}
	}
	return out, nil
}

func (t ServiceRuntimeTarget) Validate(backend string) error {
	return validateServiceRuntimeTarget(backend, t)
}

func (f ServiceStateFilter) Validate() error { return validateServiceStateFilter(f) }
func ServiceEntry(state servicecatalog.ServiceState, v servicecatalog.VerifiedPublication) (ServiceStateEntry, error) {
	projection, err := verifyServiceStateProjection(state, v)
	return ServiceStateEntry{State: state, Projection: projection}, err
}

func ReconcileServiceRows(p servicecatalog.Publication, projections []servicecatalog.ServiceProjection, existing map[string]servicecatalog.ServiceState, prior *servicecatalog.RepositoryState, now time.Time) ([]servicecatalog.ServiceState, servicecatalog.RepositoryState, error) {
	updates, states, tombstones, err := planServiceStateTransition(p, projections, existing, prior, now)
	if err != nil {
		return nil, servicecatalog.RepositoryState{}, err
	}
	rows := make([]servicecatalog.ServiceState, len(updates))
	for i, u := range updates {
		rows[i] = u.State
	}
	summary, err := buildServiceStateSummary(p, projections, states, tombstones, prior, now)
	return rows, summary, err
}
