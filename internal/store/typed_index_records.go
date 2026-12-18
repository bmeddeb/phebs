package store

import (
	"context"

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
