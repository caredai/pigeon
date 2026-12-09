package metering_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"uuid"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/metering"
	"github.com/caredai/pigeon/libs/pgident"
	meteringv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/metering/v1"
)

// fixture is a project with a root branch, a child branch and an endpoint
// on the child.
type fixture struct {
	store               *controltest.Store
	project             core.Project
	root, child         core.Branch
	endpoint            core.Endpoint
	rootTL, childTL, tl pgident.TimelineID
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	f := fixture{store: controltest.NewStore(), rootTL: pgident.NewTimelineID(), childTL: pgident.NewTimelineID(), tl: pgident.NewTimelineID()}
	f.project = core.Project{ID: uuid.NewV7().String(), Name: "p", TenantID: pgident.NewTenantID(), PgVersion: 17, CreatedAt: now, UpdatedAt: now}
	f.root = core.Branch{ID: uuid.NewV7().String(), ProjectID: f.project.ID, Name: "main", CurrentTimelineID: f.rootTL, CreatedAt: now, UpdatedAt: now}
	f.child = core.Branch{ID: uuid.NewV7().String(), ProjectID: f.project.ID, Name: "dev", ParentID: f.root.ID, CurrentTimelineID: f.childTL, CreatedAt: now, UpdatedAt: now}
	f.endpoint = core.Endpoint{ID: "ep-quiet-moon-123", ProjectID: f.project.ID, BranchID: f.child.ID, CreatedAt: now, UpdatedAt: now}
	err := f.store.InTx(ctx, func(tx core.Tx) error {
		if err := tx.CreateProject(ctx, &f.project); err != nil {
			return err
		}
		for _, tl := range []core.Timeline{
			{ID: f.rootTL, ProjectID: f.project.ID, CreatedAt: now},
			{ID: f.childTL, ProjectID: f.project.ID, AncestorTimelineID: f.rootTL, AncestorLsn: 1 << 24, CreatedAt: now},
			// A timeline no branch points at.
			{ID: f.tl, ProjectID: f.project.ID, AncestorTimelineID: f.rootTL, AncestorLsn: 1 << 24, CreatedAt: now},
		} {
			if err := tx.CreateTimeline(ctx, &tl); err != nil {
				return err
			}
		}
		for _, b := range []*core.Branch{&f.root, &f.child} {
			if err := tx.CreateBranch(ctx, b); err != nil {
				return err
			}
		}
		return tx.CreateEndpoint(ctx, &f.endpoint)
	})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func pageserverEvent(key, metric string, tenant pgident.TenantID, tl pgident.TimelineID, at time.Time, v uint64) map[string]any {
	return map[string]any{
		"type": "absolute", "time": at, "metric": metric, "idempotency_key": key, "value": v,
		"tenant_id": tenant.String(), "timeline_id": tl.String(),
	}
}

func incremental(key, metric, endpoint string, start, stop time.Time, v uint64, extra map[string]any) map[string]any {
	e := map[string]any{
		"type": "incremental", "start_time": start, "stop_time": stop, "metric": metric,
		"idempotency_key": key, "value": v, "endpoint_id": endpoint,
	}
	for k, x := range extra {
		e[k] = x
	}
	return e
}

func body(t *testing.T, events ...map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"events": events})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParse(t *testing.T) {
	tenant, tl := pgident.NewTenantID(), pgident.NewTimelineID()
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	p, err := metering.Parse(core.UsageSourcePageserver, body(t,
		pageserverEvent("k1", core.MetricTimelineLogicalSize, tenant, tl, at, 100),
		pageserverEvent("k2", "synthetic_storage_size", tenant, tl, at, 5),
		pageserverEvent("", core.MetricTimelineLogicalSize, tenant, tl, at, 1),
		map[string]any{"type": "absolute", "time": at, "metric": core.MetricTimelineLogicalSize, "idempotency_key": "k3", "value": -1, "tenant_id": tenant.String(), "timeline_id": tl.String()},
	))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Samples) != 1 || p.Ignored != 1 || p.Invalid != 2 {
		t.Fatalf("parsed %+v", p)
	}
	s := p.Samples[0]
	if s.Tenant != tenant || s.Timeline != tl || !s.At.Equal(at) || s.Value != 100 || s.Incremental() {
		t.Fatalf("sample %+v", s)
	}

	p, err = metering.Parse(core.UsageSourceProxy, body(t,
		incremental("e", core.MetricProxyIOBytes, "ep-a", at, at.Add(time.Minute), 7, map[string]any{"direction": "egress", "branch_id": "br-x", "private_link_id": ""}),
		incremental("i", core.MetricProxyIOBytes, "ep-a", at, at.Add(time.Minute), 9, map[string]any{"direction": "ingress", "branch_id": "br-x"}),
	))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Samples) != 1 || p.Ignored != 1 || p.Samples[0].EndpointID != "ep-a" || !p.Samples[0].Incremental() {
		t.Fatalf("parsed %+v", p)
	}

	p, err = metering.Parse(core.UsageSourceAutoscaler, body(t,
		incremental("c", core.MetricEffectiveComputeSeconds, "ep-a", at, at.Add(time.Minute), 30, nil),
		incremental("a", "active_time_seconds", "ep-a", at, at.Add(time.Minute), 60, nil),
		// stop before start
		incremental("b", core.MetricEffectiveComputeSeconds, "ep-a", at, at.Add(-time.Minute), 30, nil),
	))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Samples) != 1 || p.Ignored != 1 || p.Invalid != 1 || p.Samples[0].Value != 30 {
		t.Fatalf("parsed %+v", p)
	}

	for _, bad := range []string{`[]`, `{}`, `{"events": 1}`, `nope`} {
		if _, err := metering.Parse(core.UsageSourceProxy, []byte(bad)); err == nil {
			t.Errorf("%s: parsed", bad)
		}
	}
}

