package storcon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/pgident"
)

type staticTokens string

func (s staticTokens) Token(context.Context, Scope) (string, error) { return string(s), nil }

type recorded struct {
	method, path, query, auth string
	body                      map[string]any
}

func server(t *testing.T, status int, resp string) (*Client, *recorded) {
	t.Helper()
	rec := &recorded{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.method, rec.path, rec.query, rec.auth = r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			if err := json.Unmarshal(b, &rec.body); err != nil {
				t.Errorf("body: %v", err)
			}
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, resp)
	}))
	t.Cleanup(srv.Close)
	return &Client{BaseURL: srv.URL, Tokens: staticTokens("tok")}, rec
}

var (
	tenant, _   = pgident.ParseTenantID("1a2b3344556677881122334455667788")
	timeline, _ = pgident.ParseTimelineID("aa223344556677881122334455667788")
	parent, _   = pgident.ParseTimelineID("bb223344556677881122334455667788")
)

func TestCreateTenant(t *testing.T) {
	c, rec := server(t, 201, `{"shards":[{"shard_id":"1a2b3344556677881122334455667788","node_id":1,"generation":1}]}`)
	pitr := 24 * time.Hour
	resp, err := c.CreateTenant(context.Background(), tenant, TenantConfig{PitrInterval: &pitr})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"new_tenant_id": tenant.String(), "pitr_interval": "86400s"}
	if rec.method != "POST" || rec.path != "/v1/tenant" || rec.auth != "Bearer tok" || !reflect.DeepEqual(rec.body, want) {
		t.Fatalf("%+v", rec)
	}
	if len(resp.Shards) != 1 || resp.Shards[0].NodeID != 1 {
		t.Fatalf("%+v", resp)
	}
}

func TestPatchTenantConfig(t *testing.T) {
	c, rec := server(t, 200, `{}`)
	d := 7 * 24 * time.Hour
	if err := c.PatchTenantConfig(context.Background(), tenant, TenantConfig{PitrInterval: &d}); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"tenant_id": tenant.String(), "pitr_interval": "604800s"}
	if rec.method != "PATCH" || rec.path != "/v1/tenant/config" || !reflect.DeepEqual(rec.body, want) {
		t.Fatalf("%+v", rec)
	}
}

