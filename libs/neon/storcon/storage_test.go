package storcon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

type fakeTimeline struct {
	ancestor    *pgident.TimelineID
	ancestorLsn *pgident.Lsn
	pgVersion   int
	lastRecord  pgident.Lsn
}

// fakeStorcon mimics the storage controller's tenant and timeline routes
// with the idempotency rules of neon 9df141174: tenant create and delete are
// idempotent, timeline create returns 201 for a matching repeat and 409
// otherwise (comparing the resolved start LSN), timeline delete answers 409
// for deleteBusy calls before it finishes.
type fakeStorcon struct {
	mu         sync.Mutex
	tenants    map[string]map[string]any
	timelines  map[string]map[string]*fakeTimeline
	head       pgident.Lsn
	deleteBusy int
	failWith   int
}

func newFakeStorcon(t *testing.T) (*Storage, *fakeStorcon) {
	t.Helper()
	f := &fakeStorcon{tenants: map[string]map[string]any{}, timelines: map[string]map[string]*fakeTimeline{}, head: 0x1000000}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return NewStorage(&Client{BaseURL: srv.URL}), f
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeStorcon) info(tenant, id string, tl *fakeTimeline) map[string]any {
	return map[string]any{
		"tenant_id": tenant, "timeline_id": id, "ancestor_timeline_id": tl.ancestor, "ancestor_lsn": tl.ancestorLsn,
		"last_record_lsn": tl.lastRecord, "pg_version": tl.pgVersion,
	}
}

