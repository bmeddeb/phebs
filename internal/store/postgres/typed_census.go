package postgres

import (
	"context"
	"encoding/json"

	"github.com/bmeddeb/phebs/internal/readaccounting"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/typedindex"
	"github.com/jackc/pgx/v5"
)

var _ store.TypedExecutionStore = (*Store)(nil)

func attemptControl(repo, root, id string, body []byte, held bool) store.TypedIndexControl {
	row := store.TypedIndexControl{ID: id, StoredKey: id, Root: root, Repository: repo, Body: string(body)}
	if held {
		row.GrowthKey = "typed-index"
	}
	return row
}

// Page both request key spaces by their digest indexes before merging.
// Each side contributes at most one page plus the continuation sentinel.
const requestPage = `(SELECT repo,root,root AS id,source_epoch,body,true AS parent FROM phebs.typed_index_request
 WHERE root>$1 ORDER BY root LIMIT $2)
 UNION ALL
 (SELECT p.repo,p.root,p.successor,r.source_epoch,p.body,false FROM phebs.typed_index_plan p
 JOIN phebs.typed_index_request r USING(repo,root) WHERE p.successor>$1 ORDER BY p.successor LIMIT $2)
 ORDER BY id LIMIT $2`

func (s *Store) ScanTypedIndexControls(ctx context.Context, kind store.TypedIndexControlKind, after string, limit int) (store.TypedIndexControlPage, error) {
	var empty store.TypedIndexControlPage
	if limit < 1 || limit > store.MaxTypedIndexLifecycleRows || len(after) > 512 {
		return empty, typedindex.Invalid
	}
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return empty, err
	}
	var query string
	switch kind {
	case store.TypedIndexRequests:
		query = requestPage
	case store.TypedIndexAttempts:
		query = `SELECT repo,root,id,body,held FROM phebs.typed_index_attempt WHERE id>$1 ORDER BY id LIMIT $2`
	case store.TypedIndexPlans:
		query = `SELECT repo,root,digest,successor FROM phebs.typed_index_plan WHERE root>$1 ORDER BY root LIMIT $2`
	case store.TypedIndexIntents:
		query = `SELECT repo,body FROM phebs.typed_index_intent WHERE repo>$1 ORDER BY repo LIMIT $2`
	case store.TypedIndexStates:
		query = `SELECT repo,attempt FROM phebs.typed_index_state WHERE repo>$1 ORDER BY repo LIMIT $2`
	case store.TypedIndexCurrents:
		query = `SELECT repo,body FROM phebs.typed_index_current WHERE repo>$1 ORDER BY repo LIMIT $2`
	default:
		return empty, typedindex.Invalid
	}
	rows, err := readRows(ctx, s, errRepository, query, func(row pgx.CollectableRow) (store.TypedIndexControl, error) {
		var repo, id string
		var r store.TypedPlanRecord
		var flag bool
		var raw []byte
		var err error
		switch kind {
		case store.TypedIndexRequests:
			err = row.Scan(&repo, &r.Root, &id, &r.Epoch, &raw, &flag)
			if flag {
				r.Body = raw
			} else {
				r.Execution, r.Successor = raw, id
			}
			return r.RequestControl(repo, flag), err
		case store.TypedIndexPlans:
			err = row.Scan(&repo, &r.Root, &r.Plan, &r.Successor)
			return r.PlanControl(repo), err
		case store.TypedIndexAttempts:
			err = row.Scan(&repo, &r.Root, &id, &raw, &flag)
			return attemptControl(repo, r.Root, id, raw, flag), err
		case store.TypedIndexStates:
			err = row.Scan(&repo, &id)
			raw, _ = json.Marshal(id)
		default:
			err = row.Scan(&repo, &raw)
		}
		return store.TypedIndexControl{ID: repo, Repository: repo, Body: string(raw)}, err
	}, after, limit+1)
	if err != nil {
		return empty, err
	}
	return store.ValidateTypedControlPage(ctx, kind, "", after, limit, rows)
}

