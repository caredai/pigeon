package cache

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/caredai/pigeon/libs/core"
)

func TestEncodeMessage(t *testing.T) {
	for _, tc := range []struct {
		inv         core.Invalidation
		topic, data string
	}{
		{core.ProjectChanged("p1"), "/project_settings_update", `{"project_id":"p1"}`},
		{core.EndpointChanged("ep-a"), "/endpoint_settings_update", `{"endpoint_id":"ep-a"}`},
		{core.RoleChanged("p1", "app"), "/role_setting_update", `{"project_id":"p1","role_name":"app"}`},
	} {
		got, err := EncodeMessage(tc.inv)
		if err != nil {
			t.Fatal(err)
		}
		// The proxy reads data as a string holding JSON
		// (deserialize_json_string), not as an object.
		var m map[string]any
		if err := json.Unmarshal([]byte(got), &m); err != nil {
			t.Fatal(err)
		}
		if m["topic"] != tc.topic || m["data"] != tc.data || len(m) != 2 {
			t.Errorf("%+v: %s", tc.inv, got)
		}
		back, err := DecodeMessage(got)
		if err != nil || !slices.Equal(back, []core.Invalidation{tc.inv}) {
			t.Errorf("round trip %+v: %v %v", tc.inv, back, err)
		}
	}
	for _, bad := range []core.Invalidation{{}, {Kind: core.InvalidateProject}, {Kind: core.InvalidateRole, ProjectID: "p"}, {Kind: core.InvalidateEndpoint}} {
		if _, err := EncodeMessage(bad); err == nil {
			t.Errorf("%+v encoded", bad)
		}
	}
}

func TestDecodeMessage(t *testing.T) {
	// Shapes from the proxy's own tests (proxy/src/redis/notifications.rs).
	got, err := DecodeMessage(`{"type":"message","topic":"/allowed_vpc_endpoints_updated_for_projects","data":"{\"project_ids\": [\"p1\",\"p2\"]}","extre_fields":"x"}`)
	if err != nil || !slices.Equal(got, []core.Invalidation{core.ProjectChanged("p1"), core.ProjectChanged("p2")}) {
		t.Fatalf("projects: %v %v", got, err)
	}
	got, err = DecodeMessage(`{"topic":"/password_updated","data":"{\"project_id\": \"p1\", \"role_name\": \"app\"}"}`)
	if err != nil || !slices.Equal(got, []core.Invalidation{core.RoleChanged("p1", "app")}) {
		t.Fatalf("password: %v %v", got, err)
	}
	got, err = DecodeMessage(`{"topic":"/endpoint_settings_update","data":"{\"endpoint_ids\": [\"ep-a\"]}"}`)
	if err != nil || !slices.Equal(got, []core.Invalidation{core.EndpointChanged("ep-a")}) {
		t.Fatalf("endpoints: %v %v", got, err)
	}
	for _, ignored := range []string{`{"topic":"/doesnotexist","data":{"payload":"x"}}`, `{"topic":"/account_settings_update","data":"{\"account_id\":\"a\"}"}`} {
		if got, err := DecodeMessage(ignored); err != nil || got != nil {
			t.Errorf("%s: %v %v", ignored, got, err)
		}
	}
	for _, bad := range []string{`nope`, `{"topic":"/project_settings_update","data":"{"}`, `{"topic":"/project_settings_update","data":"{}"}`} {
		if _, err := DecodeMessage(bad); err == nil {
			t.Errorf("%s decoded", bad)
		}
	}
}
