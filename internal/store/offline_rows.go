package store

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/surrealdb/surrealdb.go/pkg/models"
)

// OfflineRows receives one bounded page at a time from a private, quiescent
// copy. Authentication records include disabled users and expired credentials.
type OfflineRows struct {
	Setup       func([]time.Time) error
	Users       func([]User) error
	Keys        func([]APIKey) error
	Sessions    func([]OfflineSession) error
	Audit       func([]AuditEvent) error
	Usage       func([]UsageEvent) error
	Repos       func([]Repo) error
	Memberships func([]OfflineMembership) error
	Grants      func([]OfflineGrant) error
	Jobs        func([]Job) error
}

type OfflineSession struct {
	TokenHash string
	Data      []byte
	Expiry    time.Time
}
type OfflineMembership struct {
	Connection string `json:"connection"`
	Repo       string `json:"repo"`
}
type OfflineGrant struct {
	Repo     string `json:"repo"`
	Identity string `json:"identity"`
}
type setupRow struct {
	RecID     *models.RecordID `json:"id"`
	Completed time.Time        `json:"completed_at"`
}
type sessionRow struct {
	RecID  *models.RecordID `json:"id"`
	Data   string           `json:"data"`
	Expiry time.Time        `json:"expiry"`
}
type repoRow struct {
	RecID *models.RecordID `json:"id"`
	Repo
}
type membershipRow struct {
	RecID *models.RecordID `json:"id"`
	OfflineMembership
}
type grantRow struct {
	RecID *models.RecordID `json:"id"`
	OfflineGrant
}

var errOfflineRow = errors.New("invalid offline source row")

// Seek by physical record ID. In particular, do not paginate the public
// history API, which truncates diagnostic strings and filters rows.
func offlinePages[R, V any](ctx context.Context, s *Surreal, table string, id func(R) *models.RecordID, decode func(R, string) (V, error), write func([]V) error) (retErr error) {
	defer func() {
		if retErr != nil {
			retErr = fmt.Errorf("read %s: %w", table, retErr)
		}
	}()
	// A separate source count catches a missing page or early end of scan.
	counts, err := storeQuery[[]struct {
		N int64 `json:"n"`
	}](ctx, s.accounting, s.db, "SELECT count() AS n FROM "+table+" GROUP ALL", nil, storeRead())
	if err != nil || counts == nil || len(*counts) != 1 || len((*counts)[0].Result) > 1 {
		return errOfflineRow
	}
	var remaining int64
	if len((*counts)[0].Result) == 1 {
		remaining = (*counts)[0].Result[0].N
	}
	limit := 128
	switch table {
	case "proof_bundle", "service_catalog_generation", "service_catalog_v3_member", "service_catalog_v3_root":
		limit = 1
	}
	from := table
	var previous string
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		rows, err := storeQuery[[]R](ctx, s.accounting, s.db, "SELECT * FROM "+from+" ORDER BY id LIMIT $limit", map[string]any{"limit": limit}, storeRead())
		if err != nil || rows == nil || len(*rows) != 1 {
			return errors.New("transfer page unavailable")
		}
		batch := (*rows)[0].Result
		if int64(len(batch)) != min(remaining, int64(limit)) {
			return errOfflineRow
		}
		if len(batch) == 0 {
			return nil
		}
		values := make([]V, 0, len(batch))
		for _, r := range batch {
			rid := id(r)
			if rid == nil || rid.Table != table {
				return errOfflineRow
			}
			key, ok := rid.ID.(string)
			if !ok || key == "" || key <= previous {
				return errOfflineRow
			}
			v, err := decode(r, key)
			if err != nil {
				return errOfflineRow
			}
			previous = key
			values = append(values, v)
		}
		if err := write(values); err != nil {
			return err
		}
		remaining -= int64(len(batch))
		if remaining == 0 {
			return nil
		}
		from = id(batch[len(batch)-1]).String() + ">.."
	}
}

func (s *Surreal) VisitOfflineRows(ctx context.Context, w OfflineRows) error {
	if err := offlinePages(ctx, s, "auth_setup", func(r setupRow) *models.RecordID { return r.RecID }, func(r setupRow, id string) (time.Time, error) {
		if id != "first" || r.Completed.IsZero() {
			return time.Time{}, errOfflineRow
		}
		return r.Completed, nil
	}, w.Setup); err != nil {
		return err
	}
	if err := offlinePages(ctx, s, "user", func(r userRec) *models.RecordID { return r.RecID }, func(r userRec, _ string) (User, error) { return r.user(), nil }, w.Users); err != nil {
		return err
	}
	if err := offlinePages(ctx, s, "api_key", func(r apiKeyRec) *models.RecordID { return r.RecID }, func(r apiKeyRec, _ string) (APIKey, error) { return r.key() }, w.Keys); err != nil {
		return err
	}
	if err := offlinePages(ctx, s, "auth_session", func(r sessionRow) *models.RecordID { return r.RecID }, func(r sessionRow, id string) (OfflineSession, error) {
		if r.Expiry.IsZero() {
			return OfflineSession{}, errOfflineRow
		}
		data, err := base64.RawStdEncoding.DecodeString(r.Data)
		return OfflineSession{id, data, r.Expiry}, err
	}, w.Sessions); err != nil {
		return err
	}
	if err := offlinePages(ctx, s, "audit_event", func(r auditEventRec) *models.RecordID { return r.RecID }, func(r auditEventRec, _ string) (AuditEvent, error) { return r.event(), nil }, w.Audit); err != nil {
		return err
	}
	if err := offlinePages(ctx, s, "usage_event", func(r usageEventRec) *models.RecordID { return r.RecID }, func(r usageEventRec, _ string) (UsageEvent, error) { return r.event(), nil }, w.Usage); err != nil {
		return err
	}
	if err := offlinePages(ctx, s, "repo", func(r repoRow) *models.RecordID { return r.RecID }, func(r repoRow, id string) (Repo, error) {
		if id != r.Name || validateRepoAnalysisUnit(&r.Repo) != nil {
			return Repo{}, errOfflineRow
		}
		return r.Repo, nil
	}, w.Repos); err != nil {
		return err
	}
	if err := offlinePages(ctx, s, "repo_connection", func(r membershipRow) *models.RecordID { return r.RecID }, func(r membershipRow, _ string) (OfflineMembership, error) { return r.OfflineMembership, nil }, w.Memberships); err != nil {
		return err
	}
	if err := offlinePages(ctx, s, "repo_permission", func(r grantRow) *models.RecordID { return r.RecID }, func(r grantRow, _ string) (OfflineGrant, error) { return r.OfflineGrant, nil }, w.Grants); err != nil {
		return err
	}
	// Generated typed jobs are omitted by the v9 backup.
	for _, kind := range []JobKind{JobSync, JobFetch, JobIndex, JobCandidate, JobExtract, JobResolverCatalog, JobCallerLeaf} {
		if err := offlinePages(ctx, s, string(kind), func(r jobRec) *models.RecordID { return r.RecID }, func(r jobRec, id string) (Job, error) {
			j := r.Job
			j.Kind = kind
			j.ID = id
			return j, nil
		}, w.Jobs); err != nil {
			return err
		}
	}
	return nil
}
