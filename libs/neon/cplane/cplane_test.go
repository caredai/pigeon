package cplane

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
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

func TestErrorWithRetry(t *testing.T) {
	rec := httptest.NewRecorder()
	NewError(http.StatusServiceUnavailable, ReasonUnknown, "compute is starting", "").WithRetry(250 * time.Millisecond).Write(rec)
	var e Error
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatal(err)
	}
	if e.Status == nil || e.Status.Details.RetryInfo == nil || e.Status.Details.RetryInfo.RetryDelayMs != 250 ||
		e.Status.Code != "UNAVAILABLE" || e.Status.Details.ErrorInfo.Reason != ReasonUnknown {
		t.Errorf("body: %s", rec.Body)
	}
}
