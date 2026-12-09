package metering_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/metering"
	meteringv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/metering/v1"
)

func TestComputeReporter(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	rt := controltest.NewRuntime()
	clock := time.Date(2026, 12, 8, 11, 0, 30, 0, time.UTC)
	now := func() time.Time { return clock }

	// An endpoint whose current compute runs at 0.25–0.5 CU; the
	// container gets the maximum.
	ep := core.Endpoint{
		ID: "ep-busy-sun-456", ProjectID: f.project.ID, BranchID: f.child.ID, Type: core.EndpointReadWrite,
		Bounds: computeplan.Bounds{Min: 0.25, Max: 0.5}, State: core.ComputeActive, Generation: 1, ComputeID: "c-endpoint",
		CreatedAt: clock, UpdatedAt: clock,
	}
	tt := core.TimeTravelCompute{
		ComputeID: "c-tt", EndpointID: ep.ID, ProjectID: f.project.ID, BranchID: f.child.ID,
		TimelineID: f.childTL, Lsn: 1 << 24, CreatedAt: clock,
	}
	tt.RuntimeKey = core.TimeTravelRuntimeKey(ep.ID, tt.TimelineID, tt.Lsn)
	err := f.store.InTx(ctx, func(tx core.Tx) error {
		if err := tx.CreateEndpoint(ctx, &ep); err != nil {
			return err
		}
		return tx.CreateTimeTravelCompute(ctx, &tt)
	})
	if err != nil {
		t.Fatal(err)
	}
	running := func(endpointID, computeID string, started time.Time) core.ComputeInstance {
		return core.ComputeInstance{EndpointID: endpointID, ProjectID: f.project.ID, ComputeID: computeID, Phase: core.ComputePhaseRunning, StartedAt: started}
	}
	// Started 2.5 minutes ago.
	rt.Put(running(ep.ID, "c-endpoint", clock.Add(-150*time.Second)))
	// The Time Travel compute started 30 s into the last window.
	rt.Put(running(tt.RuntimeKey, "c-tt", time.Date(2026, 12, 8, 10, 59, 30, 0, time.UTC)))
	// A temporary compute without a row, a compute under another runtime
	// key claiming the endpoint's compute ID, a compute that is not running
	// and the idle endpoint of the fixture do not count.
	rt.Put(running("ep-anon-1", "c-anon", clock.Add(-time.Hour)))
	rt.Put(running("ep-other", "c-endpoint", clock.Add(-time.Hour)))
	stopped := running(f.endpoint.ID, "c-old", clock.Add(-time.Hour))
	stopped.Phase = core.ComputePhaseSucceeded
	rt.Put(stopped)

	r, err := metering.NewComputeReporter(metering.ComputeReporterConfig{Store: f.store, Runtime: rt, Lookback: 3, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	n, err := r.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Windows 10:57–10:58 (before the start), 10:58–10:59 (from 10:58:00),
	// 10:59–11:00 for the endpoint; 10:59:30–11:00 for Time Travel.
	type sample struct {
		endpoint   string
		start, end string
		value      int64
	}
	var got []sample
	for _, s := range f.store.Usage() {
		if s.Source != core.UsageSourceAutoscaler || s.Metric != core.MetricEffectiveComputeSeconds {
			t.Errorf("unexpected sample %+v", s)
		}
		if s.ProjectID != f.project.ID || s.BranchID != f.child.ID || s.EndpointID != ep.ID {
			t.Errorf("sample resolved to %s/%s/%s", s.ProjectID, s.BranchID, s.EndpointID)
		}
		got = append(got, sample{s.EndpointID, s.StartTime.Format("15:04:05"), s.At.Format("15:04:05"), s.Value})
	}
	slices.SortFunc(got, func(a, b sample) int { return strings.Compare(a.start+a.end, b.start+b.end) })
	want := []sample{
		{ep.ID, "10:58:00", "10:59:00", 30},
		{ep.ID, "10:59:00", "11:00:00", 30},
		{ep.ID, "10:59:30", "11:00:00", 15},
	}
	if n != 3 || !slices.Equal(got, want) {
		t.Fatalf("inserted %d samples %+v, want %+v", n, got, want)
	}

	// A later run repeats nothing and adds the window that closed since.
	clock = clock.Add(time.Minute)
	if n, err = r.Run(ctx); err != nil || n != 2 {
		t.Fatalf("second run: %d %v, want 2 new samples", n, err)
	}
	if got := len(f.store.Usage()); got != 5 {
		t.Fatalf("%d samples, want 5", got)
	}

	// They count as compute on the endpoint: 0.5 CU for 3 minutes plus
	// 0.5 CU for 1.5 minutes = 135 CU-seconds.
	agg, err := metering.NewAggregator(metering.AggregatorConfig{Store: f.store, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Second)
	if _, err := agg.Run(ctx); err != nil {
		t.Fatal(err)
	}
	msgs := f.store.WebhookMessages()
	if len(msgs) != 1 {
		t.Fatalf("%d messages, want 1", len(msgs))
	}
	events := decode(t, msgs[0]).GetEvents()
	if len(events) != 1 || events[0].GetMetric() != meteringv1.Metric_METRIC_COMPUTE_CU_SECONDS ||
		events[0].GetEndpointId() != ep.ID || events[0].GetValue() != 135 {
		t.Fatalf("events %v", events)
	}
}

func TestComputeReporterNothingRunning(t *testing.T) {
	f := newFixture(t)
	r, err := metering.NewComputeReporter(metering.ComputeReporterConfig{Store: f.store, Runtime: controltest.NewRuntime()})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := r.Run(context.Background()); err != nil || n != 0 {
		t.Fatalf("Run: %d %v", n, err)
	}
	if _, err := metering.NewComputeReporter(metering.ComputeReporterConfig{Store: f.store}); err == nil {
		t.Fatal("no Runtime accepted")
	}
}
