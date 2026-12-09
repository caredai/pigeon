package storcon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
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

	// With onto set, the fake places created timelines on safekeepers as
	// --timelines-onto-safekeepers does: the first create stores members
	// at generation 1, and every successful create answers with a freshly
	// picked list (pick), not the stored one.
	onto        bool
	pick        []uint64
	members     map[string]*TimelineLocation
	safekeepers map[uint64]Safekeeper
	locates     int
}

func newFakeStorcon(t *testing.T) (*Storage, *fakeStorcon) {
	t.Helper()
	f := &fakeStorcon{
		tenants: map[string]map[string]any{}, timelines: map[string]map[string]*fakeTimeline{}, head: 0x1000000,
		members: map[string]*TimelineLocation{}, safekeepers: map[uint64]Safekeeper{},
	}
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

// created answers a successful create: TimelineCreateResponseStorcon.
func (f *fakeStorcon) created(tenant, id string, tl *fakeTimeline) map[string]any {
	resp := f.info(tenant, id, tl)
	if !f.onto {
		resp["safekeepers"] = nil
		return resp
	}
	if _, ok := f.members[id]; !ok {
		f.members[id] = &TimelineLocation{Generation: 1, SkSet: slices.Clone(f.pick)}
	}
	var list []map[string]any
	for _, sk := range f.pick {
		list = append(list, map[string]any{"id": sk, "hostname": fmt.Sprintf("sk-%d", sk)})
	}
	resp["safekeepers"] = map[string]any{"tenant_id": tenant, "timeline_id": id, "generation": f.members[id].Generation, "safekeepers": list}
	return resp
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
	case r.Method == "GET" && len(parts) == 7 && parts[0] == "debug" && parts[6] == "locate":
		f.locates++
		loc, ok := f.members[parts[5]]
		if !ok {
			notFound()
			return
		}
		writeJSON(w, 200, loc)
	case r.Method == "GET" && len(parts) == 4 && parts[0] == "control" && parts[2] == "safekeeper":
		id, _ := strconv.ParseUint(parts[3], 10, 64)
		sk, ok := f.safekeepers[id]
		if !ok {
			notFound()
			return
		}
		writeJSON(w, 200, sk)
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
			writeJSON(w, 201, f.created(parts[2], id, got))
			return
		}
		tls[id] = want
		writeJSON(w, 201, f.created(parts[2], id, want))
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

func TestStorageTimelineSafekeepers(t *testing.T) {
	s, f := newFakeStorcon(t)
	ctx := context.Background()
	if err := s.CreateTenant(ctx, tenant, core.TenantConfig{HistoryRetention: time.Hour}); err != nil {
		t.Fatal(err)
	}
	// Without --timelines-onto-safekeepers: no safekeepers, no locate.
	root := core.TimelineSpec{ID: parent, PgVersion: 19}
	got, err := s.CreateTimeline(ctx, tenant, root)
	if err != nil || got.Safekeepers != nil || f.locates != 0 {
		t.Fatalf("%+v %v (%d locates)", got, err, f.locates)
	}

	f.onto, f.pick = true, []uint64{3, 1, 2}
	for id := uint64(1); id <= 5; id++ {
		f.safekeepers[id] = Safekeeper{ID: id, Host: fmt.Sprintf("sk-%d", id), Port: 5454, HTTPPort: 7676}
	}
	addrs := func(ids ...uint64) []core.TimelineSafekeeper {
		var out []core.TimelineSafekeeper
		for _, id := range ids {
			out = append(out, core.TimelineSafekeeper{NodeID: id, Addr: fmt.Sprintf("sk-%d:5454", id)})
		}
		return out
	}
	child := core.TimelineSpec{ID: timeline, AncestorTimelineID: parent}
	got, err = s.CreateTimeline(ctx, tenant, child)
	if err != nil || got.Safekeepers == nil || got.Safekeepers.Generation != 1 ||
		got.Safekeepers.TenantID != tenant || got.Safekeepers.TimelineID != timeline ||
		!reflect.DeepEqual(got.Safekeepers.Safekeepers, addrs(1, 2, 3)) {
		t.Fatalf("%+v %v", got.Safekeepers, err)
	}

	// A retry reports the stored membership, not the list in the answer:
	// here a migration to {2,3,4} is under way at generation 2.
	f.pick = []uint64{1, 4, 5}
	f.members[timeline.String()] = &TimelineLocation{Generation: 2, SkSet: []uint64{1, 2, 3}, NewSkSet: []uint64{2, 3, 4}}
	got, err = s.CreateTimeline(ctx, tenant, child)
	if err != nil || got.Safekeepers.Generation != 2 || !reflect.DeepEqual(got.Safekeepers.Safekeepers, addrs(1, 2, 3, 4)) {
		t.Fatalf("retry: %+v %v", got.Safekeepers, err)
	}

	// A branch-from-head retry after the head moved conflicts; it is
	// repeated at the resolved branch point, so the safekeeper step runs.
	f.head = 0x2000000
	f.members[timeline.String()] = &TimelineLocation{Generation: 3, SkSet: []uint64{2, 3, 4}}
	got, err = s.CreateTimeline(ctx, tenant, child)
	if err != nil || got.AncestorLsn != 0x1000000 || got.Safekeepers.Generation != 3 ||
		!reflect.DeepEqual(got.Safekeepers.Safekeepers, addrs(2, 3, 4)) {
		t.Fatalf("head retry: %+v %v", got, err)
	}

	// An unknown member is a retryable failure.
	delete(f.safekeepers, 4)
	_, err = s.CreateTimeline(ctx, tenant, child)
	if err == nil || errors.Is(err, core.ErrStorageRejected) || errors.Is(err, core.ErrNotFound) || errors.Is(err, core.ErrInvalidArgument) {
		t.Fatalf("unknown safekeeper: %v", err)
	}
}

func TestStorageLsnByTimestamp(t *testing.T) {
	ts := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		status  int
		resp    string
		want    core.LsnAtTime
		wantErr error
	}{
		"present": {200, `{"lsn":"0/2000028","kind":"present","valid_until":"2026-12-08T09:01:00Z"}`, core.LsnAtTime{Lsn: 0x2000028, Kind: core.LsnPresent}, nil},
		"future":  {200, `{"lsn":"0/2000028","kind":"future"}`, core.LsnAtTime{Lsn: 0x2000028, Kind: core.LsnFuture}, nil},
		"past":    {200, `{"lsn":"0/1000000","kind":"past"}`, core.LsnAtTime{Lsn: 0x1000000, Kind: core.LsnPast}, nil},
		"nodata":  {200, `{"lsn":"0/1000000","kind":"nodata"}`, core.LsnAtTime{Lsn: 0x1000000, Kind: core.LsnNoData}, nil},
		"unknown": {200, `{"lsn":"0/1000000","kind":"later"}`, core.LsnAtTime{}, core.ErrStorageUnavailable},
		"404":     {404, `{"msg":"timeline not found"}`, core.LsnAtTime{}, core.ErrNotFound},
		"400":     {400, `{"msg":"Invalid time"}`, core.LsnAtTime{}, core.ErrStorageRejected},
		"503":     {503, `{"msg":"tenant is being migrated"}`, core.LsnAtTime{}, core.ErrStorageUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			c, rec := server(t, tc.status, tc.resp)
			got, err := NewStorage(c).LsnByTimestamp(context.Background(), tenant, timeline, ts)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("%+v %v", got, err)
			}
			if rec.method != "GET" || rec.path != timelinePath(tenant, timeline)+"/get_lsn_by_timestamp" ||
				rec.query != "timestamp=2026-12-08T09%3A00%3A00Z&with_lease=true" || rec.auth != "Bearer tok" {
				t.Fatalf("%+v", rec)
			}
		})
	}
}

