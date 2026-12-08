package storcon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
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
	if *got.AncestorTimelineID != parent || *got.AncestorLsn != 0x1696A20 || got.PgVersion != 19 {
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
