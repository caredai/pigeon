package app

import (
	"context"
	"errors"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/caredai/pigeon/libs/core"
)

func TestOperationMetrics(t *testing.T) {
	ctx := context.Background()
	reader := sdkmetric.NewManualReader()
	m, err := newOperationMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	if err != nil {
		t.Fatal(err)
	}
	created := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	op := core.Operation{ID: "op", ProjectID: "p", Action: core.ActionStartCompute, Status: core.OperationScheduling, CreatedAt: created, UpdatedAt: created}
	_ = m.onCreated(ctx, nil, op)
	op.Status, op.UpdatedAt = core.OperationRunning, created.Add(time.Second)
	_ = m.onStatus(ctx, nil, op) // not final: not counted
	op.Status, op.UpdatedAt = core.OperationFinished, created.Add(3*time.Second)
	_ = m.onStatus(ctx, nil, op)

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &rm); err != nil {
		t.Fatal(err)
	}
	got := map[string]metricdata.Aggregation{}
	for _, sm := range rm.ScopeMetrics {
		for _, x := range sm.Metrics {
			got[x.Name] = x.Data
		}
	}
	if s := got["pigeon.operations.created"].(metricdata.Sum[int64]); len(s.DataPoints) != 1 || s.DataPoints[0].Value != 1 {
		t.Fatalf("created %+v", s)
	}
	ended := got["pigeon.operations.ended"].(metricdata.Sum[int64])
	if len(ended.DataPoints) != 1 || ended.DataPoints[0].Value != 1 {
		t.Fatalf("ended %+v", ended)
	}
	if v, _ := ended.DataPoints[0].Attributes.Value("pigeon.operation.status"); v.AsString() != "finished" {
		t.Fatalf("status attribute %v", ended.DataPoints[0].Attributes.ToSlice())
	}
	h := got["pigeon.operation.duration"].(metricdata.Histogram[float64])
	if len(h.DataPoints) != 1 || h.DataPoints[0].Count != 1 || h.DataPoints[0].Sum != 3 {
		t.Fatalf("duration %+v", h)
	}
}

func TestChainOperationHooks(t *testing.T) {
	if chainOperationHooks(nil, nil) != nil {
		t.Fatal("chain of nils")
	}
	var calls []int
	boom := errors.New("boom")
	h := chainOperationHooks(
		func(context.Context, core.Tx, core.Operation) error { calls = append(calls, 1); return nil },
		nil,
		func(context.Context, core.Tx, core.Operation) error { calls = append(calls, 2); return boom },
		func(context.Context, core.Tx, core.Operation) error { calls = append(calls, 3); return nil },
	)
	if err := h(context.Background(), nil, core.Operation{}); !errors.Is(err, boom) || len(calls) != 2 {
		t.Fatalf("%v %v", err, calls)
	}
}