func TestStorageReadableLsns(t *testing.T) {
	for name, tc := range map[string]struct {
		status    int
		resp      string
		min, last pgident.Lsn
		wantErr   error
	}{
		"ok":  {200, `{"timeline_id":"` + timeline.String() + `","min_readable_lsn":"0/1000000","last_record_lsn":"0/2000028","pg_version":19}`, 0x1000000, 0x2000028, nil},
		"404": {404, `{"msg":"timeline not found"}`, 0, 0, core.ErrNotFound},
		"503": {503, `{"msg":"busy"}`, 0, 0, core.ErrStorageUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			c, rec := server(t, tc.status, tc.resp)
			low, last, err := NewStorage(c).ReadableLsns(context.Background(), tenant, timeline)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil || low != tc.min || last != tc.last {
				t.Fatalf("%s %s %v", low, last, err)
			}
			if rec.method != "GET" || rec.path != timelinePath(tenant, timeline) {
				t.Fatalf("%+v", rec)
			}
		})
	}
}

func TestStorageTimelineLogicalSize(t *testing.T) {
	for name, tc := range map[string]struct {
		status  int
		resp    string
		want    int64
		wantErr error
		anyErr  bool
	}{
		"ok":      {200, `{"timeline_id":"` + timeline.String() + `","current_logical_size":1,"current_logical_size_non_incremental":123456789,"last_record_lsn":"0/2000028","pg_version":19}`, 123456789, nil, false},
		"missing": {200, `{"timeline_id":"` + timeline.String() + `","current_logical_size":1,"current_logical_size_non_incremental":null}`, 0, nil, true},
		"404":     {404, `{"msg":"timeline not found"}`, 0, core.ErrNotFound, true},
		"500":     {500, `{"msg":"get local timeline info"}`, 0, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			c, rec := server(t, tc.status, tc.resp)
			got, err := NewStorage(c).TimelineLogicalSize(context.Background(), tenant, timeline)
			if rec.method != "GET" || rec.path != timelinePath(tenant, timeline) ||
				rec.query != "include-non-incremental-logical-size=true" {
				t.Fatalf("%+v", rec)
			}
			if tc.anyErr {
				if err == nil || (tc.wantErr != nil && !errors.Is(err, tc.wantErr)) {
					t.Fatalf("err %v, want %v", err, tc.wantErr)
				}
				if tc.wantErr == nil && (errors.Is(err, core.ErrNotFound) || errors.Is(err, core.ErrStorageRejected)) {
					t.Fatalf("err %v should be retryable", err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("%d %v", got, err)
			}
		})
	}
}

func TestStorageDeleteTimelineWithChildren(t *testing.T) {
	// storcon wraps the pageserver's 412 in a 500 (service.rs
	// tenant_timeline_delete); a direct 412 means the same.
	for _, status := range []int{500, 412} {
		c, _ := server(t, status, `{"msg":"Error deleting timeline aa22 on 1a2b on node 1: pageserver API: Precondition failed: Cannot delete timeline which has child timelines: [bb22]"}`)
		err := NewStorage(c).DeleteTimeline(context.Background(), tenant, timeline)
		if err == nil || !strings.Contains(err.Error(), "still has child timelines") ||
			errors.Is(err, core.ErrStorageRejected) || errors.Is(err, core.ErrNotFound) {
			t.Fatalf("%d: %v", status, err)
		}
	}
}

func TestStorageLeaseLsn(t *testing.T) {
	// storcon passes the pageserver's 500 through as 409 with the
	// pageserver's message (service.rs passthrough_api_error).
	below := `{"msg":"node 1 500 Internal Server Error: 500 Internal Server Error invalid lsn lease request at 0/1000028: tried to request an lsn lease for an lsn below the planned gc cutoff. requested at 0/1000028 planned gc cutoff 0/2000000"}`
	for name, tc := range map[string]struct {
		status  int
		resp    string
		wantErr error
	}{
		"ok":           {200, `null`, nil},
		"below cutoff": {409, below, core.ErrStorageRejected},
		"below 500":    {500, below, core.ErrStorageRejected},
		"404":          {404, `{"msg":"Tenant not found"}`, core.ErrNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			c, rec := server(t, tc.status, tc.resp)
			err := NewStorage(c).LeaseLsn(context.Background(), tenant, timeline, 0x1000028)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if rec.method != "POST" || rec.path != timelinePath(tenant, timeline)+"/lsn_lease" ||
				rec.body["lsn"] != "0/1000028" || rec.auth != "Bearer tok" {
				t.Fatalf("%+v", rec)
			}
		})
	}
	// Anything else, such as a shard that does not answer, is retryable.
	c, _ := server(t, 503, `{"msg":"node 1 error sending request"}`)
	err := NewStorage(c).LeaseLsn(context.Background(), tenant, timeline, 0x1000028)
	if err == nil || errors.Is(err, core.ErrStorageRejected) || errors.Is(err, core.ErrNotFound) {
		t.Fatalf("503: %v", err)
	}
}

