package dockertest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// containerEvents sends the window and label filters, and reads the
// stream of event objects the daemon writes until its end.
func TestContainerEventsRequest(t *testing.T) {
	since, until := time.Unix(1_800_000_000, 0), time.Unix(1_800_000_060, 5_000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		var f map[string][]string
		if r.URL.Path != "/events" || q.Get("since") != "1800000000.000000000" || q.Get("until") != "1800000060.000005000" ||
			json.Unmarshal([]byte(q.Get("filters")), &f) != nil || f["type"][0] != "container" || f["label"][0] != "a=b" {
			http.Error(w, "bad request "+r.URL.String(), http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"Type":"container","Action":"create","Actor":{"ID":"c1","Attributes":{"a":"b","name":"x"}},"time":1800000001,"timeNano":1800000001000000000}
{"Type":"container","Action":"start","Actor":{"ID":"c1","Attributes":{"a":"b"}},"timeNano":1800000002000000000}
`))
	}))
	defer srv.Close()
	c := &client{hc: srv.Client(), base: srv.URL}
	evs, err := c.containerEvents(context.Background(), since, until, []string{"a=b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 || evs[0].Action != "create" || evs[0].ID != "c1" || evs[0].Attributes["name"] != "x" ||
		!evs[0].Time.Equal(time.Unix(1_800_000_001, 0)) || evs[1].Action != "start" {
		t.Fatalf("%+v", evs)
	}
	if _, err := c.containerEvents(context.Background(), since, until, []string{"c=d"}); err == nil {
		t.Fatal("a 400 was accepted")
	}
}
