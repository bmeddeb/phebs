package store

import (
	"context"
	"encoding/json"
	"time"

	sc "github.com/bmeddeb/phebs/internal/servicecatalog"
	v3 "github.com/bmeddeb/phebs/internal/servicecatalogv3"
	"github.com/surrealdb/surrealdb.go/pkg/models"
)

type OfflineServices struct {
	Authorities func([]OfflineAuthority) error
	Objects     func([]OfflineObject) error
	Candidates  func([]OfflineCandidate) error
	Summaries   func([]OfflineSummary) error
	States      func([]OfflineState) error
	References  func([]ServiceCatalogV3RelationshipReference) error
	Selectors   func([]ServiceRuntimeSelector) error
}
type OfflineAuthority struct {
	Repo, Backend, Logical string
	Authority              sc.Authority
	Override               *sc.OperatorOverride
}
type OfflineObject struct {
	Digest        string
	Payload       []byte
	Recorded      time.Time
	Repo, Backend string
	Root          *v3.Root
}
type OfflineCandidate struct {
	Repo, Backend, Root string
	Revision            uint64
	Published           time.Time
}
type OfflineSummary struct {
	Backend string
	Summary sc.RepositoryState
}
type OfflineState struct {
	Backend string
	State   sc.ServiceState
}

func offlineAuthority(repo, backend, logical, kind, id, version, override, ov string) OfflineAuthority {
	a := OfflineAuthority{Repo: repo, Backend: backend, Logical: logical, Authority: sc.Authority{Kind: kind, ID: id, Version: version}}
	if override != "" || ov != "" {
		a.Override = &sc.OperatorOverride{ID: override, Version: ov}
	}
	return a
}