func TestCreateTimeline(t *testing.T) {
	info := `{"tenant_id":"1a2b3344556677881122334455667788","timeline_id":"aa223344556677881122334455667788",
		"ancestor_timeline_id":"bb223344556677881122334455667788","ancestor_lsn":"0/1696A20",
		"last_record_lsn":"0/1696A20","min_readable_lsn":"0/1696A20","pg_version":19,"extra":1}`
	c, rec := server(t, 201, info)
	got, err := c.CreateTimeline(context.Background(), tenant, CreateTimelineRequest{
		NewTimelineID: timeline, AncestorTimelineID: parent, AncestorStartLsn: 0x1696A20, PgVersion: 19,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"new_timeline_id": timeline.String(), "ancestor_timeline_id": parent.String(), "ancestor_start_lsn": "0/1696A20",
	}
	if rec.path != "/v1/tenant/"+tenant.String()+"/timeline" || !reflect.DeepEqual(rec.body, want) {
		t.Fatalf("%+v", rec)
	}
	if *got.AncestorTimelineID != parent || *got.AncestorLsn != 0x1696A20 || got.PgVersion != 19 || got.Safekeepers != nil {
		t.Fatalf("%+v", got)
	}

	// TimelineCreateResponseStorcon with --timelines-onto-safekeepers.
	c, _ = server(t, 201, strings.TrimSuffix(info, "}")+`,"safekeepers":{"tenant_id":"1a2b3344556677881122334455667788",
		"timeline_id":"aa223344556677881122334455667788","generation":1,"safekeepers":[{"id":1,"hostname":"sk-1"},{"id":2,"hostname":"sk-2"}]}}`)
	got, err = c.CreateTimeline(context.Background(), tenant, CreateTimelineRequest{NewTimelineID: timeline, AncestorTimelineID: parent})
	if err != nil {
		t.Fatal(err)
	}
	if got.Safekeepers == nil || got.Safekeepers.Generation != 1 ||
		!reflect.DeepEqual(got.Safekeepers.Safekeepers, []SafekeeperHostname{{1, "sk-1"}, {2, "sk-2"}}) || *got.AncestorLsn != 0x1696A20 {
		t.Fatalf("%+v", got)
	}

	c, rec = server(t, 201, info)
	if _, err := c.CreateTimeline(context.Background(), tenant, CreateTimelineRequest{NewTimelineID: timeline, PgVersion: 19}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rec.body, map[string]any{"new_timeline_id": timeline.String(), "pg_version": float64(19)}) {
		t.Fatalf("bootstrap body %v", rec.body)
	}
	if _, err := c.CreateTimeline(context.Background(), tenant, CreateTimelineRequest{NewTimelineID: timeline}); err == nil {
		t.Fatal("bootstrap without pg_version")
	}
}

func TestArchivalAndLsnByTimestamp(t *testing.T) {
	c, rec := server(t, 200, ``)
	if err := c.SetArchived(context.Background(), tenant, timeline, true); err != nil {
		t.Fatal(err)
	}
	if rec.method != "PUT" || rec.path != timelinePath(tenant, timeline)+"/archival_config" || rec.body["state"] != "Archived" {
		t.Fatalf("%+v", rec)
	}

	c, rec = server(t, 200, `{"lsn":"0/2000028","kind":"present","valid_until":"2026-12-07T12:10:00.000Z"}`)
	ts := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	r, err := c.GetLsnByTimestamp(context.Background(), tenant, timeline, ts, true)
	if err != nil {
		t.Fatal(err)
	}
	if rec.query != "timestamp=2026-12-07T12%3A00%3A00Z&with_lease=true" {
		t.Fatalf("query %q", rec.query)
	}
	if r.Lsn != 0x2000028 || !r.InHistory() || r.ValidUntil == nil {
		t.Fatalf("%+v", r)
	}
}

func TestErrors(t *testing.T) {
	c, _ := server(t, 423, `{"msg":"tenant is being migrated"}`)
	err := c.DeleteTimeline(context.Background(), tenant, timeline)
	if !IsRetryable(err) || IsNotFound(err) {
		t.Fatalf("%v", err)
	}
	var e *Error
	if !errors.As(err, &e) || e.Msg != "tenant is being migrated" {
		t.Fatal(e.Msg)
	}
	c, _ = server(t, 409, `not json`)
	if err := c.DetachAncestor(context.Background(), tenant, timeline); !IsConflict(err) || IsRetryable(err) {
		t.Fatalf("%v", err)
	}
}

func TestGetTimelineAndNode(t *testing.T) {
	c, rec := server(t, 200, `{"tenant_id":"1a2b3344556677881122334455667788","timeline_id":"aa223344556677881122334455667788",
		"ancestor_timeline_id":null,"ancestor_lsn":null,"last_record_lsn":"0/1696A20","pg_version":19}`)
	info, err := c.GetTimeline(context.Background(), tenant, timeline)
	if err != nil {
		t.Fatal(err)
	}
	if rec.method != "GET" || rec.path != timelinePath(tenant, timeline) || info.AncestorTimelineID != nil || info.LastRecordLsn != 0x1696A20 {
		t.Fatalf("%+v %+v", rec, info)
	}

	var scope Scope
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/control/v1/node/7" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"id":7,"availability":"Active","scheduling":"Active","availability_zone_id":"az-1",
			"listen_http_addr":"ps-7","listen_http_port":9898,"listen_pg_addr":"ps-7","listen_pg_port":6400}`)
	}))
	t.Cleanup(srv.Close)
	c = &Client{BaseURL: srv.URL, Tokens: scopeRecorder{&scope}}
	n, err := c.GetNode(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if scope != ScopeInfra || *n != (Node{ID: 7, AvailabilityZoneID: "az-1", ListenPgAddr: "ps-7", ListenPgPort: 6400, ListenHTTPAddr: "ps-7", ListenHTTPPort: 9898}) {
		t.Fatalf("%s %+v", scope, n)
	}
}

func TestGetSafekeeper(t *testing.T) {
	var scope Scope
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/control/v1/safekeeper/3" {
			http.NotFound(w, r)
			return
		}
		// SafekeeperDescribeResponse as storage_controller encodes it.
		_, _ = io.WriteString(w, `{"id":3,"region_id":"local","version":1,"host":"sk-3","port":5454,"http_port":7676,
			"https_port":null,"availability_zone_id":"az-1","scheduling_policy":"active"}`)
	}))
	t.Cleanup(srv.Close)
	c := &Client{BaseURL: srv.URL, Tokens: scopeRecorder{&scope}}
	sk, err := c.GetSafekeeper(context.Background(), 3)
	if err != nil {
		t.Fatal(err)
	}
	if scope != ScopeInfra || *sk != (Safekeeper{ID: 3, Host: "sk-3", Port: 5454, HTTPPort: 7676, AvailabilityZoneID: "az-1"}) {
		t.Fatalf("%s %+v", scope, sk)
	}
	if _, err := c.GetSafekeeper(context.Background(), 4); err == nil {
		t.Fatal("unknown safekeeper")
	}
}

func TestLocateTimeline(t *testing.T) {
	var scope Scope
	path := "/debug/v1/tenant/" + tenant.String() + "/timeline/" + timeline.String() + "/locate"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		// TimelineLocateResponse as storage_controller encodes it.
		_, _ = io.WriteString(w, `{"generation":3,"sk_set":[1,2,3],"new_sk_set":[2,3,4]}`)
	}))
	t.Cleanup(srv.Close)
	c := &Client{BaseURL: srv.URL, Tokens: scopeRecorder{&scope}}
	loc, err := c.LocateTimeline(context.Background(), tenant, timeline)
	if err != nil {
		t.Fatal(err)
	}
	if scope != ScopeAdmin || !reflect.DeepEqual(*loc, TimelineLocation{Generation: 3, SkSet: []uint64{1, 2, 3}, NewSkSet: []uint64{2, 3, 4}}) {
		t.Fatalf("%s %+v", scope, loc)
	}
	if _, err := c.LocateTimeline(context.Background(), tenant, parent); !IsNotFound(err) {
		t.Fatalf("unmanaged timeline: %v", err)
	}
}

func TestSafekeeperAddr(t *testing.T) {
	if a, err := SafekeeperAddr(&Safekeeper{ID: 1, Host: "sk-1", Port: 5454}); err != nil || a != "sk-1:5454" {
		t.Fatalf("%q %v", a, err)
	}
	if a, err := SafekeeperAddr(&Safekeeper{ID: 1, Host: "fd00::1", Port: 5454}); err != nil || a != "[fd00::1]:5454" {
		t.Fatalf("%q %v", a, err)
	}
	for _, sk := range []Safekeeper{{ID: 1, Port: 5454}, {ID: 1, Host: "sk-1"}, {ID: 1, Host: "sk-1", Port: 70000}} {
		if _, err := SafekeeperAddr(&sk); err == nil {
			t.Fatalf("%+v", sk)
		}
	}
}

type scopeRecorder struct{ last *Scope }

func (s scopeRecorder) Token(_ context.Context, scope Scope) (string, error) {
	*s.last = scope
	return "tok", nil
}
