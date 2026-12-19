package postgres

import (
	"context"
	"encoding/json"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/fxamacker/cbor/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

func transferWriter[T any](ctx context.Context, tx pgx.Tx, table *transferTable, encode func(T) ([]any, error)) func([]T) error {
	return func(values []T) error {
		batch := make([][]any, 0, len(values))
		for _, v := range values {
			row, err := encode(v)
			if err != nil {
				return errTransfer
			}
			batch = append(batch, row)
		}
		return table.copyPage(ctx, tx, batch)
	}
}

// PostgreSQL returns empty arrays with zero dimensions. The default pgx
// slice encoder uses one dimension of length zero, which differs on readback.
func transferStrings(values []string) any {
	if len(values) == 0 {
		return pgtype.Array[string]{Valid: true, Dims: []pgtype.ArrayDimension{}}
	}
	return values
}

func transferWriters(ctx context.Context, tx pgx.Tx, t map[string]*transferTable, at time.Time, changes *TransferRewrites) store.OfflineRows {
	return store.OfflineRows{
		Setup: transferWriter(ctx, tx, t["auth_setup"], func(completed time.Time) ([]any, error) {
			return []any{true, instant(&completed)}, nil
		}),
		Users: transferWriter(ctx, tx, t["auth_user"], func(u store.User) ([]any, error) {
			var issuer, subject any
			if u.OIDCIssuer != "" || u.OIDCSubject != "" {
				if u.OIDCIssuer == "" || u.OIDCSubject == "" {
					return nil, errTransfer
				}
				issuer, subject = u.OIDCIssuer, u.OIDCSubject
			}
			return []any{u.ID, u.Email, u.NormalizedEmail, u.DisplayName, u.PasswordHash, issuer, subject, u.IsAdmin, u.Disabled, instant(&u.CreatedAt), instant(&u.UpdatedAt), instant(u.LastLoginAt)}, nil
		}),
		Keys: transferWriter(ctx, tx, t["api_key"], func(k store.APIKey) ([]any, error) {
			if len(k.Capabilities) != 0 {
				return nil, errTransfer
			}
			return []any{k.ID, k.UserID, k.Name, k.Prefix, k.Hash, transferStrings(nil), instant(&k.CreatedAt), instant(k.LastUsedAt), instant(k.ExpiresAt), instant(k.RevokedAt)}, nil
		}),
		Sessions: transferWriter(ctx, tx, t["auth_session"], func(s store.OfflineSession) ([]any, error) {
			return []any{s.TokenHash, s.Data, instant(&s.Expiry)}, nil
		}),
		Audit: transferWriter(ctx, tx, t["audit_event"], func(a store.AuditEvent) ([]any, error) {
			return []any{a.ID, a.Action, a.Target, a.ActorID, a.ActorEmail, a.APIKeyID, a.AuthMethod, a.SourceIP, int64(a.Status), instant(&a.CreatedAt)}, nil
		}),
		Usage: transferWriter(ctx, tx, t["usage_event"], func(u store.UsageEvent) ([]any, error) {
			return []any{u.ID, u.Kind, u.ActorID, u.APIKeyID, transferStrings(u.Repos), int64(u.MatchCount), int64(u.FileCount), u.DurationMS, instant(&u.CreatedAt)}, nil
		}),
		Repos: transferWriter(ctx, tx, t["repo"], transferRepo),
		Memberships: transferWriter(ctx, tx, t["repo_connection"], func(m store.OfflineMembership) ([]any, error) {
			return []any{m.Connection, m.Repo}, nil
		}),
		Grants: transferWriter(ctx, tx, t["repo_permission"], func(g store.OfflineGrant) ([]any, error) {
			return []any{g.Repo, g.Identity}, nil
		}),
		Jobs: transferWriter(ctx, tx, t["job"], func(j store.Job) ([]any, error) {
			// Match recovery's lease retirement. Use the manifest instant so
			// repeated rehearsals of the same archive reconcile identically.
			if j.Status == store.StatusRunning || j.Status == store.StatusClaimed ||
				(j.Status == store.StatusPending && j.Kind != store.JobSync && j.Kind != store.JobFetch && j.Kind != store.JobIndex) {
				changes.JobsCanceled++
				j.Status, j.Error, j.FinishedAt = store.StatusCanceled, "interrupted by transfer", &at
			}
			return []any{string(j.Kind), j.ID, j.Target, string(j.Status), j.Attempts, j.Error, instant(&j.CreatedAt), instant(j.NotBefore), instant(j.ClaimedAt), instant(j.HeartbeatAt), instant(j.FinishedAt), j.ClaimedBy, "", "", j.Force}, nil
		}),
	}
}

func transferRepo(r store.Repo) ([]any, error) {
	if r.TypedIncarnation == "" || r.TypedSourceEpoch < 1 {
		return nil, errTransfer
	}
	enc, err := cbor.CanonicalEncOptions().EncMode()
	if err != nil {
		return nil, err
	}
	meta, err := enc.Marshal(r.Metadata)
	if err != nil {
		return nil, err
	}
	var revs, unit []byte
	if r.IndexedRevisions != nil {
		revs, err = json.Marshal(r.IndexedRevisions)
		if err != nil {
			return nil, err
		}
	}
	if r.IndexedAnalysisUnit != nil {
		unit, err = json.Marshal(r.IndexedAnalysisUnit)
		if err != nil {
			return nil, err
		}
	}
	return []any{r.Name, r.DisplayName, r.CloneURL, r.WebURL, r.DefaultBranch, r.IsFork, r.IsArchived, r.IsPublic,
		meta, instant(r.PushedAt), r.ExternalID, r.ExternalHostType, r.ExternalHostURL, r.TypedIncarnation, r.TypedSourceEpoch, r.EvidenceRevision,
		r.Deleting, instant(r.IndexedAt), r.IndexedCommitHash, revs, unit, r.LatestJobStatus, r.CallerPublicationRevision}, nil
}
