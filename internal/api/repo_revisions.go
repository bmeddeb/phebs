package api

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"gopkg.in/yaml.v3"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
	phebssync "github.com/bmeddeb/phebs/internal/sync"
)

const RepoRevisionsPath = "/api/repo-revisions"

var (
	ErrRevisionConflict  = errors.New("configuration changed")
	ErrRevisionForbidden = errors.New("repository revisions are not managed")
	ErrRevisionCapacity  = errors.New("managed revisions exceed the storage limit")
)

type RevisionMapping struct {
	Selector string `json:"selector"`
	Ref      string `json:"ref"`
}

// RepoRevisions describes the additional mappings, excluding implicit HEAD.
// Version identifies the active server configuration within this process.
type RepoRevisions struct {
	Repo      string            `json:"repo"`
	Version   uint64            `json:"version" minimum:"1"`
	Revisions []RevisionMapping `json:"revisions" nullable:"false" maxItems:"7"`
	EditToken string            `json:"edit_token,omitempty" doc:"Present only for repositories with managed revisions."`
}

type RevisionPreview struct {
	Repo    string `json:"repo"`
	Version uint64 `json:"version"`
	YAML    string `json:"yaml" doc:"One repository entry indented under revisions. Empty means remove this entry."`
}

type RevisionSaveRequest struct {
	Repo      string            `json:"repo"`
	Version   uint64            `json:"version" minimum:"1"`
	Revisions []RevisionMapping `json:"revisions" nullable:"false" maxItems:"7"`
	EditToken string            `json:"edit_token" minLength:"1"`
}

// RevisionSaveResult describes the accepted configuration and queue handoff.
// Publication can succeed even if indexing is deferred or unavailable.
type RevisionSaveResult struct {
	Version             uint64
	Scheduling          string
	DurabilityUncertain bool
}

type SavedRepoRevisions struct {
	RevisionSaveRequest
	Scheduling          string `json:"scheduling" enum:"scheduled,deferred,unreachable,unchanged"`
	DurabilityUncertain bool   `json:"durability_uncertain"`
}

func revisionRows(refs map[string]string) []RevisionMapping {
	rows := make([]RevisionMapping, 0, len(refs))
	for _, selector := range slices.Sorted(maps.Keys(refs)) {
		rows = append(rows, RevisionMapping{Selector: selector, Ref: refs[selector]})
	}
	return rows
}

func revisionEditToken(opts Options, repo string, version uint64) string {
	if opts.RevisionEditToken == nil || opts.SaveRepoRevisions == nil {
		return ""
	}
	return opts.RevisionEditToken(repo, version)
}