// VisitOfflineServices runs after the native restore repair on a private
// clone. Sparse preimages and partial V3 prefixes are no longer current.
func (s *Surreal) VisitOfflineServices(ctx context.Context, w OfflineServices) error {
	if err := offlinePages(ctx, s, "service_catalog_authority_version", func(r serviceCatalogAuthorityVersionRec) *models.RecordID { return r.RecID }, func(r serviceCatalogAuthorityVersionRec, id string) (OfflineAuthority, error) {
		a := offlineAuthority(r.Repository, ServiceRuntimeV2, r.CatalogDigest, r.AuthorityKind, r.AuthorityID, r.AuthorityVersion, r.OverrideID, r.OverrideVersion)
		if serviceCatalogAuthorityVersionID(sc.Publication{Repository: a.Repo, Authority: a.Authority, Override: a.Override}).ID != id {
			return a, errOfflineRow
		}
		return a, nil
	}, w.Authorities); err != nil {
		return err
	}
	if err := offlinePages(ctx, s, "service_catalog_v3_authority_version", func(r serviceCatalogV3AuthorityVersionRec) *models.RecordID { return r.RecID }, func(r serviceCatalogV3AuthorityVersionRec, id string) (OfflineAuthority, error) {
		a := offlineAuthority(r.Repository, ServiceRuntimeV3, r.LogicalDigest, r.AuthorityKind, r.AuthorityID, r.AuthorityVersion, r.OverrideID, r.OverrideVersion)
		var root v3.Root
		root.Binding.Repository, root.Binding.Authority, root.Binding.Override = a.Repo, a.Authority, a.Override
		if serviceCatalogV3AuthorityVersionID(root).ID != id {
			return a, errOfflineRow
		}
		return a, nil
	}, w.Authorities); err != nil {
		return err
	}
	if err := offlinePages(ctx, s, "service_catalog_generation", func(r serviceCatalogGenerationRec) *models.RecordID { return r.RecID }, func(r serviceCatalogGenerationRec, id string) (OfflineObject, error) {
		p, err := s.GetServiceCatalogGeneration(ctx, r.Repository, r.GenerationDigest)
		if err != nil || p == nil || serviceCatalogGenerationID(r.GenerationDigest).ID != id {
			return OfflineObject{}, errOfflineRow
		}
		payload, err := json.Marshal(p)
		return OfflineObject{Digest: r.GenerationDigest, Payload: payload, Recorded: r.RecordedAt, Repo: r.Repository, Backend: ServiceRuntimeV2}, err
	}, w.Objects); err != nil {
		return err
	}
	if err := offlinePages(ctx, s, "service_catalog_v3_member", func(r serviceCatalogV3MemberRec) *models.RecordID { return r.RecID }, func(r serviceCatalogV3MemberRec, id string) (OfflineObject, error) {
		if !validSHA256Digest(r.MemberDigest) || serviceCatalogV3MemberID(r.MemberDigest).ID != id || r.ContentBytes != len(r.Content) {
			return OfflineObject{}, errOfflineRow
		}
		return OfflineObject{Digest: r.MemberDigest, Payload: []byte(r.Content)}, nil
	}, w.Objects); err != nil {
		return err
	}
	if err := offlinePages(ctx, s, "service_catalog_v3_root", func(r serviceCatalogV3RootRec) *models.RecordID { return r.RecID }, func(r serviceCatalogV3RootRec, id string) (OfflineObject, error) {
		root, err := v3.DecodeRoot([]byte(r.RootJSON))
		if err != nil || root.Digest != r.RootDigest || root.Binding.Repository != r.Repository || serviceCatalogV3RootID(root.Digest).ID != id {
			return OfflineObject{}, errOfflineRow
		}
		return OfflineObject{Digest: r.RootDigest, Payload: []byte(r.RootJSON), Recorded: r.RecordedAt, Repo: r.Repository, Backend: ServiceRuntimeV3, Root: &root}, nil
	}, w.Objects); err != nil {
		return err
	}
	if err := offlinePages(ctx, s, "service_catalog_current", func(r serviceCatalogCurrentRec) *models.RecordID { return r.RecID }, func(r serviceCatalogCurrentRec, id string) (OfflineCandidate, error) {
		if r.Repository != id {
			return OfflineCandidate{}, errOfflineRow
		}
		return OfflineCandidate{id, ServiceRuntimeV2, r.GenerationDigest, r.ControlRevision, r.PublishedAt}, nil
	}, w.Candidates); err != nil {
		return err
	}
	if err := offlinePages(ctx, s, "service_catalog_v3_candidate", func(r serviceCatalogV3CandidateRec) *models.RecordID { return r.RecID }, func(r serviceCatalogV3CandidateRec, id string) (OfflineCandidate, error) {
		if r.Repository != id {
			return OfflineCandidate{}, errOfflineRow
		}
		return OfflineCandidate{id, ServiceRuntimeV3, r.RootDigest, r.ControlRevision, r.PublishedAt}, nil
	}, w.Candidates); err != nil {
		return err
	}
	for _, b := range []string{ServiceRuntimeV2, ServiceRuntimeV3} {
		prefix := "service_state_"
		if b == ServiceRuntimeV3 {
			prefix += "v3_"
		}
		if err := offlinePages(ctx, s, prefix+"repository", func(r serviceRepositoryStateRec) *models.RecordID { return r.RecID }, func(r serviceRepositoryStateRec, id string) (OfflineSummary, error) {
			v := repositoryStateFromRec(r)
			validate := sc.ValidateRepositoryState
			if b == ServiceRuntimeV3 {
				validate = v3.ValidateRepositoryState
			}
			if id != r.Repository || validate(v, true) != nil {
				return OfflineSummary{}, errOfflineRow
			}
			return OfflineSummary{b, v}, nil
		}, w.Summaries); err != nil {
			return err
		}
		if err := offlinePages(ctx, s, prefix+"current", func(r serviceStateRec) *models.RecordID { return r.RecID }, func(r serviceStateRec, id string) (OfflineState, error) {
			decode, key := serviceStateFromRec, serviceStateID
			if b == ServiceRuntimeV3 {
				decode, key = serviceStateV3FromRec, serviceStateV3ID
			}
			state, err := decode(r)
			if err != nil || key(r.Repository, r.ServiceKey).ID != id {
				return OfflineState{}, errOfflineRow
			}
			return OfflineState{b, *state}, nil
		}, w.States); err != nil {
			return err
		}
	}
	if err := offlinePages(ctx, s, "service_catalog_v3_relationship_reference", func(r serviceCatalogV3RelationshipReferenceRec) *models.RecordID { return r.RecID }, func(r serviceCatalogV3RelationshipReferenceRec, id string) (ServiceCatalogV3RelationshipReference, error) {
		ref := ServiceCatalogV3RelationshipReference{r.Repository, r.RelationshipGenerationDigest, r.RelationshipRootDigest, r.CatalogRootDigest, r.CatalogControlRevision, r.StateControlRevision, r.StateSummaryDigest}
		if ref.Validate() != nil || serviceCatalogV3RelationshipReferenceID(ref.RelationshipGenerationDigest).ID != id {
			return ref, errOfflineRow
		}
		return ref, nil
	}, w.References); err != nil {
		return err
	}
	return offlinePages(ctx, s, "service_runtime_selector", func(r serviceRuntimeSelectorRec) *models.RecordID { return r.RecID }, func(r serviceRuntimeSelectorRec, _ string) (ServiceRuntimeSelector, error) {
		return serviceRuntimeSelectorFromRec(r)
	}, w.Selectors)
}
