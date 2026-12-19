package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/bmeddeb/phebs/internal/analysisunit"
	"github.com/bmeddeb/phebs/internal/readaccounting"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/fxamacker/cbor/v2"
	"github.com/jackc/pgx/v5"
)

const repositorySchema = `
CREATE TABLE phebs.repo (
 name text COLLATE "C" PRIMARY KEY,
 display_name text NOT NULL, clone_url text NOT NULL, web_url text NOT NULL,
 default_branch text NOT NULL, is_fork boolean NOT NULL, is_archived boolean NOT NULL,
 is_public boolean NOT NULL, metadata bytea NOT NULL, pushed_at bigint[],
 external_id text NOT NULL, host_type text NOT NULL, host_url text NOT NULL,
 incarnation text NOT NULL DEFAULT replace(gen_random_uuid()::text,'-',''),
 source_epoch bigint NOT NULL DEFAULT 1, evidence_revision bigint NOT NULL DEFAULT 0,
 deleting boolean NOT NULL DEFAULT false, indexed_at bigint[], head text NOT NULL DEFAULT '',
 revisions bytea, analysis_unit bytea, latest_status text NOT NULL DEFAULT ''
);
CREATE TABLE phebs.repo_connection (
 connection text COLLATE "C" NOT NULL, repo text COLLATE "C" NOT NULL,
 PRIMARY KEY(connection,repo)
);
CREATE INDEX repo_membership ON phebs.repo_connection(repo,connection);
GRANT SELECT,INSERT,UPDATE,DELETE ON phebs.repo TO phebs_runtime;
GRANT SELECT,INSERT,DELETE ON phebs.repo_connection TO phebs_runtime`

var errRepository = errors.New("postgresql repository operation failed")

// PostgreSQL timestamps would round sub-microsecond source instants.
func instant(t *time.Time) []int64 {
	if t == nil {
		return nil
	}
	return []int64{t.Unix(), int64(t.Nanosecond())}
}

func fromInstant(pair []int64) (*time.Time, error) {
	if pair == nil {
		return nil, nil
	}
	if len(pair) != 2 || pair[1] < 0 || pair[1] >= 1e9 {
		return nil, errRepository
	}
	t := time.Unix(pair[0], pair[1]).UTC()
	return &t, nil
}

// Metadata is schemaless. Preserve signed counts, byte strings and nested
// string-keyed maps across a reopen.
var metadataDecoder = func() cbor.DecMode {
	d, err := (cbor.DecOptions{DefaultMapType: reflect.TypeFor[map[string]any](), IntDec: cbor.IntDecConvertSignedOrFail}).DecMode()
	if err != nil {
		panic(err)
	}
	return d
}()

