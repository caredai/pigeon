package cli

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/webhooks"
)

func TestWebhookSink(t *testing.T) {
	signer, err := webhooks.ParseSecret("whsec_" + base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	s := &webhookSink{signer: signer, keep: 2, now: func() time.Time { return now }}
	h := s.handler()
	post := func(id, body string, sign bool) int {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		req.Header.Set("webhook-id", id)
		req.Header.Set("webhook-timestamp", strconv.FormatInt(now.Unix(), 10))
		sig := "v1,AAAA"
		if sign {
			sig = signer.Sign(id, now, []byte(body))
		}
		req.Header.Set("webhook-signature", sig)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	list := func(q string) []sinkMessage {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/messages"+q, nil))
		var out []sinkMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if c := post("m1", `{"type":"usage.batch"}`, false); c != http.StatusUnauthorized {
		t.Fatalf("unsigned: %d", c)
	}
	for _, m := range []struct{ id, body string }{
		{"m1", `{"type":"usage.batch"}`},
		{"m1", `{"type":"usage.batch"}`}, // retry
		{"m2", `{"type":"operation.status"}`},
	} {
		if c := post(m.id, m.body, true); c != http.StatusNoContent {
			t.Fatalf("%s: %d", m.id, c)
		}
	}
	if got := list("?type=usage.batch"); len(got) != 1 || got[0].ID != "m1" {
		t.Fatalf("usage messages %+v", got)
	}
	post("m3", `{"type":"operation.status"}`, true)
	if got := list(""); len(got) != 2 || got[0].ID != "m2" || got[1].ID != "m3" {
		t.Fatalf("kept %+v", got)
	}
}

func TestWebhookSinkOTLP(t *testing.T) {
	s := &webhookSink{keep: 10, now: time.Now}
	h := s.handler()
	req := httptest.NewRequest(http.MethodPost, "/otlp/v1/metrics", strings.NewReader("\x0acompute_ctl_up"))
	req.Header.Set("x-pigeon-e2e", "p1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("push: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/otlp/pushes?tag=p1", nil))
	var got []otlpPush
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Path != "/otlp/v1/metrics" || !strings.Contains(string(got[0].Body), "compute_ctl_up") {
		t.Fatalf("pushes %+v", got)
	}
}
