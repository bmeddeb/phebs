package extractionpublication

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/bmeddeb/phebs/internal/store"
)

func TestPartitionTimingReportV4SupersededClass(t *testing.T) {
	report := PartitionTimingReport{
		Schema: PartitionTimingSchemaV4, Identity: "sha256:" + strings.Repeat("a", 64),
		Generation: "sha256:" + strings.Repeat("b", 64), Domain: "kafka-producer",
		Outcome: "failed", FailureClass: PartitionFailureSuperseded,
	}
	if err := ValidatePartitionTimingReport(report); err != nil {
		t.Fatalf("v4 superseded rejected: %v", err)
	}
	for name, mutate := range map[string]func(*PartitionTimingReport){
		"v3 superseded":        func(r *PartitionTimingReport) { r.Schema = PartitionTimingSchemaV3 },
		"completed superseded": func(r *PartitionTimingReport) { r.Outcome = "completed" },
		"unknown class":        func(r *PartitionTimingReport) { r.FailureClass = "stale" },
	} {
		invalid := report
		mutate(&invalid)
		if ValidatePartitionTimingReport(invalid) == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	v3 := report
	v3.Schema, v3.FailureClass = PartitionTimingSchemaV3, PartitionFailureOther
	if err := ValidatePartitionTimingReport(v3); err != nil {
		t.Fatalf("v3 other rejected: %v", err)
	}
}

func TestRuntimeClassifiesFailureAfterScheduleMovedAsSuperseded(t *testing.T) {
	plan := buildTestPlan(t, "sha256:"+strings.Repeat("3", 64), true)
	runtime, state, source, executor, _, _, domain := newRuntimeFixture(t, plan)
	var timings []PartitionTimingReport
	runtime.TimingReports = func(raw []byte) error {
		var timing PartitionTimingReport
		if err := json.Unmarshal(raw, &timing); err != nil {
			return err
		}
		timings = append(timings, timing)
		return nil
	}
	if _, err := runtime.Reconcile(t.Context(), plan.Repository, []DomainPlan{domain}); err != nil {
		t.Fatal(err)
	}
	chunk := currentChunk(t, state, plan.Repository, 0)
	chunk.Identity = "sha256:" + strings.Repeat("9", 64)
	// A newer head replaced the schedule while this attempt was in flight.
	state.mu.Lock()
	key := scheduleKey(plan.Repository, ScheduleStage)
	moved := state.current[key]
	moved.Generation = "sha256:" + strings.Repeat("e", 64)
	moved.Digest = "sha256:" + strings.Repeat("f", 64)
	state.current[key] = moved
	state.mu.Unlock()
	if err := runtime.Handle(t.Context(), chunk); !errors.Is(err, store.ErrGenerationStale) {
		t.Fatalf("superseded handle error = %v", err)
	}
	if acquired, _ := source.counts(); acquired != 0 || executor.callCount() != 0 {
		t.Fatalf("superseded attempt did content work: source %d executor %d", acquired, executor.callCount())
	}
	if len(timings) != 1 || timings[0].Schema != PartitionTimingSchemaV4 ||
		timings[0].Outcome != "failed" || timings[0].FailureClass != PartitionFailureSuperseded ||
		ValidatePartitionTimingReport(timings[0]) != nil {
		t.Fatalf("superseded timing = %+v", timings)
	}
}