func (s *Store) InspectTypedIndexControlRelations(ctx context.Context, kind store.TypedIndexControlKind, key string) error {
	// Delegated readers account for their own queries.
	charge := func() error { return readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1) }
	switch kind {
	case store.TypedIndexAttempts:
		_, err := s.InspectTypedIndexAttempt(ctx, key)
		return err
	case store.TypedIndexCurrents:
		return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
			_, pointer, err := lockedCurrent(ctx, tx, key, "")
			if err == nil && pointer.Epoch == 0 {
				return store.ErrNotFound
			}
			return err
		})
	case store.TypedIndexStates:
		if err := charge(); err != nil {
			return err
		}
		ids, err := readRows(ctx, s, errRepository, `SELECT attempt FROM phebs.typed_index_state WHERE repo=$1`, pgx.RowTo[string], key)
		if err != nil {
			return err
		}
		if len(ids) != 1 {
			return store.ErrNotFound
		}
		_, err = s.InspectTypedIndexAttempt(ctx, ids[0])
		return err
	case store.TypedIndexIntents:
		intent, err := s.ReadTypedIndexIntent(ctx, key)
		if err != nil || intent.Desired == "" {
			return err
		}
		if err := charge(); err != nil {
			return err
		}
		roots, err := readRows(ctx, s, errRepository, typedRootSQL, pgx.RowToStructByPos[store.TypedPlanRecord], key, intent.Desired)
		if err != nil {
			return err
		}
		if len(roots) != 1 {
			return typedindex.Invalid
		}
		return roots[0].Validate(ctx, key, intent.Desired)
	case store.TypedIndexPlans, store.TypedIndexRequests:
		type record struct {
			repo string
			plan store.TypedPlanRecord
		}
		if err := charge(); err != nil {
			return err
		}
		rows, err := readRows(ctx, s, errRepository, `SELECT r.repo,`+typedPlanFields+` FROM phebs.typed_index_request r LEFT JOIN phebs.typed_index_plan p USING(repo,root)
 WHERE r.root IN ($1,(SELECT root FROM phebs.typed_index_plan WHERE successor=$1))`, func(row pgx.CollectableRow) (record, error) {
			var x record
			r := &x.plan
			err := row.Scan(&x.repo, &r.Root, &r.Epoch, &r.Body, &r.Plan, &r.Successor, &r.Execution)
			return x, err
		}, key)
		if err != nil {
			return err
		}
		if len(rows) != 1 {
			return store.ErrNotFound
		}
		x := rows[0]
		if kind == store.TypedIndexPlans && (x.plan.Root != key || x.plan.Execution == nil) {
			return typedindex.Invalid
		}
		return x.plan.Validate(ctx, x.repo, key)
	default:
		return typedindex.Invalid
	}
}

func (s *Store) InspectTypedIndexRetainedLimits(ctx context.Context, repo, root string) error {
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return err
	}
	rows, err := readRows(ctx, s, errRepository, `SELECT EXISTS(SELECT 1 FROM phebs.typed_index_request WHERE repo=$1 OFFSET $3)
 OR EXISTS(SELECT 1 FROM phebs.typed_index_attempt WHERE repo=$1 AND root=$2 OFFSET $4)`, pgx.RowTo[bool], repo, root, store.MaxTypedIndexRootsPerRepository, store.MaxTypedIndexAttemptsPerRoot)
	if err != nil {
		return err
	}
	if rows[0] {
		return typedindex.Capacity
	}
	return nil
}

// No PostgreSQL root can enter collection yet. Report protection for
// startup inspection without issuing a retirement capability.
func (s *Store) InspectTypedIndexRetirement(ctx context.Context, root string) (store.TypedIndexRetirement, error) {
	var empty store.TypedIndexRetirement
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return empty, err
	}
	type selection struct {
		Repo, Successor  string
		Intent           []byte
		Current, Running bool
	}
	rows, err := readRows(ctx, s, errRepository, `SELECT r.repo,coalesce(p.successor,''),i.body,coalesce(c.root=r.root,false),
 EXISTS(SELECT 1 FROM phebs.generation_schedule g WHERE g.repository=r.repo AND g.stage=$2 AND g.generation=r.root AND g.running>0)
 FROM phebs.typed_index_request r LEFT JOIN phebs.typed_index_plan p USING(repo,root)
 LEFT JOIN phebs.typed_index_intent i ON i.repo=r.repo LEFT JOIN phebs.typed_index_current c ON c.repo=r.repo
 WHERE r.root=$1`, pgx.RowToStructByPos[selection], root, store.TypedIndexScheduleStage)
	if err != nil {
		return empty, err
	}
	if len(rows) != 1 {
		return empty, store.ErrNotFound
	}
	r := rows[0]
	desired := false
	if r.Intent != nil {
		i, _, err := store.DecodeTypedIndexIntent(ctx, r.Repo, string(r.Intent))
		if err != nil {
			return empty, err
		}
		desired = !i.Canceled && !i.RestoreRequired && i.Desired != "" && (i.Desired == root || i.Desired == r.Successor)
	}
	return store.TypedRootProtection(r.Current, desired, r.Running), nil
}
