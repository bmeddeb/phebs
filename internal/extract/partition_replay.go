package extract

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/bmeddeb/phebs/internal/candidate"
	"github.com/bmeddeb/phebs/internal/extract/sdk"
	"github.com/bmeddeb/phebs/internal/extractionpublication"
)

type partitionReplayExecution struct {
	input         string
	prior, output []byte
	reused        bool
}

func (executor *EvidencePartitionExecutor) ExecutePartitionReplay(ctx context.Context, plan candidate.DomainResultPlan,
	ordinal int, lease extractionpublication.PartitionLease, runID, input string, prior []byte,
) (candidate.PartitionResultSpec, []byte, bool, error) {
	replay := &partitionReplayExecution{input: input, prior: prior}
	result, err := executor.executePartition(ctx, plan, ordinal, lease, runID, replay)
	return result, replay.output, replay.reused, err
}

type partitionReplayEvent struct {
	Kind     string        `json:"kind"`
	Input    string        `json:"input,omitempty"`
	Path     string        `json:"path,omitempty"`
	Fact     *sdk.Fact     `json:"fact,omitempty"`
	Coverage *sdk.Coverage `json:"coverage,omitempty"`
}

type partitionReplayRecorder struct {
	buffer bytes.Buffer
	limit  int64
	failed bool
}

func (recorder *partitionReplayRecorder) append(event partitionReplayEvent) {
	if recorder.failed {
		return
	}
	raw, err := json.Marshal(event)
	if err != nil || int64(len(raw)+1) > recorder.limit-int64(recorder.buffer.Len()) {
		recorder.failed = true
		recorder.buffer = bytes.Buffer{}
		return
	}
	_, _ = recorder.buffer.Write(raw)
	_ = recorder.buffer.WriteByte('\n')
}

type replayRecordingCorpus struct {
	*verifiedCorpus
	recorder *partitionReplayRecorder
}

func (corpus replayRecordingCorpus) Read(ctx context.Context, path string) (sdk.Blob, error) {
	blob, err := corpus.verifiedCorpus.Read(ctx, path)
	if err == nil {
		corpus.recorder.append(partitionReplayEvent{Kind: "read", Path: path})
	}
	return blob, err
}

func (corpus replayRecordingCorpus) ReadSCIPIndex(ctx context.Context) (sdk.SCIPInput, error) {
	input, err := corpus.verifiedCorpus.ReadSCIPIndex(ctx)
	if err == nil {
		corpus.recorder.append(partitionReplayEvent{Kind: "typed"})
	}
	return input, err
}

func executePartitionReplay(ctx context.Context, extractor Extractor, corpus *verifiedCorpus, emit sdk.Emit,
	replay *partitionReplayExecution, limit int64,
) (sdk.Coverage, error) {
	if len(replay.prior) > 0 && int64(len(replay.prior)) <= limit {
		coverage, err := replayPartitionFacts(ctx, corpus, emit, replay.prior, replay.input)
		if err == nil {
			replay.output, replay.reused = replay.prior, true
		}
		return coverage, err
	}
	recorder := &partitionReplayRecorder{limit: limit}
	recorder.append(partitionReplayEvent{Kind: "header", Input: replay.input})
	coverage, err := callExtractor(ctx, extractor, replayRecordingCorpus{corpus, recorder}, func(fact sdk.Fact) error {
		if err := emit(fact); err != nil {
			return err
		}
		recorder.append(partitionReplayEvent{Kind: "fact", Fact: &fact})
		return nil
	})
	if err == nil {
		cachedCoverage := coverage
		cachedCoverage.Diagnostics = nil
		recorder.append(partitionReplayEvent{Kind: "coverage", Coverage: &cachedCoverage})
		if !recorder.failed {
			replay.output = recorder.buffer.Bytes()
		}
	}
	return coverage, err
}

func replayPartitionFacts(ctx context.Context, corpus *verifiedCorpus, emit sdk.Emit, raw []byte, input string) (sdk.Coverage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var header partitionReplayEvent
	if err := decoder.Decode(&header); err != nil || header.Kind != "header" || header.Input != input ||
		header.Path != "" || header.Fact != nil || header.Coverage != nil {
		return sdk.Coverage{}, errors.New("partition replay header is invalid")
	}
	var coverage sdk.Coverage
	finished := false
	for {
		if err := ctx.Err(); err != nil {
			return sdk.Coverage{}, err
		}
		var event partitionReplayEvent
		err := decoder.Decode(&event)
		if errors.Is(err, io.EOF) && finished {
			return coverage, nil
		}
		if err != nil || finished || event.Input != "" {
			return sdk.Coverage{}, errors.New("partition replay event stream is invalid")
		}
		switch {
		case event.Kind == "read" && event.Path != "" && event.Fact == nil && event.Coverage == nil:
			_, err = corpus.Read(ctx, event.Path)
		case event.Kind == "typed" && event.Path == "" && event.Fact == nil && event.Coverage == nil:
			_, err = corpus.ReadSCIPIndex(ctx)
		case event.Kind == "fact" && event.Path == "" && event.Fact != nil && event.Coverage == nil:
			err = emit(*event.Fact)
		case event.Kind == "coverage" && event.Path == "" && event.Fact == nil && event.Coverage != nil:
			coverage, finished = *event.Coverage, true
		default:
			err = errors.New("partition replay event is invalid")
		}
		if err != nil {
			return sdk.Coverage{}, err
		}
	}
}
