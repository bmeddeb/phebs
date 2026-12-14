package postgres

import (
	"context"
	"strings"

	"github.com/bmeddeb/phebs/internal/store"
)

// Bound text in the database and never return authority tokens in diagnostics.
const historySQL = `SELECT kind,id,left(target,$3),status,attempts,left(error,$4),
 created_at,not_before,left(claimed_by,$5),claimed_at,heartbeat_at,finished_at,force,''::text,
 length(target)>$3,length(error)>$4,length(claimed_by)>$5
 FROM phebs.job WHERE kind=$1 AND id>$2 ORDER BY id LIMIT $6`

func (s *Store) ListJobsPage(ctx context.Context, q store.JobPageQuery) (*store.JobPage, error) {
	if err := store.ValidateJobPageQuery(q); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	if err := s.Ready(ctx); err != nil {
		return nil, err
	}
	after := ""
	if q.After != nil {
		after = q.After.ID
	}
	rows, err := s.pool.Query(ctx, historySQL, q.Kind, after, store.MaxJobHistoryTargetCharacters, store.MaxJobHistoryErrorCharacters,
		store.MaxJobHistoryClaimedByCharacters, store.JobHistoryScanRows+1)
	if err != nil {
		return nil, failure(ctx, errJob)
	}
	defer rows.Close()
	page := &store.JobPage{Jobs: make([]store.Job, 0, q.Limit)}
	cursor := func(id string) *store.JobCursor {
		return &store.JobCursor{Kind: q.Kind, Status: q.Status, ID: strings.TrimPrefix(id, string(q.Kind)+":")}
	}
	for n := 0; rows.Next(); n++ {
		if n == store.JobHistoryScanRows {
			page.Next = cursor(after)
			break
		}
		var target, msg, worker bool
		j, err := scanJob(rows, &target, &msg, &worker)
		if err != nil {
			return nil, failure(ctx, err)
		}
		after = j.ID
		if q.Status != "" && q.Status != j.Status {
			continue
		}
		if len(page.Jobs) == q.Limit {
			page.Next = cursor(page.Jobs[len(page.Jobs)-1].ID)
			break
		}
		j.TargetTruncated, j.ErrorTruncated, j.ClaimedByTruncated = target, msg, worker
		page.Jobs = append(page.Jobs, *j)
	}
	rows.Close()
	if rows.Err() != nil {
		return nil, failure(ctx, errJob)
	}
	return page, nil
}

func (s *Store) ListJobs(ctx context.Context, kind store.JobKind, status store.JobStatus) ([]store.Job, error) {
	page, err := s.ListJobsPage(ctx, store.JobPageQuery{Kind: kind, Status: status, Limit: store.MaxJobHistoryPageRows})
	if err != nil {
		return nil, err
	}
	if page.Next != nil {
		return nil, store.ErrResultLimit
	}
	return page.Jobs, nil
}

var _ store.JobHistoryStore = (*Store)(nil)