func (s *Store) UpsertRepo(ctx context.Context, r store.Repo) error {
	meta, err := cbor.Marshal(r.Metadata)
	if err != nil {
		return errRepository
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO phebs.repo
    (name,display_name,clone_url,web_url,default_branch,is_fork,is_archived,is_public,
     metadata,pushed_at,external_id,host_type,host_url)
    VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
    ON CONFLICT(name) DO UPDATE SET
    display_name=excluded.display_name,clone_url=excluded.clone_url,web_url=excluded.web_url,
    default_branch=excluded.default_branch,is_fork=excluded.is_fork,is_archived=excluded.is_archived,
    is_public=excluded.is_public,metadata=excluded.metadata,pushed_at=excluded.pushed_at,
    external_id=excluded.external_id,host_type=excluded.host_type,host_url=excluded.host_url`,
			r.Name, r.DisplayName, r.CloneURL, r.WebURL, r.DefaultBranch, r.IsFork, r.IsArchived, r.IsPublic,
			meta, instant(r.PushedAt), r.ExternalID, r.ExternalHostType, r.ExternalHostURL)
		if err != nil {
			return failure(ctx, errRepository)
		}
		return nil
	})
}

const repoColumns = `r.name,r.display_name,r.clone_url,r.web_url,r.default_branch,r.is_fork,
 r.is_archived,r.is_public,r.metadata,r.pushed_at,r.external_id,r.host_type,r.host_url,
 r.incarnation,r.source_epoch,r.evidence_revision,r.caller_revision,r.deleting,r.indexed_at,r.head,
 r.revisions,r.analysis_unit,r.latest_status`

func scanRepo(row pgx.Row, extra ...any) (store.Repo, error) {
	var r store.Repo
	var pushed, indexed []int64
	var meta, revs, unit []byte
	dest := []any{&r.Name, &r.DisplayName, &r.CloneURL, &r.WebURL, &r.DefaultBranch, &r.IsFork,
		&r.IsArchived, &r.IsPublic, &meta, &pushed, &r.ExternalID, &r.ExternalHostType, &r.ExternalHostURL,
		&r.TypedIncarnation, &r.TypedSourceEpoch, &r.EvidenceRevision, &r.CallerPublicationRevision, &r.Deleting, &indexed, &r.IndexedCommitHash,
		&revs, &unit, &r.LatestJobStatus}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return r, store.ErrNotFound
		}
		return r, errRepository
	}
	var err error
	if r.PushedAt, err = fromInstant(pushed); err != nil {
		return r, err
	}
	if r.IndexedAt, err = fromInstant(indexed); err != nil {
		return r, err
	}
	if metadataDecoder.Unmarshal(meta, &r.Metadata) != nil ||
		(revs != nil && json.Unmarshal(revs, &r.IndexedRevisions) != nil) ||
		(unit != nil && json.Unmarshal(unit, &r.IndexedAnalysisUnit) != nil) {
		return r, errRepository
	}
	return r, r.IndexedAnalysisUnit.Validate(r.Name)
}

func (s *Store) GetRepo(ctx context.Context, name string) (*store.Repo, error) {
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	if err := s.Ready(ctx); err != nil {
		return nil, err
	}
	r, err := scanRepo(s.pool.QueryRow(ctx, "SELECT "+repoColumns+" FROM phebs.repo r WHERE r.name=$1", name))
	// HTTP uses the same error shape for a missing and a forbidden repo.
	if errors.Is(err, store.ErrNotFound) {
		return nil, failure(ctx, fmt.Errorf("repo %q: %w", name, store.ErrNotFound))
	}
	if err != nil {
		return nil, failure(ctx, err)
	}
	return &r, nil
}

func (s *Store) ListRepos(ctx context.Context) ([]store.Repo, error) {
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return nil, err
	}
	return readRows(ctx, s, errRepository, "SELECT "+repoColumns+" FROM phebs.repo r ORDER BY r.name",
		func(row pgx.CollectableRow) (store.Repo, error) { return scanRepo(row) })
}

func readRows[T any](ctx context.Context, s *Store, operationErr error, query string, scan pgx.RowToFunc[T], args ...any) ([]T, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	if err := s.Ready(ctx); err != nil {
		return nil, err
	}
	return collectRows(ctx, s, operationErr, query, scan, args...)
}

func collectRows[T any](ctx context.Context, s *Store, operationErr error, query string, scan pgx.RowToFunc[T], args ...any) ([]T, error) {
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, failure(ctx, operationErr)
	}
	out, err := pgx.CollectRows(rows, scan)
	if err != nil {
		return nil, failure(ctx, operationErr)
	}
	// As in authRead, discard the entire result if ownership or the
	// caller's context ended while the rows were being collected.
	if s.owner.ctx.Err() != nil {
		return nil, ErrOwnerLost
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) RepoStatuses(ctx context.Context) ([]store.RepoStatus, error) {
	return readRows(ctx, s, errRepository, "SELECT "+repoColumns+`,ARRAY(
  SELECT connection FROM phebs.repo_connection WHERE repo=r.name ORDER BY connection
  ),`+currentJobs+` FROM phebs.repo r ORDER BY r.name`, func(row pgx.CollectableRow) (store.RepoStatus, error) {
		st := store.RepoStatus{LastIndexJobState: store.JobProjectionUnavailable,
			LastExtractionJobState: store.JobProjectionUnavailable, LastCallerJobState: store.JobProjectionUnavailable,
			LastResolverJobState: store.JobProjectionUnavailable}
		var jobs []byte
		r, err := scanRepo(row, &st.Connections, &jobs)
		if err != nil {
			return st, err
		}
		st.Repo = r
		st.AnalysisUnit = analysisunit.CloneState(r.IndexedAnalysisUnit)
		st.Orphaned = len(st.Connections) == 0
		return st, applyJobs(&st, jobs)
	}, store.MaxJobHistoryErrorCharacters, store.MaxJobHistoryClaimedByCharacters, store.MaxJobHistoryTargetCharacters)
}

func (s *Store) SetRepoDeleting(ctx context.Context, name string, deleting bool) error {
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		r, err := lockPublicationRepo(ctx, tx, name)
		if err != nil || r.Deleting == deleting {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE phebs.repo SET deleting=$2 WHERE name=$1", name, deleting); err != nil {
			return failure(ctx, errRepository)
		}
		if deleting {
			_, err = retireCaller(ctx, tx, name, "")
		} else if r.IndexedCommitHash != "" {
			_, err = enqueueTx(ctx, tx, store.JobCallerLeaf, name, true, true)
		}
		return err
	})
}

func (s *Store) SetRepoIndexed(ctx context.Context, name, head string, at time.Time) error {
	return s.SetRepoIndexedRevisions(ctx, name, head, []store.IndexedRevision{{Selector: "HEAD", Branch: "HEAD", Commit: head}}, at)
}

func (s *Store) SetRepoIndexedRevisions(ctx context.Context, name, head string, revs []store.IndexedRevision, at time.Time) error {
	return s.SetRepoIndexedState(ctx, name, head, revs, nil, at)
}

func (s *Store) SetRepoIndexedState(ctx context.Context, name, head string, revs []store.IndexedRevision, unit *analysisunit.State, at time.Time) error {
	if err := unit.Validate(name); err != nil {
		return err
	}
	revisions, err := json.Marshal(revs)
	if err != nil {
		return errRepository
	}
	var state []byte
	if unit != nil {
		state, err = json.Marshal(unit)
		if err != nil {
			return errRepository
		}
	}
	return s.setIndex(ctx, name, head, revisions, state, &at)
}

func (s *Store) ClearRepoIndexState(ctx context.Context, name string) error {
	return s.setIndex(ctx, name, "", nil, nil, nil)
}

type indexClaim struct {
	job         store.Job
	incarnation string
}
type indexClaimKey struct{}

// IndexJobContext binds an index worker to its original repository and
// lease. Recheck both under row locks before publishing or clearing state.
func (s *Store) IndexJobContext(ctx context.Context, job store.Job) (context.Context, error) {
	if job.Kind != store.JobIndex {
		return nil, store.ErrLeaseLost
	}
	var incarnation string
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := lockLease(ctx, tx, job, true); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, "SELECT incarnation FROM phebs.repo WHERE name=$1 AND NOT deleting", job.Target).Scan(&incarnation)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return failure(ctx, errRepository)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return context.WithValue(ctx, indexClaimKey{}, indexClaim{job, incarnation}), nil
}

func (s *Store) setIndex(ctx context.Context, name, head string, revisions, state []byte, at *time.Time) error {
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		claim, bound := ctx.Value(indexClaimKey{}).(indexClaim)
		if bound {
			if claim.job.Target != name {
				return store.ErrLeaseLost
			}
			if _, err := lockLease(ctx, tx, claim.job, true); err != nil {
				return err
			}
		}
		var changed bool
		err := tx.QueryRow(ctx, `WITH prior AS (
  SELECT name,head<>$2 OR analysis_unit IS DISTINCT FROM $3 AS changed
  FROM phebs.repo WHERE name=$1 AND (NOT $6 OR (incarnation=$7 AND NOT deleting)) FOR NO KEY UPDATE
 )
 UPDATE phebs.repo r SET
  source_epoch=source_epoch+prior.changed::int,
  evidence_revision=evidence_revision+prior.changed::int,
  head=$2,analysis_unit=$3,revisions=$4,indexed_at=$5,
  latest_status=CASE WHEN $5::bigint[] IS NULL THEN latest_status ELSE 'done' END
  FROM prior WHERE r.name=prior.name RETURNING prior.changed`, name, head, state, revisions, instant(at), bound, claim.incarnation).Scan(&changed)
		if errors.Is(err, pgx.ErrNoRows) {
			if bound {
				return store.ErrLeaseLost
			}
			return store.ErrNotFound
		}
		if err != nil {
			return failure(ctx, errRepository)
		}
		if changed {
			return retireCandidate(ctx, tx, name, false)
		}
		return nil
	})
}

// Membership replacement can precede creation of a repository. Serialize
// replacement, prune and delete, including the empty-set case.
func (s *Store) membership(ctx context.Context, fn func(context.Context, pgx.Tx) error) error {
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(72844079)"); err != nil {
			return failure(ctx, errRepository)
		}
		if err := fn(ctx, tx); err != nil {
			return failure(ctx, errRepository)
		}
		return nil
	})
}

func (s *Store) DeleteRepo(ctx context.Context, name string) error {
	return s.membership(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := retireRepoGenerations(ctx, tx, name); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM phebs.repo_connection WHERE repo=$1", name); err != nil {
			return err
		}
		// Serialize with publication before canceling its pending successors.
		if _, err := tx.Exec(ctx, "SELECT name FROM phebs.repo WHERE name=$1 FOR NO KEY UPDATE", name); err != nil {
			return err
		}
		if err := retireEvidence(ctx, tx, name, true); err != nil {
			return err
		}
		now := queueNow(ctx)
		if _, err := tx.Exec(ctx, `UPDATE phebs.job SET status='canceled', error='repository deleting',
 finished_at=$2,not_before=NULL WHERE target=$1 AND status='pending' AND kind IN ($3,$4,$5,$6,$7)`,
			name, instant(&now), store.JobCandidate, store.JobExtract, store.JobResolverCatalog, store.JobCallerLeaf, store.JobTypedIndex); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "DELETE FROM phebs.repo WHERE name=$1", name)
		return err
	})
}

func (s *Store) SetRepoConnections(ctx context.Context, conn string, repos []string) error {
	return s.membership(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM phebs.repo_connection WHERE connection=$1", conn); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "INSERT INTO phebs.repo_connection SELECT $1,unnest($2::text[])", conn, repos)
		return err
	})
}

func (s *Store) PruneConnections(ctx context.Context, keep []string) error {
	return s.membership(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "DELETE FROM phebs.repo_connection WHERE NOT (connection=ANY(COALESCE($1::text[],'{}')))", keep)
		return err
	})
}

func (s *Store) GetRepoConnections(ctx context.Context, repo string) ([]string, error) {
	return readRows(ctx, s, errRepository, "SELECT connection FROM phebs.repo_connection WHERE repo=$1 ORDER BY connection", pgx.RowTo[string], repo)
}
