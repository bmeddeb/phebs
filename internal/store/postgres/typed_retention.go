package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"

	"github.com/bmeddeb/phebs/internal/readaccounting"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/typedindex"
	"github.com/jackc/pgx/v5"
)

var _ store.TypedExecutorStore = (*Store)(nil)

func (s *Store) ScanTypedIndexRoots(ctx context.Context, after string, limit int) (store.TypedIndexControlPage, error) {
	var empty store.TypedIndexControlPage
	if limit < 1 || limit > store.MaxTypedIndexLifecycleRows || after != "" && !store.ValidCallerGenerationDigest(after) {
		return empty, typedindex.Invalid
	}
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return empty, err
	}
	rows, err := readRows(ctx, s, errRepository, `SELECT repo,root,source_epoch,body,EXISTS(SELECT FROM phebs.typed_retirement t WHERE t.root=r.root)
 FROM phebs.typed_index_request r WHERE root>$1 ORDER BY root LIMIT $2`, func(row pgx.CollectableRow) (store.TypedIndexControl, error) {
		var r store.TypedPlanRecord
		var repo string
		var collecting bool
		err := row.Scan(&repo, &r.Root, &r.Epoch, &r.Body, &collecting)
		v := r.RequestControl(repo, true)
		if collecting {
			v.State = "collecting"
		}
		return v, err
	}, after, limit+1)
	if err != nil {
		return empty, err
	}
	return store.ValidateTypedControlPage(ctx, store.TypedIndexRequests, "", after, limit, rows)
}

type typedHistory struct {
	Repo                                   string
	Plan                                   store.TypedPlanRecord
	Current, Running, Collecting, Schedule bool
	Intent, State, Incarnation, Head       string
	Epoch                                  int64
	Attempts                               []store.TypedIndexControl
	selection                              store.TypedIndexRetirement
	desired                                bool
	intent                                 store.TypedIndexIntent
}

func (s *Store) withTypedHistory(ctx context.Context, root string, fn func(context.Context, pgx.Tx, *typedHistory) error) error {
	if !store.ValidCallerGenerationDigest(root) {
		return typedindex.Invalid
	}
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return err
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var h typedHistory
		err := tx.QueryRow(ctx, "SELECT repo FROM phebs.typed_index_request WHERE root=$1", root).Scan(&h.Repo)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return failure(ctx, errRepository)
		}
		// Match typed leases: scheduler token, repository, then request. A
		// retained root may outlive both a schedule and its repository.
		for _, sql := range []string{"INSERT INTO phebs.generation_repo(repository) VALUES($1) ON CONFLICT DO NOTHING", "SELECT FROM phebs.generation_repo WHERE repository=$1 FOR UPDATE", "SELECT FROM phebs.repo WHERE name=$1 FOR NO KEY UPDATE"} {
			if _, err = tx.Exec(ctx, sql, h.Repo); err != nil {
				return failure(ctx, errRepository)
			}
		}
		p := &h.Plan
		var raw []byte
		err = tx.QueryRow(ctx, `SELECT `+typedPlanFields+`,i.body,coalesce(c.root=r.root,false),coalesce(st.attempt,''),
 EXISTS(SELECT FROM phebs.typed_retirement t WHERE t.root=r.root),
 EXISTS(SELECT FROM phebs.generation_schedule WHERE repository=r.repo AND stage=$2 AND generation=r.root AND running>0),
 EXISTS(SELECT FROM phebs.generation_schedule WHERE repository=r.repo AND stage=$2 AND generation=r.root),
 coalesce(d.incarnation,''),coalesce(d.head,''),coalesce(d.source_epoch,0)
 FROM phebs.typed_index_request r LEFT JOIN phebs.typed_index_plan p USING(repo,root)
 LEFT JOIN phebs.typed_index_intent i ON i.repo=r.repo LEFT JOIN phebs.typed_index_current c ON c.repo=r.repo
 LEFT JOIN phebs.typed_index_state st ON st.repo=r.repo AND st.root=r.root
 LEFT JOIN phebs.repo d ON d.name=r.repo AND NOT d.deleting
 WHERE r.root=$1 AND r.repo=$3`, root, store.TypedIndexScheduleStage, h.Repo).Scan(&p.Root, &p.Epoch, &p.Body, &p.Plan, &p.Successor, &p.Execution, &raw, &h.Current, &h.State, &h.Collecting, &h.Running, &h.Schedule, &h.Incarnation, &h.Head, &h.Epoch)
		if err != nil {
			return serviceErr(ctx, err)
		}
		if err := p.Validate(ctx, h.Repo, root); err != nil {
			return err
		}
		h.Intent = string(raw)
		if raw != nil {
			h.intent, _, err = store.DecodeTypedIndexIntent(ctx, h.Repo, h.Intent)
			if err != nil {
				return err
			}
			h.desired = h.intent.Desired != "" && (h.intent.Desired == root || h.intent.Desired == p.Successor)
		}
		rows, err := tx.Query(ctx, "SELECT id,body,held FROM phebs.typed_index_attempt WHERE repo=$1 AND root=$2 ORDER BY id LIMIT $3 FOR UPDATE", h.Repo, root, store.MaxTypedIndexAttemptsPerRoot+1)
		if err != nil {
			return failure(ctx, errRepository)
		}
		h.Attempts, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.TypedIndexControl, error) {
			var id string
			var body []byte
			var held bool
			err := row.Scan(&id, &body, &held)
			return attemptControl(h.Repo, root, id, body, held), err
		})
		if err != nil {
			return failure(ctx, errRepository)
		}
		if len(h.Attempts) > store.MaxTypedIndexAttemptsPerRoot {
			return typedindex.Capacity
		}
		for _, a := range h.Attempts {
			if a.GrowthKey != "" {
				h.Running = true
			}
			if _, err := p.Inspect(ctx, h.Repo, a.ID, a.Body); err != nil {
				return err
			}
		}
		b, err := json.Marshal(h)
		if err != nil {
			return typedindex.Invalid
		}
		h.selection = store.TypedRetentionSnapshot(h.Repo, root, sha256.Sum256(b), h.Current, h.desired && !h.intent.Canceled && !h.intent.RestoreRequired, h.Running, h.Collecting)
		return fn(ctx, tx, &h)
	})
}

