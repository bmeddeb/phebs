// Package p6a is a bounded comparison of whole-repository workers and a
// standalone server. The production server does not import it.
package p6a

import (
	"context"

	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/store"
)

// Grant names one immutable build attempt. Epoch changes on reassignment,
// Lease changes on every new attempt including an update on the same owner.
type Grant struct {
	Repo, Owner, Incarnation, Lease string
	Epoch                           uint64
}

// Source is a coordinator-approved immutable input. Workers only open
// preconfigured mirrors by name. Pin each Git ref to its expected commit.
type Source struct {
	Repo, Head                   string
	IsFork, IsArchived, IsPublic bool
	Refs                         map[string]string // selector -> full ref
	Commits                      map[string]string // selector -> commit
	Catalog                      []byte            // optional service catalog fixture
}

type BuildRequest struct {
	Grant     Grant
	Source    Source
	Previous  *Publication
	Partition *monoInput `json:",omitempty"`
}

type Publication struct {
	IsFork, IsArchived, IsPublic bool
	Grant                        Grant
	Head                         string
	Revisions                    []store.IndexedRevision
	Digest                       string
	Bytes                        int64
	CopiedBytes                  int64
	Partition                    *monoReceipt `json:",omitempty"`
}

type Query struct {
	Targets    []Publication
	Scope      search.ScopeSelector
	Expression string
	Options    search.Options
	Paths      []string `json:",omitempty"`
}

// A batch acknowledges one target, even if the expression had no matches.
type Batch struct {
	Target Publication
	Result search.Result
	Scores []float64
}

// Peer is implemented by the worker and its authenticated remote client.
// A successful Search requires a clean end of stream as well as one batch
// for every target. A failed callback cancels any remaining work.
type Peer interface {
	Ping(context.Context) error
	Build(context.Context, BuildRequest) (Publication, error)
	Search(context.Context, Query, func(Batch) error) error
	Drop(context.Context, Grant) error
}

func (p Publication) flags(fork, archived, public bool) bool {
	return p.IsFork == fork && p.IsArchived == archived && p.IsPublic == public
}
