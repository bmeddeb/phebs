package extractionpublication

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/bmeddeb/phebs/internal/candidate"
)

// MaxPartitionReplayBytes bounds one optional neutral fact/read stream.
const MaxPartitionReplayBytes int64 = 4 << 20
const maxReplayRoots = 64

// ReplayExecutor re-stages neutral facts through the ordinary trusted sink.
// The optional prior bytes have already been authenticated against a sealed
// result root. Returned bytes are auxiliary cache data, bounded independently
// of authoritative evidence. A nil cache is a supported cold-execution result.
type ReplayExecutor interface {
	ExecutePartitionReplay(context.Context, candidate.DomainResultPlan, int, PartitionLease, string,
		string, []byte) (candidate.PartitionResultSpec, []byte, bool, error)
}

type ReplayRootStore interface {
	GetPartitionedExtractionReplayRoot(context.Context, string, string, string) (string, string, error)
}

type replayMember struct {
	ordinal int
	digest  string
}

type replayIndex struct {
	directory string
	members   map[string]replayMember
}

// PartitionReplay retains at most 64 validated root indexes. Filesystem hints
// grant no authority. Each cold index is checked against its immutable store
// seal before any neutral facts can be read. Lookup and eviction hold the
// mutex only for bounded map work. Source/store I/O happens outside it.
type PartitionReplay struct {
	Store   ReplayRootStore
	mu      sync.Mutex
	indexes map[string]*replayIndex
	keys    []string
	next    int
}

func replayName(ordinal int) string { return fmt.Sprintf("replay-%05d.jsonl", ordinal) }

// PartitionReplayByteLimit returns the auxiliary allowance for a validated
// partition ordinal, independently of its authoritative evidence accounting.
func PartitionReplayByteLimit(plan candidate.DomainResultPlan, ordinal int) int64 {
	return min(MaxPartitionReplayBytes, plan.Expected[ordinal].Reservation.EncodedBytes)
}

func (replay *PartitionReplay) lookup(ctx context.Context, runtime *Runtime, plan candidate.DomainResultPlan, input string) ([]byte, string) {
	pointer, err := runtime.readCurrentPointerContext(ctx, plan.Repository, plan.Domain)
	if err != nil || pointer.PlanDigest == plan.Digest {
		return nil, ""
	}
	key := plan.Repository + "\x00" + plan.Domain + "\x00" + pointer.RootDigest
	replay.mu.Lock()
	index, present := replay.indexes[key]
	replay.mu.Unlock()
	if !present {
		index, err = replay.load(ctx, runtime, pointer)
		if ctx.Err() != nil {
			return nil, ""
		}
		if err != nil {
			// One unusable root must not repeat a complete control validation
			// for every partition. A new published root selects another key.
			index = &replayIndex{}
		}
		replay.mu.Lock()
		if replay.indexes == nil {
			replay.indexes = make(map[string]*replayIndex)
		}
		if _, exists := replay.indexes[key]; !exists {
			if len(replay.keys) == maxReplayRoots {
				delete(replay.indexes, replay.keys[replay.next])
				replay.keys[replay.next] = key
				replay.next = (replay.next + 1) % maxReplayRoots
			} else {
				replay.keys = append(replay.keys, key)
			}
			replay.indexes[key] = index
		}
		replay.mu.Unlock()
	}
	member, ok := index.members[input]
	if !ok {
		return nil, ""
	}
	path := filepath.Join(index.directory, replayName(member.ordinal))
	raw, err := readBoundedContext(ctx, path, MaxPartitionReplayBytes)
	if err != nil || digest("phebs-partition-replay-v1", raw) != member.digest {
		return nil, ""
	}
	return raw, path
}

func (replay *PartitionReplay) load(ctx context.Context, runtime *Runtime, pointer Pointer) (*replayIndex, error) {
	directory := runtime.generationDirectory(pointer.Repository, pointer.GenerationDigest)
	generation, err := runtime.openGenerationContext(ctx, directory, pointer.Repository, pointer.GenerationDigest)
	if err != nil {
		return nil, err
	}
	for _, descriptor := range generation.Domains {
		if descriptor.Domain != pointer.Domain {
			continue
		}
		domain, err := runtime.openDomainPlan(directory, descriptor)
		if err != nil || domain.Plan.Digest != pointer.PlanDigest {
			return nil, errors.Join(err, ErrInvalid)
		}
		root, present, err := readDomainRoot(filepath.Join(directory, pointer.RootName), domain.Plan)
		if err != nil || !present || root.Digest != pointer.RootDigest ||
			(root.Disposition != candidate.PartitionResultSuccess && root.Disposition != candidate.PartitionResultEmpty) {
			return nil, errors.Join(err, ErrInvalid)
		}
		planDigest, rootDigest, err := replay.Store.GetPartitionedExtractionReplayRoot(ctx, pointer.Repository, pointer.Domain, domain.RunID)
		if err != nil || planDigest != pointer.PlanDigest || rootDigest != pointer.RootDigest {
			return nil, errors.Join(err, ErrStale)
		}
		index := &replayIndex{directory: filepath.Join(directory, domainKey(pointer.Domain)), members: make(map[string]replayMember)}
		for _, result := range root.Results {
			if result.Schema != candidate.PartitionResultSchemaV2 {
				continue
			}
			if _, duplicate := index.members[result.ReplayInputDigest]; duplicate {
				return nil, invalid("duplicate partition replay input")
			}
			index.members[result.ReplayInputDigest] = replayMember{
				ordinal: result.PartitionOrdinal,
				digest:  result.ReplayContentDigest,
			}
		}
		return index, nil
	}
	return nil, ErrInvalid
}

func installPartitionReplay(path string, raw []byte, priorPath string) error {
	if priorPath != "" {
		// Neutral bytes are commit-independent. Reuse their inode when possible.
		// A later reader still hashes the complete file against its sealed result.
		if err := os.Link(priorPath, path); err == nil {
			return syncDirectory(filepath.Dir(path))
		}
	}
	return writeAtomicBytes(path, raw)
}
