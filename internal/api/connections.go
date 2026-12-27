package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"regexp"
	"unicode/utf8"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/danielgtaylor/huma/v2"
)

const ConnectionsPath = "/api/connections"

var (
	ErrConnectionConflict = errors.New("connection configuration or preview changed")
	ErrConnectionInvalid  = errors.New("invalid connection or conflicting ownership")
	auditConnectionName   = regexp.MustCompile("^[a-z0-9-]{1,64}$")
)

// Configuration values containing credentials stay in serve. This interface
// transports only the delegated aliases, filters and repository identities.
type ConnectionAdministration interface {
	ListConnections(context.Context) (ConnectionAdmin, error)
	PreviewConnection(context.Context, ConnectionEdit) (ConnectionPreview, error)
	SaveConnection(context.Context, ConnectionEdit) (SavedConnection, error)
}

type ConnectionSource struct {
	Name            string   `json:"name"`
	Type            string   `json:"type" enum:"git,github,gitlab,gitea"`
	Target          string   `json:"target"`
	Scope           []string `json:"scope" nullable:"false"`
	Local           bool     `json:"local"`
	Authenticated   bool     `json:"authenticated"`
	ExcludeArchived bool     `json:"exclude_archived"`
	ExcludeForks    bool     `json:"exclude_forks"`
	ExcludeRepos    []string `json:"exclude_repos" nullable:"false"`
}

type ConnectionAdmin struct {
	Version        uint64                     `json:"version"`
	EditToken      string                     `json:"edit_token"`
	CleanupOrphans bool                       `json:"cleanup_orphans"`
	Sources        []ConnectionSource         `json:"sources" nullable:"false"`
	Connections    []config.ManagedConnection `json:"connections" nullable:"false"`
	YAML           string                     `json:"yaml"`
}

type ConnectionEdit struct {
	Version       uint64                   `json:"version" minimum:"1"`
	EditToken     string                   `json:"edit_token"`
	Action        string                   `json:"action" enum:"add,edit,remove"`
	Connection    config.ManagedConnection `json:"connection"`
	PreviewToken  string                   `json:"preview_token,omitempty"`
	ConfirmRemove string                   `json:"confirm_remove,omitempty"`
}

type ConnectionPreview struct {
	Version        uint64   `json:"version"`
	Name           string   `json:"name"`
	Action         string   `json:"action" enum:"add,edit,remove"`
	PreviewToken   string   `json:"preview_token"`
	Discovered     []string `json:"discovered" nullable:"false"`
	Shared         []string `json:"shared" nullable:"false"`
	Released       []string `json:"released" nullable:"false"`
	Watcher        string   `json:"watcher" enum:"start,stop,restart,unchanged"`
	CleanupOrphans bool     `json:"cleanup_orphans"`
}

type SavedConnection struct {
	Version             uint64 `json:"version"`
	Name                string `json:"name"`
	Action              string `json:"action" enum:"add,edit,remove"`
	Scheduling          string `json:"scheduling" enum:"scheduled,deferred,retiring,configured,unchanged"`
	DurabilityUncertain bool   `json:"durability_uncertain"`
}

func connectionError(err error) error {
	switch {
	case errors.Is(err, ErrConnectionConflict):
		return huma.Error409Conflict("Configuration changed or preview expired. Reload connections and preview again.")
	case errors.Is(err, ErrConnectionInvalid):
		return huma.Error422UnprocessableEntity("Check the connection name, source, filters and removal confirmation. YAML-owned connections cannot be changed.")
	default:
		return huma.Error503ServiceUnavailable("Connection operation unavailable. Check discovery and storage, then refresh connections.")
	}
}

func registerConnections(a huma.API, opts Options) {
	guard := func(c huma.Context, next func(huma.Context)) {
		c.SetHeader("Cache-Control", "no-store")
		if opts.IsAdmin == nil || !opts.IsAdmin(c.Context()) || opts.ConnectionAdmin == nil {
			_ = huma.WriteErr(a, c, http.StatusForbidden, "Connection management requires administrator access and operator opt-in.")
			return
		}
		next(c)
	}
	type listOut struct{ Body ConnectionAdmin }
	huma.Register(a, huma.Operation{OperationID: "list-connections", Method: http.MethodGet, Path: ConnectionsPath, Middlewares: huma.Middlewares{guard}},
		func(ctx context.Context, _ *struct{}) (*listOut, error) {
			out, err := opts.ConnectionAdmin.ListConnections(ctx)
			if err != nil {
				return nil, connectionError(err)
			}
			return &listOut{Body: out}, nil
		})
	registerConnectionAction(a, "preview", guard, func(ctx context.Context, edit ConnectionEdit) (ConnectionPreview, error) {
		return opts.ConnectionAdmin.PreviewConnection(ctx, edit)
	})
	registerConnectionAction(a, "save", guard, func(ctx context.Context, edit ConnectionEdit) (SavedConnection, error) {
		return opts.ConnectionAdmin.SaveConnection(ctx, edit)
	})
}

// The default validation error can quote an invalid body, including a pasted
// secret. Decode the bounded JSON here and expose only fixed diagnostics.
func registerConnectionAction[T any](a huma.API, verb string, guard func(huma.Context, func(huma.Context)), handle func(context.Context, ConnectionEdit) (T, error)) {
	type input struct {
		RawBody []byte `contentType:"application/json"`
	}
	type output struct{ Body T }
	route := ConnectionsPath + "/" + verb
	op := huma.Operation{OperationID: verb + "-connection", Method: http.MethodPost, Path: route, MaxBodyBytes: 64 << 10, SkipValidateBody: true, Middlewares: huma.Middlewares{guard}}
	registry := a.OpenAPI().Components.Schemas
	schema := registry.Schema(reflect.TypeFor[ConnectionEdit](), true, "ConnectionEdit")
	huma.Register(a, op, func(ctx context.Context, in *input) (*output, error) {
		var edit ConnectionEdit
		decoder := json.NewDecoder(bytes.NewReader(in.RawBody))
		decoder.DisallowUnknownFields()
		if !utf8.Valid(in.RawBody) || !json.Valid(in.RawBody) || decoder.Decode(&edit) != nil || edit.Version == 0 ||
			edit.EditToken == "" || !auditConnectionName.MatchString(edit.Connection.Name) ||
			(edit.Action != "add" && edit.Action != "edit" && edit.Action != "remove") {
			return nil, connectionError(ErrConnectionInvalid)
		}
		setAuditTarget(ctx, edit.Action+":"+edit.Connection.Name)
		if verb == "save" && edit.Action == "remove" && edit.ConfirmRemove != edit.Connection.Name {
			return nil, connectionError(ErrConnectionInvalid)
		}
		result, err := handle(ctx, edit)
		if err != nil {
			return nil, connectionError(err)
		}
		return &output{Body: result}, nil
	})
	// RawBody defaults to a binary OpenAPI type. Publish the actual request.
	a.OpenAPI().Paths[route].Post.RequestBody.Content["application/json"].Schema = schema
}
