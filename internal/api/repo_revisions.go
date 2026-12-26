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
}

type RevisionPreview struct {
	Repo    string `json:"repo"`
	Version uint64 `json:"version"`
	YAML    string `json:"yaml" doc:"One repository entry indented under revisions. Empty means remove this entry."`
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
		rows := make([]RevisionMapping, 0, len(refs))
		for _, selector := range slices.Sorted(maps.Keys(refs)) {
			rows = append(rows, RevisionMapping{Selector: selector, Ref: refs[selector]})
		}
		return &readOut{CacheControl: "no-store", Body: RepoRevisions{Repo: in.Repo, Version: version, Revisions: rows}}, nil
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
		fragment, err := revisionFragment(draft)
		if err != nil {
			return nil, err
		}
		return &previewOut{CacheControl: "no-store", Body: RevisionPreview{Repo: draft.Repo, Version: version, YAML: fragment}}, nil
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

func revisionFragment(draft RepoRevisions) (string, error) {
	if len(draft.Revisions) == 0 {
		return "", nil
	}
	refs := make(map[string]string, len(draft.Revisions))
	for _, row := range draft.Revisions {
		if _, exists := refs[row.Selector]; exists {
			return "", huma.Error422UnprocessableEntity("each revision selector must be unique")
		}
		refs[row.Selector] = row.Ref
	}
	if err := config.ValidateRevisionMappings(draft.Repo, refs); err != nil {
		return "", huma.Error422UnprocessableEntity(err.Error())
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
	entry := yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{quoted(draft.Repo), values}}
	var buf strings.Builder
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&entry); err != nil {
		return "", huma.Error500InternalServerError("could not format revision preview")
	}
	return "  " + strings.ReplaceAll(strings.TrimSuffix(buf.String(), "\n"), "\n", "\n  ") + "\n", nil
}