// envelope is a decoded usage.batch body.
type envelope struct {
	Type      string          `json:"type"`
	Timestamp time.Time       `json:"timestamp"`
	Data      json.RawMessage `json:"data"`
}

func decode(t *testing.T, m core.WebhookMessage) *meteringv1.UsageBatch {
	t.Helper()
	var e envelope
	if err := json.Unmarshal(m.Body, &e); err != nil {
		t.Fatal(err)
	}
	if e.Type != metering.TypeUsageBatch || m.Type != e.Type || e.Timestamp.IsZero() {
		t.Fatalf("envelope %+v", e)
	}
	b := &meteringv1.UsageBatch{}
	if err := protojson.Unmarshal(e.Data, b); err != nil {
		t.Fatal(err)
	}
	if b.GetBatchId() != m.ID {
		t.Fatalf("batch %s in message %s", b.GetBatchId(), m.ID)
	}
	return b
}

func TestIngestAndAggregate(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	clock := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	in := &metering.Ingester{Store: f.store, Now: now}
	mux := http.NewServeMux()
	in.Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	post := func(path string, b []byte) int {
		t.Helper()
		res, err := http.Post(srv.URL+path, "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}

	t0 := clock.Add(-10 * time.Minute)
	ps := body(t,
		pageserverEvent("p1", core.MetricTimelineLogicalSize, f.project.TenantID, f.rootTL, t0, 1000),
		pageserverEvent("p2", core.MetricPitrHistorySinceParent, f.project.TenantID, f.rootTL, t0, 300),
		pageserverEvent("p3", core.MetricTimelineLogicalSize, f.project.TenantID, f.childTL, t0, 1200),
		pageserverEvent("p4", core.MetricWrittenSizeSinceParent, f.project.TenantID, f.childTL, t0, 200),
		pageserverEvent("p5", core.MetricWrittenSizeSinceParent, f.project.TenantID, f.tl, t0, 50),
		// A later report of the root's size wins.
		pageserverEvent("p6", core.MetricTimelineLogicalSize, f.project.TenantID, f.rootTL, t0.Add(time.Minute), 1100),
		// A tenant Pigeon does not know.
		pageserverEvent("p7", core.MetricTimelineLogicalSize, pgident.NewTenantID(), f.rootTL, t0, 1),
	)
	if code := post(metering.PathPageserver, ps); code != http.StatusOK {
		t.Fatalf("pageserver push: %d", code)
	}
	// A repeated push stores nothing new.
	if code := post(metering.PathPageserver, ps); code != http.StatusOK {
		t.Fatalf("repeated pageserver push: %d", code)
	}
	if code := post(metering.PathProxy, body(t,
		incremental("x1", core.MetricProxyIOBytes, f.endpoint.ID, t0, t0.Add(time.Minute), 4096, map[string]any{"direction": "egress"}),
		incremental("x2", core.MetricProxyIOBytes, f.endpoint.ID, t0.Add(time.Minute), t0.Add(2*time.Minute), 1024, map[string]any{"direction": "egress"}),
		incremental("x3", core.MetricProxyIOBytes, "ep-unknown", t0, t0.Add(time.Minute), 1, map[string]any{"direction": "egress"}),
	)); code != http.StatusOK {
		t.Fatalf("proxy push: %d", code)
	}
	if code := post(metering.PathAutoscaler, body(t,
		incremental("c1", core.MetricEffectiveComputeSeconds, f.endpoint.ID, t0, t0.Add(time.Minute), 15, nil),
		// A Time Travel compute counts on its endpoint.
		incremental("c2", core.MetricEffectiveComputeSeconds, f.endpoint.ID+"-tt-0123456789ab", t0, t0.Add(time.Minute), 30, nil),
	)); code != http.StatusOK {
		t.Fatalf("autoscaler push: %d", code)
	}
	if code := post(metering.PathProxy, []byte(`{"nope": 1}`)); code != http.StatusBadRequest {
		t.Fatalf("bad push: %d", code)
	}
	if got := len(f.store.Usage()); got != 10 {
		t.Fatalf("%d samples stored, want 10", got)
	}

	agg, err := metering.NewAggregator(metering.AggregatorConfig{Store: f.store, Now: now, BatchSize: 4})
	if err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Second)
	if _, err := agg.Run(ctx); err != nil {
		t.Fatal(err)
	}
	msgs := f.store.WebhookMessages()
	// BatchSize 4 splits the 10 samples into three transactions.
	if len(msgs) != 3 {
		t.Fatalf("%d messages, want 3", len(msgs))
	}
	type key struct {
		metric           meteringv1.Metric
		branch, endpoint string
		timeline         string
	}
	totals := map[key]float64{}
	latest := map[key]time.Time{}
	for _, m := range msgs {
		b := decode(t, m)
		if b.GetProjectId() != f.project.ID {
			t.Fatalf("project %s", b.GetProjectId())
		}
		for _, e := range b.GetEvents() {
			k := key{e.GetMetric(), e.GetBranchId(), e.GetEndpointId(), e.GetTimelineId()}
			if e.HasStartTime() {
				totals[k] += e.GetValue()
			} else if at := e.GetEndTime().AsTime(); !at.Before(latest[k]) {
				latest[k], totals[k] = at, e.GetValue()
			}
		}
	}
	want := map[key]float64{
		{meteringv1.Metric_METRIC_ROOT_STORAGE_BYTES, f.root.ID, "", f.rootTL.String()}:    1100,
		{meteringv1.Metric_METRIC_HISTORY_BYTES, f.root.ID, "", f.rootTL.String()}:         300,
		{meteringv1.Metric_METRIC_CHILD_STORAGE_BYTES, f.child.ID, "", f.childTL.String()}: 200,
		{meteringv1.Metric_METRIC_CHILD_STORAGE_BYTES, "", "", f.tl.String()}:              50,
		{meteringv1.Metric_METRIC_DATA_TRANSFER_BYTES, f.child.ID, f.endpoint.ID, ""}:      5120,
		{meteringv1.Metric_METRIC_COMPUTE_CU_SECONDS, f.child.ID, f.endpoint.ID, ""}:       45,
	}
	// The root's two logical sizes may land in different transactions;
	// the later one wins either way.
	if fmt.Sprint(totals) != fmt.Sprint(want) {
		t.Fatalf("usage\n got %v\nwant %v", totals, want)
	}

	// Nothing is counted twice.
	clock = clock.Add(time.Minute)
	if n, err := agg.Run(ctx); err != nil || n != 0 {
		t.Fatalf("second run: %d, %v", n, err)
	}
	// The retention purges counted samples and finished messages.
	err = f.store.InTx(ctx, func(tx core.Tx) error {
		for _, m := range msgs {
			if err := tx.RecordWebhookAttempt(ctx, core.WebhookAttempt{ID: m.ID, At: clock}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(metering.DefaultRetention + time.Minute)
	if _, err := agg.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.store.Usage()) != 0 || len(f.store.WebhookMessages()) != 0 {
		t.Fatalf("after retention: %d samples, %d messages", len(f.store.Usage()), len(f.store.WebhookMessages()))
	}
}

// TestAggregateSnapshotStorage: each batch of a project carries one
// SNAPSHOT_STORAGE_BYTES gauge per live snapshot with a known size; a
// project without other usage in the run gets no batch.
func TestAggregateSnapshotStorage(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	clock := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
	// Another project with a root branch, in the same store.
	other := core.Project{ID: uuid.NewV7().String(), Name: "q", TenantID: pgident.NewTenantID(), PgVersion: 17, CreatedAt: clock, UpdatedAt: clock}
	otherTL := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: other.ID, CreatedAt: clock}
	otherRoot := core.Branch{ID: uuid.NewV7().String(), ProjectID: other.ID, Name: "main", CurrentTimelineID: otherTL.ID, CreatedAt: clock, UpdatedAt: clock}
	if err := f.store.InTx(ctx, func(tx core.Tx) error {
		if err := tx.CreateProject(ctx, &other); err != nil {
			return err
		}
		if err := tx.CreateTimeline(ctx, &otherTL); err != nil {
			return err
		}
		return tx.CreateBranch(ctx, &otherRoot)
	}); err != nil {
		t.Fatal(err)
	}
	snapshot := func(root core.Branch, name string, size int64, deleted bool) core.Snapshot {
		t.Helper()
		tl := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: root.ProjectID, AncestorTimelineID: root.CurrentTimelineID, AncestorLsn: 1 << 24, CreatedAt: clock}
		op := core.Operation{
			ID: uuid.NewV7().String(), ProjectID: root.ProjectID, BranchID: root.ID, Action: core.ActionCreateSnapshot,
			Status: core.OperationScheduling, CreatedAt: clock, UpdatedAt: clock,
		}
		sn := core.Snapshot{
			ID: uuid.NewV7().String(), ProjectID: root.ProjectID, Name: name, SourceBranchID: root.ID,
			TimelineID: tl.ID, OperationID: op.ID, CreatedAt: clock, UpdatedAt: clock,
		}
		err := f.store.InTx(ctx, func(tx core.Tx) error {
			if err := tx.CreateTimeline(ctx, &tl); err != nil {
				return err
			}
			if err := tx.CreateOperation(ctx, &op); err != nil {
				return err
			}
			if err := tx.CreateSnapshot(ctx, &sn); err != nil {
				return err
			}
			if size >= 0 {
				if err := tx.SetSnapshotLogicalSize(ctx, sn.ID, size); err != nil {
					return err
				}
			}
			if deleted {
				return tx.SoftDeleteSnapshot(ctx, sn.ID, "", clock)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return sn
	}
	known := snapshot(f.root, "known", 7<<30, false)
	snapshot(f.root, "unknown", -1, false)
	snapshot(f.root, "deleted", 1<<30, true)
	// The other project has a snapshot but no usage in the run.
	snapshot(otherRoot, "idle", 3<<30, false)

	err := f.store.InTx(ctx, func(tx core.Tx) error {
		_, err := tx.InsertUsageSamples(ctx, []core.UsageSample{{
			Source: core.UsageSourcePageserver, IdempotencyKey: "s1", Metric: core.MetricTimelineLogicalSize,
			Tenant: f.project.TenantID, Timeline: f.rootTL, At: clock.Add(-time.Minute), Value: 1000,
		}}, clock)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Second)
	agg, err := metering.NewAggregator(metering.AggregatorConfig{Store: f.store, Now: func() time.Time { return clock }})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := agg.Run(ctx); err != nil || n != 1 {
		t.Fatalf("run: %d %v", n, err)
	}
	msgs := f.store.WebhookMessages()
	if len(msgs) != 1 {
		t.Fatalf("%d messages, want 1", len(msgs))
	}
	b := decode(t, msgs[0])
	if b.GetProjectId() != f.project.ID {
		t.Fatalf("project %s", b.GetProjectId())
	}
	ev := b.GetEvents()
	if len(ev) != 2 || ev[0].GetMetric() != meteringv1.Metric_METRIC_ROOT_STORAGE_BYTES {
		t.Fatalf("events %v", ev)
	}
	s := ev[1]
	if s.GetMetric() != meteringv1.Metric_METRIC_SNAPSHOT_STORAGE_BYTES || s.GetValue() != 7<<30 ||
		s.GetSnapshotId() != known.ID || s.GetTimelineId() != known.TimelineID.String() || s.HasBranchId() ||
		s.HasStartTime() || !s.GetEndTime().AsTime().Equal(clock) {
		t.Fatalf("snapshot event %v", s)
	}
}

func TestAggregateChildWithoutLogicalSize(t *testing.T) {
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	tl := pgident.NewTimelineID()
	got := metering.Aggregate([]core.UsageSample{
		{ID: 1, ProjectID: "p", BranchID: "b", Timeline: tl, Metric: core.MetricWrittenSizeSinceParent, At: at, Value: 10},
		{ID: 2, ProjectID: "p", BranchID: "b", Timeline: tl, Metric: core.MetricTimelineLogicalSize, At: at.Add(time.Second), Value: 4},
	})
	ev := got["p"]
	if len(ev) != 1 || ev[0].GetMetric() != meteringv1.Metric_METRIC_CHILD_STORAGE_BYTES || ev[0].GetValue() != 4 ||
		!ev[0].GetEndTime().AsTime().Equal(at.Add(time.Second)) || ev[0].HasStartTime() {
		t.Fatalf("events %v", ev)
	}
	if !strings.Contains(protojson.Format(ev[0]), `"timelineId"`) {
		t.Fatal("no timeline")
	}
}

func TestMaintenanceScheduledMessage(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	start := time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)
	m, err := metering.MaintenanceScheduledMessage("p1", start, start.Add(time.Hour), []string{"ep-a", "ep-b"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if m.Type != metering.TypeMaintenanceScheduled || m.ID == "" || !m.CreatedAt.Equal(now) {
		t.Fatalf("message %+v", m)
	}
	var e struct {
		Type      string          `json:"type"`
		Timestamp time.Time       `json:"timestamp"`
		Data      json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(m.Body, &e); err != nil {
		t.Fatal(err)
	}
	d := &meteringv1.MaintenanceScheduled{}
	if err := protojson.Unmarshal(e.Data, d); err != nil {
		t.Fatal(err)
	}
	if e.Type != "maintenance.scheduled" || !e.Timestamp.Equal(now) || d.GetProjectId() != "p1" ||
		!d.GetScheduledFor().AsTime().Equal(start) || !d.GetEndTime().AsTime().Equal(start.Add(time.Hour)) ||
		len(d.GetEndpointIds()) != 2 || d.GetEndpointIds()[1] != "ep-b" {
		t.Fatalf("envelope %s", m.Body)
	}
}

func TestMaintenanceCancelledMessage(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	start := time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)
	m, err := metering.MaintenanceCancelledMessage("p1", start, meteringv1.MaintenanceCancelled_REASON_NOT_NEEDED, now)
	if err != nil {
		t.Fatal(err)
	}
	if m.Type != metering.TypeMaintenanceCancelled || m.ID == "" || !m.CreatedAt.Equal(now) {
		t.Fatalf("message %+v", m)
	}
	var e struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(m.Body, &e); err != nil {
		t.Fatal(err)
	}
	d := &meteringv1.MaintenanceCancelled{}
	if err := protojson.Unmarshal(e.Data, d); err != nil {
		t.Fatal(err)
	}
	if e.Type != metering.TypeMaintenanceCancelled || d.GetProjectId() != "p1" || !d.GetScheduledFor().AsTime().Equal(start) ||
		d.GetReason() != meteringv1.MaintenanceCancelled_REASON_NOT_NEEDED {
		t.Fatalf("payload %s", m.Body)
	}
}