func registerRepoRevisions(api huma.API, opts Options) {
	type readIn struct {
		Repo string `query:"repo" required:"true"`
	}
	type readOut struct {
		CacheControl string `header:"Cache-Control"`
		Body         RepoRevisions
	}
	huma.Get(api, RepoRevisionsPath, func(ctx context.Context, in *readIn) (*readOut, error) {
		version, refs, err := readRepoRevisions(ctx, opts, in.Repo)
		if err != nil {
			return nil, err
		}
		return &readOut{CacheControl: "no-store", Body: RepoRevisions{
			Repo: in.Repo, Version: version, Revisions: revisionRows(refs),
			EditToken: revisionEditToken(opts, in.Repo, version),
		}}, nil
	})

	type previewIn struct{ Body RepoRevisions }
	type previewOut struct {
		CacheControl string `header:"Cache-Control"`
		Body         RevisionPreview
	}
	huma.Register(api, huma.Operation{
		OperationID: "preview-repo-revisions", Method: http.MethodPost,
		Path: RepoRevisionsPath + "/preview", MaxBodyBytes: 64 << 10,
	}, func(ctx context.Context, in *previewIn) (*previewOut, error) {
		draft := in.Body
		version, _, err := readRepoRevisions(ctx, opts, draft.Repo)
		if err != nil {
			return nil, err
		}
		if draft.Version != version {
			return nil, huma.Error409Conflict("configuration changed, reload revisions before previewing")
		}
		refs, err := revisionRefs(draft.Repo, draft.Revisions)
		if err != nil {
			return nil, err
		}
		fragment, err := revisionFragment(draft.Repo, refs)
		if err != nil {
			return nil, err
		}
		return &previewOut{CacheControl: "no-store", Body: RevisionPreview{Repo: draft.Repo, Version: version, YAML: fragment}}, nil
	})

	type saveIn struct{ Body RevisionSaveRequest }
	type saveOut struct {
		CacheControl string `header:"Cache-Control"`
		Body         SavedRepoRevisions
	}
	huma.Register(api, huma.Operation{
		OperationID: "save-repo-revisions", Method: http.MethodPost,
		Path: RepoRevisionsPath + "/save", MaxBodyBytes: 64 << 10,
	}, func(ctx context.Context, in *saveIn) (*saveOut, error) {
		draft := in.Body
		version, _, err := readRepoRevisions(ctx, opts, draft.Repo)
		if err != nil {
			return nil, err
		}
		token := revisionEditToken(opts, draft.Repo, version)
		if token == "" {
			return nil, huma.Error403Forbidden(ErrRevisionForbidden.Error())
		}
		if draft.Version != version || draft.EditToken != token {
			return nil, huma.Error409Conflict(ErrRevisionConflict.Error())
		}
		refs, err := revisionRefs(draft.Repo, draft.Revisions)
		if err != nil {
			return nil, err
		}
		result, err := opts.SaveRepoRevisions(ctx, draft.Repo, version, token, refs)
		switch {
		case errors.Is(err, ErrRevisionConflict):
			return nil, huma.Error409Conflict(ErrRevisionConflict.Error())
		case errors.Is(err, ErrRevisionForbidden):
			return nil, huma.Error403Forbidden(ErrRevisionForbidden.Error())
		case errors.Is(err, ErrRevisionCapacity):
			return nil, huma.Error422UnprocessableEntity(ErrRevisionCapacity.Error())
		case err != nil:
			return nil, huma.Error503ServiceUnavailable("could not save repository revisions")
		}
		// Echo the accepted generation even if a concurrent edit has since won.
		return &saveOut{CacheControl: "no-store", Body: SavedRepoRevisions{
			RevisionSaveRequest: RevisionSaveRequest{
				Repo: draft.Repo, Version: result.Version, Revisions: revisionRows(refs),
				EditToken: revisionEditToken(opts, draft.Repo, result.Version),
			},
			Scheduling: result.Scheduling, DurabilityUncertain: result.DurabilityUncertain,
		}}, nil
	})
}

func readRepoRevisions(ctx context.Context, opts Options, repo string) (uint64, map[string]string, error) {
	if opts.IsAdmin == nil || !opts.IsAdmin(ctx) {
		return 0, nil, huma.Error403Forbidden("administrator access required")
	}
	if err := phebssync.ValidateRepoName(repo); err != nil {
		return 0, nil, huma.Error400BadRequest("invalid repository name")
	}
	setAuditTarget(ctx, repo) // GET has no audit target.
	if opts.RepoRevisionsSource == nil || opts.Store == nil {
		return 0, nil, huma.Error503ServiceUnavailable("repository revisions unavailable")
	}
	if err := requireReadableRepo(ctx, opts, repo); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return 0, nil, huma.Error404NotFound("repository not found")
		}
		return 0, nil, huma.Error503ServiceUnavailable("repository revisions unavailable")
	}
	version, refs := opts.RepoRevisionsSource(repo)
	return version, refs, nil
}

func revisionRefs(repo string, revisions []RevisionMapping) (map[string]string, error) {
	refs := make(map[string]string, len(revisions))
	for _, row := range revisions {
		if _, exists := refs[row.Selector]; exists {
			return nil, huma.Error422UnprocessableEntity("each revision selector must be unique")
		}
		refs[row.Selector] = row.Ref
	}
	if len(refs) != 0 {
		if err := config.ValidateRevisionMappings(repo, refs); err != nil {
			return nil, huma.Error422UnprocessableEntity(err.Error())
		}
	}
	return refs, nil
}

func revisionFragment(repo string, refs map[string]string) (string, error) {
	if len(refs) == 0 {
		return "", nil
	}

	// Force string keys even for names like "<<", which YAML can interpret
	// as a merge directive, and encode only the supplied repository.
	quoted := func(value string) *yaml.Node {
		return &yaml.Node{Kind: yaml.ScalarNode, Style: yaml.DoubleQuotedStyle, Tag: "!!str", Value: value}
	}
	values := &yaml.Node{Kind: yaml.MappingNode}
	for _, selector := range slices.Sorted(maps.Keys(refs)) {
		values.Content = append(values.Content, quoted(selector), quoted(refs[selector]))
	}
	entry := yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{quoted(repo), values}}
	var buf strings.Builder
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&entry); err != nil {
		return "", huma.Error500InternalServerError("could not format revision preview")
	}
	return "  " + strings.ReplaceAll(strings.TrimSuffix(buf.String(), "\n"), "\n", "\n  ") + "\n", nil
}
