package postgres

import (
	"context"
	"encoding/json"

	v3 "github.com/bmeddeb/phebs/internal/servicecatalogv3"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

func serviceWriters(ctx context.Context, tx pgx.Tx, t map[string]*transferTable) store.OfflineServices {
	return store.OfflineServices{
		Authorities: transferWriter(ctx, tx, t["service_authority"], func(a store.OfflineAuthority) ([]any, error) {
			id, err := authorityID(a.Repo, a.Backend, a.Authority, a.Override)
			return []any{id, a.Logical}, err
		}),
		Objects: func(objects []store.OfflineObject) error {
			for _, v := range objects {
				if v.Backend == "" && callerDigest(v.Payload) != v.Digest {
					return errService
				}
				if err := t["service_object"].copyPage(ctx, tx, [][]any{{v.Digest, v.Payload}}); err != nil {
					return err
				}
				if v.Backend == "" {
					continue
				}
				var authority any
				logical := 0
				if root := v.Root; root != nil {
					a, err := authorityID(v.Repo, segmented, root.Binding.Authority, root.Binding.Override)
					if err != nil {
						return errService
					}
					authority = a
					logical = root.LogicalBytes
				}
				if err := t["catalog_history"].copyPage(ctx, tx, [][]any{{v.Digest, v.Repo, v.Backend, v.Recorded, authority, false, logical}}); err != nil {
					return err
				}
				if root := v.Root; root != nil {
					for _, members := range [][]v3.MemberDescriptor{root.ServiceMembers, root.PlacementMembers} {
						for len(members) > 0 {
							n := min(archiveRows, len(members))
							edges := make([][]any, n)
							for i, m := range members[:n] {
								edges[i] = []any{v.Digest, m.Digest}
							}
							if err := t["catalog_edge"].copyPage(ctx, tx, edges); err != nil {
								return err
							}
							members = members[n:]
						}
					}
				}
			}
			return nil
		},
		Candidates: transferWriter(ctx, tx, t["service_candidate"], func(c store.OfflineCandidate) ([]any, error) {
			return []any{c.Repo, c.Backend, c.Root, int64(c.Revision), c.Published}, nil
		}),
		Summaries: transferWriter(ctx, tx, t["service_summary"], func(s store.OfflineSummary) ([]any, error) {
			v := s.Summary
			raw, err := json.Marshal(v)
			return []any{v.Repository, s.Backend, int64(v.ControlRevision), v.SummaryDigest, raw}, err
		}),
		States: func(states []store.OfflineState) error {
			// Every source row belongs to the single restored snapshot for this
			// backend. Its own control revision stays in the payload.
			repos := make([]string, len(states))
			for i, s := range states {
				repos[i] = s.State.Repository
			}
			rows, err := tx.Query(ctx, "SELECT repo,revision FROM phebs.service_summary WHERE backend=$1 AND repo=ANY($2)", states[0].Backend, repos)
			if err != nil {
				return errService
			}
			defer rows.Close()
			revisions := make(map[string]int64)
			for rows.Next() {
				var repo string
				var rev int64
				if rows.Scan(&repo, &rev) != nil {
					return errService
				}
				revisions[repo] = rev
			}
			if rows.Err() != nil {
				return errService
			}
			return transferWriter(ctx, tx, t["service_state"], func(s store.OfflineState) ([]any, error) {
				v := s.State
				raw, err := json.Marshal(v)
				return []any{v.Repository, s.Backend, v.ServiceKey, revisions[v.Repository], raw}, err
			})(states)
		},
		References: transferWriter(ctx, tx, t["service_reference"], func(r store.ServiceCatalogV3RelationshipReference) ([]any, error) {
			raw, err := json.Marshal(r)
			return []any{r.RelationshipGenerationDigest, r.Repository, r.CatalogRootDigest, raw}, err
		}),
		Selectors: transferWriter(ctx, tx, t["service_selector"], func(s store.ServiceRuntimeSelector) ([]any, error) {
			raw, err := json.Marshal(s)
			return []any{s.Repository, s.Backend, int64(s.StateControlRevision), raw}, err
		}),
	}
}