func TestStorageDetachAncestor(t *testing.T) {
	for name, tc := range map[string]struct {
		status  int
		wantErr error
		retry   bool
	}{
		"ok":          {200, nil, false},
		"no ancestor": {409, core.ErrStorageRejected, false},
		"too many":    {400, core.ErrStorageRejected, false},
		"not found":   {404, core.ErrNotFound, false},
		"500":         {500, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			c, rec := server(t, tc.status, `{"reparented_timelines":[]}`)
			err := NewStorage(c).DetachAncestor(context.Background(), tenant, timeline)
			switch {
			case tc.retry:
				if err == nil || errors.Is(err, core.ErrStorageRejected) || errors.Is(err, core.ErrNotFound) {
					t.Fatalf("want retryable, got %v", err)
				}
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err %v, want %v", err, tc.wantErr)
				}
			case err != nil:
				t.Fatal(err)
			}
			if rec.method != "PUT" || rec.path != timelinePath(tenant, timeline)+"/detach_ancestor" ||
				rec.query != "detach_behavior=v2" || rec.auth != "Bearer tok" {
				t.Fatalf("%+v", rec)
			}
		})
	}
}

func TestStorageSetTimelineArchived(t *testing.T) {
	for name, tc := range map[string]struct {
		status  int
		wantErr error
		retry   bool
	}{
		"ok":                  {200, nil, false},
		"unarchived children": {412, core.ErrStorageRejected, false},
		"not found":           {404, core.ErrNotFound, false},
		"500":                 {500, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			c, rec := server(t, tc.status, `{}`)
			err := NewStorage(c).SetTimelineArchived(context.Background(), tenant, timeline, true)
			switch {
			case tc.retry:
				if err == nil || errors.Is(err, core.ErrStorageRejected) || errors.Is(err, core.ErrNotFound) {
					t.Fatalf("want retryable, got %v", err)
				}
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err %v, want %v", err, tc.wantErr)
				}
			case err != nil:
				t.Fatal(err)
			}
			if rec.method != "PUT" || rec.path != timelinePath(tenant, timeline)+"/archival_config" ||
				rec.body["state"] != "Archived" {
				t.Fatalf("%+v", rec)
			}
		})
	}
}
