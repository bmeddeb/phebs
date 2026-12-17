package postgres

import (
	"context"
	"encoding/json"
	"time"

	sc "github.com/bmeddeb/phebs/internal/servicecatalog"
	v3 "github.com/bmeddeb/phebs/internal/servicecatalogv3"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

func memberProjections(ctx context.Context, tx pgx.Tx, root v3.Root, d v3.MemberDescriptor) ([]sc.ServiceProjection, error) {
	raw, err := serviceObject(ctx, tx, d.Digest)
	if err != nil {
		return nil, err
	}
	return v3.ProjectServiceMember(root, d, raw)
}

const priorStates = `SELECT DISTINCT ON(service_key) service_key,payload FROM phebs.service_state
 WHERE repo=$1 AND backend=$2 AND revision<=$3 `

func txServiceRows(ctx context.Context, tx pgx.Tx, repo, backend string, query string, args ...any) ([]sc.ServiceState, error) {
	rows, err := tx.Query(ctx, query, append([]any{repo, backend}, args...)...)
	if err != nil {
		return nil, serviceErr(ctx, err)
	}
	out, err := pgx.CollectRows(rows, scanService(repo, backend))
	if err != nil {
		return nil, store.ErrInvalidServiceStateV3
	}
	return out, nil
}

// Prove coverage of the prior live keys while holding the repository lock.
// Explicit removals are handled by the member itself. Only missing keys
// require a separate pass. Repairs keep the original chunk layout.
func serviceRemovalsNeeded(ctx context.Context, tx pgx.Tx, root v3.Root, summary sc.RepositoryState) (bool, error) {
	if root.Services < summary.LiveServiceCount {
		return true, nil
	}
	keys := make([]string, 0, root.Services)
	for _, d := range root.ServiceMembers {
		rows, err := memberProjections(ctx, tx, root, d)
		if err != nil {
			return false, err
		}
		for _, row := range rows {
			keys = append(keys, row.Service.Key)
		}
	}
	var live, covered int
	err := tx.QueryRow(ctx, `SELECT count(*),count(k.key) FROM (`+priorStates+serviceOrder+`) s
 LEFT JOIN unnest($4::text[]) k(key) ON k.key=s.service_key
 WHERE NOT (convert_from(payload,'UTF8')::json->>'Removed')::boolean`, summary.Repository, segmented, summary.ControlRevision, keys).Scan(&live, &covered)
	if err != nil {
		return false, serviceErr(ctx, err)
	}
	if live != summary.LiveServiceCount {
		return false, store.ErrConflict
	}
	return live != covered, nil
}

// A removal page walks only the prior live set, never its own new rows.
// Check exact keys within the relevant members, including explicit rejections.
func removalPage(ctx context.Context, tx pgx.Tx, p store.ServiceStateV3Plan, root v3.Root) ([]sc.ServiceState, map[string]bool, error) {
	prior, err := txServiceRows(ctx, tx, p.Repository, segmented, "SELECT service_key,payload FROM ("+priorStates+"AND service_key>$4"+serviceOrder+`) AS old
 WHERE NOT (convert_from(payload,'UTF8')::json->>'Removed')::boolean ORDER BY service_key LIMIT $5`, p.SummaryControlRevision, p.RemovalCursor, store.MaxServiceStateV3ChunkRows)
	if err != nil {
		return nil, nil, err
	}
	present := make(map[string]bool)
	seen := make(map[string]bool)
	for _, row := range prior {
		d, ok := v3.ServiceMemberDescriptor(root, row.ServiceKey)
		if !ok || seen[d.Digest] {
			continue
		}
		seen[d.Digest] = true
		projections, err := memberProjections(ctx, tx, root, d)
		if err != nil {
			return nil, nil, err
		}
		for _, projection := range projections {
			present[projection.Service.Key] = true
		}
	}
	return prior, present, nil
}

func projectServiceChunk(ctx context.Context, tx pgx.Tx, p store.ServiceStateV3Plan, root v3.Root, summary sc.RepositoryState) (store.ServiceStateV3ChunkResult, error) {
	var result store.ServiceStateV3ChunkResult
	var delta []store.ServiceStateV3Delta
	cursor := p.RemovalCursor
	var priorRoot *v3.Root
	if p.Phase == reconcilePhase && summary.CatalogGeneration != "" {
		r, err := serviceRoot(ctx, tx, p.Repository, summary.CatalogGeneration)
		if err != nil {
			return result, err
		}
		priorRoot = &r
	}
	now := time.Now().UTC().Truncate(time.Second)
	project := func(old sc.ServiceState, projection *sc.ServiceProjection) error {
		next, changed, err := p.Project(old, projection, priorRoot, now)
		if err != nil {
			return err
		}
		if changed {
			delta = append(delta, store.ServiceStateV3Delta{Prior: old, Next: next})
		}
		return nil
	}
	if p.NextChunk < p.ServiceMemberChunks {
		if p.NextChunk >= len(root.ServiceMembers) {
			return result, store.ErrInvalidServiceStateV3
		}
		projections, err := memberProjections(ctx, tx, root, root.ServiceMembers[p.NextChunk])
		if err != nil {
			return result, err
		}
		keys := make([]string, len(projections))
		for i, v := range projections {
			keys[i] = v.Service.Key
		}
		prior, err := txServiceRows(ctx, tx, p.Repository, segmented, priorStates+"AND service_key=ANY($4)"+serviceOrder, p.SummaryControlRevision, keys)
		if err != nil {
			return result, err
		}
		byKey := make(map[string]sc.ServiceState, len(prior))
		for _, row := range prior {
			byKey[row.ServiceKey] = row
		}
		for i, v := range projections {
			if err := project(byKey[v.Service.Key], &projections[i]); err != nil {
				return result, err
			}
		}
		result.Read = len(projections)
	} else {
		prior, present, err := removalPage(ctx, tx, p, root)
		if err != nil {
			return result, err
		}
		for _, old := range prior {
			cursor = old.ServiceKey
			if !present[cursor] {
				if err := project(old, nil); err != nil {
					return result, err
				}
			}
		}
		result.Read = len(prior)
	}
	var activation *sc.RepositoryState
	if p.Phase == activatePhase {
		activation = &summary
	}
	prefixes, err := p.Prefixes(ctx, delta, result.Read, cursor, activation)
	if err != nil {
		return result, err
	}
	for _, prefix := range prefixes {
		revision := p.SummaryControlRevision + 1
		if prefix.Summary != nil {
			revision = prefix.Summary.ControlRevision
			if err := putSummary(ctx, tx, segmented, *prefix.Summary); err != nil {
				return result, err
			}
		}
		if err := insertServiceRows(ctx, tx, p.Repository, segmented, revision, prefix.Rows); err != nil {
			return result, err
		}
		result.Applied += len(prefix.Rows)
	}
	return result, saveServicePlan(ctx, tx, prefixes[len(prefixes)-1].Plan)
}

func insertServiceRows(ctx context.Context, tx pgx.Tx, repo, backend string, revision uint64, rows []sc.ServiceState) error {
	if len(rows) == 0 {
		return nil
	}
	if len(rows) > store.MaxServiceStateV3ChunkRows {
		return store.ErrInvalidServiceStateV3
	}
	keys := make([]string, len(rows))
	raw := make([][]byte, len(rows))
	for i, row := range rows {
		keys[i] = row.ServiceKey
		payload, err := json.Marshal(row)
		if err != nil {
			return errService
		}
		raw[i] = payload
	}
	return serviceExec(ctx, tx, `INSERT INTO phebs.service_state(repo,backend,revision,service_key,payload)
 SELECT $1,$2,$3,k,v FROM unnest($4::text[],$5::bytea[]) AS delta(k,v)`, repo, backend, revision, keys, raw)
}
