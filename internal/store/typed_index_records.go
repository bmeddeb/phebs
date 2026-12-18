package store

import (
	"context"
	"slices"

	"github.com/bmeddeb/phebs/internal/typedindex"
)

// AdmitPlanningRequest accepts operator planning input only. Execution requests
// must be derived from an admitted parent and a sealed plan.
func (i TypedIndexIntent) AdmitPlanningRequest(ctx context.Context, source typedindex.Source, profile typedindex.Profile, raw []byte) (typedindex.Admission, string, error) {
	if len(raw) > typedindex.MaxRequestBytes {
		return typedindex.Admission{}, "", typedindex.Invalid
	}
	if i.ProfileEpoch == 0 || i.RestoreRequired {
		return typedindex.Admission{}, "", typedindex.Disabled
	}
	a, err := typedindex.Admit(ctx, typedindex.Authority{
		Enabled: true, Administrator: true, Source: source,
		Profile:        typedindex.Epoch{Number: uint64(i.ProfileEpoch), Digest: i.ProfileDigest},
		UniverseDigest: i.UniverseDigest,
	}, profile, raw)
	if err != nil {
		return typedindex.Admission{}, "", err
	}
	if a.Request().Action != typedindex.Plan {
		return typedindex.Admission{}, "", typedindex.Invalid
	}
	canonical, err := typedEncode(a.Request(), typedindex.MaxRequestBytes)
	return a, canonical, err
}

// DecodeTypedPlanningRequest verifies even retained, superseded requests
// without granting them authority over the current source.
func DecodeTypedPlanningRequest(repo, root, raw string, epoch int64) (typedindex.Request, error) {
	var req typedindex.Request
	if typedDecode(raw, typedindex.MaxRequestBytes, &req) != nil || req.Action != typedindex.Plan || !typedStoredRequest(req) || typedDigest([]byte(raw)) != root || req.Source.Repository != repo {
		return typedindex.Request{}, typedindex.Invalid
	}
	source, err := TypedSourceForRepo(repo, req.Source.Incarnation, req.Source.Commit, epoch)
	if err != nil || source != req.Source {
		return typedindex.Request{}, typedindex.Invalid
	}
	return req, nil
}

// EncodeDesired records a new canonical request and clears prior cancellation.
func (i TypedIndexIntent) EncodeDesired(digest string) (string, error) {
	if !typedStoredDigest(digest) {
		return "", typedindex.Invalid
	}
	i.Desired = digest
	i.Canceled = false
	return typedEncode(i, maxTypedIntentBytes)
}

// TypedAttemptDigest scopes a durable attempt to one scheduler lease.
func TypedAttemptDigest(chunk GenerationChunk) string {
	return typedDigest([]byte(chunk.Identity + "\x00" + chunk.LeaseToken))
}

// NewTypedPreflight binds the initial stage to a claimed scheduler chunk.
func NewTypedPreflight(chunk GenerationChunk, desired string) TypedIndexAttemptRecord {
	return TypedIndexAttemptRecord{ChunkIdentity: chunk.Identity, Root: chunk.Generation, Request: desired, Lease: GenerationLeaseTokenDigest(chunk.LeaseToken), Stage: TypedPreflight, States: [5]string{"running", "pending", "pending", "pending", "pending"}}
}

// DecodeTypedAttempt checks the same stage, custody and growth invariants
// used for the SurrealDB controls.
func DecodeTypedAttempt(root, id, body string) (TypedIndexAttemptRecord, error) {
	var a TypedIndexAttemptRecord
	if !typedStoredDigest(id) || typedDecode(body, maxTypedControlBytes, &a) != nil || !validTypedAttempt(a) || a.Root != root || a.Custody != nil && a.Custody.AttemptDigest != id || a.Growth != nil && a.Growth.AttemptDigest != id {
		return TypedIndexAttemptRecord{}, typedindex.Invalid
	}
	return a, nil
}

func (a TypedIndexAttemptRecord) Encode() (string, error) {
	if !validTypedAttempt(a) {
		return "", typedindex.Invalid
	}
	return typedEncode(a, maxTypedControlBytes)
}

func (a TypedIndexAttemptRecord) Failed(reason typedindex.Refusal) (TypedIndexAttemptRecord, error) {
	if !validTypedReason(reason) {
		return TypedIndexAttemptRecord{}, typedindex.Invalid
	}
	index := typedStageIndex(a.Stage)
	if index < 0 || a.Reason != "" {
		return TypedIndexAttemptRecord{}, typedindex.Stale
	}
	a.Reason = reason
	a.States[index] = "failed"
	return a, nil
}

// TypedPlanRecord represents one immutable parent and its optional sealed
// successor. Inspection checks historical relations without live authority.
type TypedPlanRecord struct {
	Root            string
	Epoch           int64
	Body            []byte
	Plan, Successor string
	Execution       []byte
}

func (r TypedPlanRecord) RequestControl(repo string, parent bool) TypedIndexControl {
	row := TypedIndexControl{Repository: repo, Root: r.Root, ID: r.Successor, Parent: parent}
	raw := r.Execution
	if parent {
		row.ID, row.State, raw = r.Root, "live", r.Body
	}
	row.StoredKey = row.ID
	row.Body, _ = typedEncode(typedIndexRequest{Raw: string(raw), Root: r.Root, SourceEpoch: r.Epoch}, typedindex.MaxRequestBytes+1024)
	return row
}

func (r TypedPlanRecord) PlanControl(repo string) TypedIndexControl {
	body, _ := typedEncode(typedIndexPlan{Digest: r.Plan, Successor: r.Successor}, maxTypedControlBytes)
	return TypedIndexControl{Repository: repo, Root: r.Root, ID: r.Root, StoredKey: r.Root, Body: body}
}

