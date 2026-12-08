package cplane

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"testing"
)

func TestParseWakeCompute(t *testing.T) {
	q, _ := url.ParseQuery("session_id=s&application_name=psql&endpointish=ep-a-1-pooler&options%5Blsn%5D=0%2F16B5A50&options%5Bendpoint_type%5D=read_write")
	r, err := ParseWakeComputeRequest(q)
	if err != nil {
		t.Fatal(err)
	}
	if r.Endpointish != "ep-a-1-pooler" || r.Options["lsn"] != "0/16B5A50" || r.Options["endpoint_type"] != "read_write" || len(r.Options) != 2 {
		t.Errorf("got %+v", r)
	}
	if _, err := ParseWakeComputeRequest(url.Values{"endpointish": {"e"}, "options[x": {"1"}}); err == nil {
		t.Error("malformed option accepted")
	}
	if _, err := ParseAccessControlRequest(url.Values{"endpointish": {"e"}}); err == nil {
		t.Error("missing role accepted")
	}
}

func TestErrorBody(t *testing.T) {
	rec := httptest.NewRecorder()
	NewError(http.StatusLocked, ReasonRunningOperations, "endpoint is starting", "").Write(rec)
	if rec.Code != http.StatusLocked {
		t.Errorf("status %d", rec.Code)
	}
	var m struct {
		Error  string `json:"error"`
		Status struct {
			Details struct {
				ErrorInfo struct{ Reason string } `json:"error_info"`
			} `json:"details"`
		} `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m.Error != "endpoint is starting" || m.Status.Details.ErrorInfo.Reason != "RUNNING_OPERATIONS" {
		t.Errorf("body %s", rec.Body)
	}
	if !ReasonRunningOperations.Retryable() || ReasonEndpointDisabled.Retryable() || !ReasonEndpointNotFound.NotFound() {
		t.Error("reason classification")
	}
}

func TestWakeComputeJSON(t *testing.T) {
	b, err := json.Marshal(WakeCompute{
		Address: Address("fd00::1", 5432),
		Aux:     Aux{EndpointID: "ep-a-1", ProjectID: "p", BranchID: "b", ComputeID: "c", ColdStartInfo: ColdStartPoolMiss},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"address":"[fd00::1]:5432","aux":{"endpoint_id":"ep-a-1","project_id":"p","branch_id":"b","compute_id":"c","cold_start_info":"pool_miss"}}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
}

func TestIPPattern(t *testing.T) {
	for _, tc := range []struct {
		pattern, ip string
		want        bool
	}{
		{"10.0.0.0/8", "10.1.2.3", true},
		{"10.0.0.0/8", "11.0.0.1", false},
		{"192.168.1.10-192.168.1.20", "192.168.1.15", true},
		{"192.168.1.10-192.168.1.20", "192.168.1.21", false},
		{"192.168.1.10-192.168.1.20", "::1", false},
		{"203.0.113.7", "203.0.113.7", true},
		{"2001:db8::/32", "2001:db8::5", true},
	} {
		p, err := ParseIPPattern(tc.pattern)
		if err != nil {
			t.Fatalf("%s: %v", tc.pattern, err)
		}
		if got := p.Contains(netip.MustParseAddr(tc.ip)); got != tc.want {
			t.Errorf("%s contains %s = %v", tc.pattern, tc.ip, got)
		}
	}
	for _, bad := range []string{"", "10.0.0.0/33", "1.2.3.4-1.2.3.1", "1.2.3.4-::1", "fe80::1%eth0", "host.example"} {
		if _, err := ParseIPPattern(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