func (f *fakeStorcon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failWith != 0 {
		writeJSON(w, f.failWith, map[string]string{"msg": "injected"})
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/") // v1 tenant [id [timeline [id]]]
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	notFound := func() { writeJSON(w, 404, map[string]string{"msg": "not found"}) }
	switch {
	case r.Method == "POST" && len(parts) == 2:
		id := body["new_tenant_id"].(string)
		if _, ok := f.tenants[id]; !ok {
			f.tenants[id], f.timelines[id] = body, map[string]*fakeTimeline{}
		}
		writeJSON(w, 201, map[string]any{"shards": []any{}})
	case r.Method == "PATCH" && len(parts) == 3 && parts[2] == "config":
		cfg, ok := f.tenants[body["tenant_id"].(string)]
		if !ok {
			notFound()
			return
		}
		cfg["pitr_interval"] = body["pitr_interval"]
		writeJSON(w, 200, map[string]any{})
	case r.Method == "DELETE" && len(parts) == 3:
		if _, ok := f.tenants[parts[2]]; !ok {
			notFound()
			return
		}
		delete(f.tenants, parts[2])
		delete(f.timelines, parts[2])
		writeJSON(w, 200, nil)
	case len(parts) >= 4 && parts[3] == "timeline":
		tls, ok := f.timelines[parts[2]]
		if !ok {
			notFound()
			return
		}
		f.timeline(w, r, parts, tls, body, notFound)
	default:
		notFound()
	}
}

func (f *fakeStorcon) timeline(w http.ResponseWriter, r *http.Request, parts []string, tls map[string]*fakeTimeline, body map[string]any, notFound func()) {
	switch {
	case r.Method == "POST" && len(parts) == 4:
		id := body["new_timeline_id"].(string)
		want := &fakeTimeline{lastRecord: f.head}
		if a, ok := body["ancestor_timeline_id"].(string); ok {
			anc, _ := pgident.ParseTimelineID(a)
			parent, ok := tls[a]
			if !ok {
				notFound()
				return
			}
			lsn := f.head
			if s, ok := body["ancestor_start_lsn"].(string); ok {
				lsn, _ = pgident.ParseLsn(s)
				if lsn > f.head {
					writeJSON(w, 406, map[string]string{"msg": "invalid start lsn"})
					return
				}
			}
			want.ancestor, want.ancestorLsn, want.pgVersion = &anc, &lsn, parent.pgVersion
		} else {
			want.pgVersion = int(body["pg_version"].(float64))
		}
		if got, ok := tls[id]; ok {
			same := got.pgVersion == want.pgVersion && (got.ancestor == nil) == (want.ancestor == nil) &&
				(got.ancestor == nil || (*got.ancestor == *want.ancestor && *got.ancestorLsn == *want.ancestorLsn))
			if !same {
				writeJSON(w, 409, map[string]string{"msg": "timeline already exists with different parameters"})
				return
			}
			writeJSON(w, 201, f.info(parts[2], id, got))
			return
		}
		tls[id] = want
		writeJSON(w, 201, f.info(parts[2], id, want))
	case r.Method == "GET" && len(parts) == 5:
		tl, ok := tls[parts[4]]
		if !ok {
			notFound()
			return
		}
		writeJSON(w, 200, f.info(parts[2], parts[4], tl))
	case r.Method == "DELETE" && len(parts) == 5:
		if _, ok := tls[parts[4]]; !ok {
			notFound()
			return
		}
		if f.deleteBusy > 0 {
			f.deleteBusy--
			writeJSON(w, 409, map[string]string{"msg": "deletion in progress"})
			return
		}
		delete(tls, parts[4])
		writeJSON(w, 200, nil)
	default:
		notFound()
	}
}

func TestStorageTenantLifecycle(t *testing.T) {
	s, f := newFakeStorcon(t)
	ctx := context.Background()
	if err := s.SetTenantConfig(ctx, tenant, core.TenantConfig{HistoryRetention: time.Hour}); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("config of a missing tenant: %v", err)
	}
	for range 2 {
		if err := s.CreateTenant(ctx, tenant, core.TenantConfig{HistoryRetention: 24 * time.Hour}); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.tenants[tenant.String()]["pitr_interval"]; got != "86400s" {
		t.Fatalf("pitr_interval %v", got)
	}
	if err := s.SetTenantConfig(ctx, tenant, core.TenantConfig{HistoryRetention: time.Hour}); err != nil {
		t.Fatal(err)
	}
	if got := f.tenants[tenant.String()]["pitr_interval"]; got != "3600s" {
		t.Fatalf("pitr_interval %v", got)
	}
	for range 2 {
		if err := s.DeleteTenant(ctx, tenant); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.tenants) != 0 {
		t.Fatal("tenant not deleted")
	}
}

func TestStorageTimelines(t *testing.T) {
	s, f := newFakeStorcon(t)
	ctx := context.Background()
	if err := s.CreateTenant(ctx, tenant, core.TenantConfig{HistoryRetention: time.Hour}); err != nil {
		t.Fatal(err)
	}
	root := core.TimelineSpec{ID: parent, PgVersion: 19}
	for range 2 {
		got, err := s.CreateTimeline(ctx, tenant, root)
		if err != nil || got.ID != parent || got.AncestorLsn != 0 {
			t.Fatalf("root: %+v %v", got, err)
		}
	}
	other := root
	other.PgVersion = 18
	if _, err := s.CreateTimeline(ctx, tenant, other); !errors.Is(err, core.ErrStorageRejected) {
		t.Fatalf("root with another pg_version: %v", err)
	}

	// Branch from head; a retry after the head moved still matches.
	child := core.TimelineSpec{ID: timeline, AncestorTimelineID: parent}
	got, err := s.CreateTimeline(ctx, tenant, child)
	if err != nil || got.AncestorLsn != 0x1000000 {
		t.Fatalf("child: %+v %v", got, err)
	}
	f.head = 0x2000000
	got, err = s.CreateTimeline(ctx, tenant, child)
	if err != nil || got.AncestorLsn != 0x1000000 {
		t.Fatalf("child retry: %+v %v", got, err)
	}
	// A retry naming another branch point does not.
	pinned := child
	pinned.AncestorLsn = 0x1800000
	if _, err := s.CreateTimeline(ctx, tenant, pinned); !errors.Is(err, core.ErrStorageRejected) {
		t.Fatalf("child at another LSN: %v", err)
	}
	// Outside the history window, an unknown ancestor.
	late := core.TimelineSpec{ID: pgident.NewTimelineID(), AncestorTimelineID: parent, AncestorLsn: 0x3000000}
	if _, err := s.CreateTimeline(ctx, tenant, late); !errors.Is(err, core.ErrStorageRejected) {
		t.Fatalf("406: %v", err)
	}
	orphan := core.TimelineSpec{ID: pgident.NewTimelineID(), AncestorTimelineID: pgident.NewTimelineID()}
	if _, err := s.CreateTimeline(ctx, tenant, orphan); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("unknown ancestor: %v", err)
	}

	// Delete: 409 while in progress is retryable, then done, then 404 is
	// success; so is a missing tenant.
	f.deleteBusy = 1
	err = s.DeleteTimeline(ctx, tenant, timeline)
	if err == nil || !IsConflict(err) || errors.Is(err, core.ErrStorageRejected) {
		t.Fatalf("busy delete: %v", err)
	}
	for range 2 {
		if err := s.DeleteTimeline(ctx, tenant, timeline); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteTimeline(ctx, pgident.NewTenantID(), timeline); err != nil {
		t.Fatal(err)
	}

	f.failWith = 503
	if _, err := s.CreateTimeline(ctx, tenant, child); !IsRetryable(err) || errors.Is(err, core.ErrStorageRejected) {
		t.Fatalf("503: %v", err)
	}
}