func (s *Store) InspectTypedIndexRetirement(ctx context.Context, root string) (store.TypedIndexRetirement, error) {
	var out store.TypedIndexRetirement
	err := s.withTypedHistory(ctx, root, func(_ context.Context, _ pgx.Tx, h *typedHistory) error { out = h.selection; return nil })
	return out, err
}
func (h *typedHistory) check(r store.TypedIndexRetirement, collecting bool) error {
	_, want := r.Snapshot()
	_, got := h.selection.Snapshot()
	if want != got || h.selection.Protected() || collecting != h.Collecting {
		return typedindex.Stale
	}
	return nil
}
func (s *Store) BeginTypedIndexRetirement(ctx context.Context, r store.TypedIndexRetirement) error {
	root, _ := r.Snapshot()
	return s.withTypedHistory(ctx, root, func(ctx context.Context, tx pgx.Tx, h *typedHistory) error {
		if err := h.check(r, false); err != nil {
			return err
		}
		if err := serviceExec(ctx, tx, retireGeneration+"repository=$1 AND stage=$2 AND generation=$3", h.Repo, store.TypedIndexScheduleStage, root); err != nil {
			return err
		}
		return serviceExec(ctx, tx, "INSERT INTO phebs.typed_retirement VALUES($1)", root)
	})
}
func (s *Store) InspectTypedIndexCollection(ctx context.Context, root string) (store.TypedIndexCollection, error) {
	var out store.TypedIndexCollection
	err := s.withTypedHistory(ctx, root, func(_ context.Context, _ pgx.Tx, h *typedHistory) error {
		if err := h.check(h.selection, true); err != nil {
			return err
		}
		out = h.selection.CollectionSnapshot(h.Attempts)
		return nil
	})
	return out, err
}
func (s *Store) CollectDrainedTypedIndexControlsBatch(ctx context.Context, c store.TypedIndexCollection, drained []string) (store.TypedIndexCollectionBatch, error) {
	var out store.TypedIndexCollectionBatch
	r := c.RetirementSnapshot()
	root, _ := r.Snapshot()
	err := s.withTypedHistory(ctx, root, func(ctx context.Context, tx pgx.Tx, h *typedHistory) error {
		if err := h.check(r, true); err != nil {
			return err
		}
		ids := h.selection.CollectionSnapshot(h.Attempts).Attempts()
		if !slices.Equal(ids, drained) {
			return typedindex.Invalid
		}
		out.More = len(ids) > 12
		ids = ids[:min(12, len(ids))]
		if slices.Contains(ids, h.State) {
			if err := serviceExec(ctx, tx, "DELETE FROM phebs.typed_index_state WHERE repo=$1 AND root=$2", h.Repo, root); err != nil {
				return err
			}
			out.Mutations++
		}
		if len(ids) > 0 {
			tag, err := tx.Exec(ctx, "DELETE FROM phebs.typed_index_attempt WHERE root=$1 AND repo=$2 AND id=ANY($3) AND NOT held", root, h.Repo, ids)
			if err != nil || int(tag.RowsAffected()) != len(ids) {
				return typedindex.Stale
			}
			out.Mutations += len(ids)
		}
		if out.More {
			return nil
		}
		if h.Plan.Plan != "" {
			if err := serviceExec(ctx, tx, "DELETE FROM phebs.typed_index_plan WHERE root=$1", root); err != nil {
				return err
			}
			out.Mutations++
		}
		if h.desired {
			h.intent.Desired = ""
			b, err := json.Marshal(h.intent)
			if err != nil {
				return typedindex.Invalid
			}
			if err := saveTypedIntent(ctx, tx, h.Repo, string(b)); err != nil {
				return err
			}
			out.Mutations++
		}
		return nil
	})
	if err != nil {
		return store.TypedIndexCollectionBatch{}, err
	}
	return out, nil
}