func (r TypedPlanRecord) observation(repo, request string) typedAttemptObservation {
	o := typedAttemptObservation{Parent: []TypedIndexControl{r.RequestControl(repo, true)}}
	if r.Execution != nil {
		o.Plan = []TypedIndexControl{r.PlanControl(repo)}
		o.Successor = []TypedIndexControl{r.RequestControl(repo, false)}
	}
	o.Request = o.Parent
	if request != r.Root {
		o.Request = o.Successor
	}
	return o
}

func (r TypedPlanRecord) Validate(ctx context.Context, repo, request string) error {
	_, err := inspectTypedRequestRelations(ctx, repo, r.Root, request, r.observation(repo, request))
	return err
}

func (r TypedPlanRecord) Inspect(ctx context.Context, repo, id, raw string) (TypedIndexAttemptInspection, error) {
	a, err := DecodeTypedAttempt(r.Root, id, raw)
	if err != nil || a.Request == r.Root && a.Stage != TypedPreflight && a.Stage != TypedPlanning {
		return TypedIndexAttemptInspection{}, typedindex.Invalid
	}
	return inspectAttempt(ctx, repo, id, a, r.observation(repo, a.Request))
}

// ObserveTypedCurrent requires the completed owner and immutable publication
// binding, including when that owner belongs to an obsolete source epoch.
func ObserveTypedCurrent(repo, attempt, raw, owner string, proof TypedIndexAttemptInspection) (TypedIndexReplacement, typedindex.PublicationPointer, error) {
	out := TypedIndexReplacement{repository: repo, attempt: attempt, valid: true}
	if raw == "" && owner == "" {
		return out, out.pointer, nil
	}
	c, err := decodeTypedIndexCurrent(raw)
	p := proof.Parent
	if err != nil || proof.Stage != TypedComplete || proof.AttemptDigest != c.AttemptDigest || !typedCustodyMatches(proof.Custody, c.Pointer) ||
		p.Source.Repository != repo || p.Schema != typedindex.RequestSchema && p.Purpose != typedindex.Publish ||
		c.Pointer.Binding != (typedindex.GenerationBinding{Source: p.Source, RequestDigest: proof.RequestDigest, ProfileDigest: p.ProfileDigest, ToolsDigest: p.ToolsDigest, PlanDigest: proof.PlanDigest}) {
		return TypedIndexReplacement{}, typedindex.PublicationPointer{}, typedindex.Invalid
	}
	out.pointer = c.Pointer
	out.current = []TypedIndexControl{{Repository: repo, ID: repo, Body: raw}}
	out.owner = []TypedIndexControl{{Repository: repo, ID: c.AttemptDigest, Root: proof.PlanningDigest, Body: owner}}
	return out, c.Pointer, nil
}

func (r TypedIndexReplacement) Matches(other TypedIndexReplacement) bool {
	return r.valid && other.valid && r.attempt == other.attempt && r.repository == other.repository && r.pointer == other.pointer && slices.Equal(r.current, other.current) && slices.Equal(r.owner, other.owner)
}

func (a TypedIndexAttemptRecord) EncodeCurrent(id string, p typedindex.PublicationPointer) (string, error) {
	if !typedCustodyMatches(a.Custody, p) || a.Custody.AttemptDigest != id {
		return "", typedindex.Unprepared
	}
	return typedEncode(typedIndexCurrent{Pointer: p, AttemptDigest: id}, maxTypedControlBytes)
}

// TypedRootProtection is a read-only observation with no retirement token.
func TypedRootProtection(current, desired, running bool) TypedIndexRetirement {
	return TypedIndexRetirement{current: current, desired: desired, running: running}
}

// MatchesPlan checks the attempt fields that reference the sealed successor.
func (a TypedIndexAttemptRecord) MatchesPlan(work TypedIndexWork) bool {
	if !typedCheckRelation(a, work.Parent.Request(), work.PlanDigest) {
		return false
	}
	if a.Growth != nil && a.Growth.AttemptDigest != work.AttemptDigest {
		return false
	}
	return a.Custody == nil || a.Custody.Revision < 3 || a.Custody.PublicationRequestDigest == work.Admission.Digest() && a.Custody.PublicationPlanDigest == work.PlanDigest
}

// TypedRetentionSnapshot carries a backend's bounded observation across the
// workspace drain. It cannot authorize deletion by itself. A writer must
// repeat and validate the observation with all mutation locks held.
func TypedRetentionSnapshot(repo, root string, fence [32]byte, current, desired, running, collecting bool) TypedIndexRetirement {
	return TypedIndexRetirement{repository: repo, root: root, current: current, desired: desired, running: running, collecting: collecting, expected: map[string]any{"snapshot": fence}}
}
func (r TypedIndexRetirement) Snapshot() (string, [32]byte) {
	fence, _ := r.expected["snapshot"].([32]byte)
	return r.root, fence
}
func (r TypedIndexRetirement) CollectionSnapshot(attempts []TypedIndexControl) TypedIndexCollection {
	return TypedIndexCollection{retirement: r, observation: typedCollectionObservation{Attempts: attempts}}
}
func (c TypedIndexCollection) RetirementSnapshot() TypedIndexRetirement { return c.retirement }
func (c TypedIndexCollection) ExpirySnapshot() TypedIndexTombstoneExpiry {
	return TypedIndexTombstoneExpiry{collection: c}
}
func (e TypedIndexTombstoneExpiry) RetirementSnapshot() TypedIndexRetirement {
	return e.collection.retirement
}