func (h *typedHistory) expirable() error {
	if !h.Collecting || h.selection.Protected() || h.desired || h.Schedule || h.Plan.Plan != "" || len(h.Attempts) != 0 || h.State != "" || h.Intent == "" || h.Incarnation == "" {
		return typedindex.Stale
	}
	req, err := store.DecodeTypedPlanningRequest(h.Repo, h.Plan.Root, string(h.Plan.Body), h.Plan.Epoch)
	if err != nil {
		return err
	}
	if h.Incarnation != req.Source.Incarnation {
		return nil
	}
	epoch := uint64(h.intent.ProfileEpoch)
	if h.Epoch < h.Plan.Epoch || epoch < req.ProfileEpoch || h.Epoch == h.Plan.Epoch && h.Head != req.Source.Commit || epoch == req.ProfileEpoch && (h.intent.ProfileDigest != req.ProfileDigest || h.intent.UniverseDigest != req.UniverseDigest) {
		return typedindex.Invalid
	}
	if h.Epoch == h.Plan.Epoch && epoch == req.ProfileEpoch {
		return typedindex.Stale
	}
	return nil
}
func (s *Store) InspectTypedIndexTombstoneExpiry(ctx context.Context, root string) (store.TypedIndexTombstoneExpiry, error) {
	var out store.TypedIndexTombstoneExpiry
	err := s.withTypedHistory(ctx, root, func(_ context.Context, _ pgx.Tx, h *typedHistory) error {
		if err := h.expirable(); err != nil {
			return err
		}
		out = h.selection.CollectionSnapshot(nil).ExpirySnapshot()
		return nil
	})
	return out, err
}
func (s *Store) ExpireDrainedTypedIndexTombstone(ctx context.Context, e store.TypedIndexTombstoneExpiry) error {
	r := e.RetirementSnapshot()
	root, _ := r.Snapshot()
	return s.withTypedHistory(ctx, root, func(ctx context.Context, tx pgx.Tx, h *typedHistory) error {
		if err := h.check(r, true); err != nil {
			return err
		}
		if err := h.expirable(); err != nil {
			return err
		}
		return serviceExec(ctx, tx, "DELETE FROM phebs.typed_index_request WHERE root=$1", root)
	})
}
