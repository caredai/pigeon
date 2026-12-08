package pgident

import (
	"encoding/json"
	"testing"
)

func TestLsnRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want Lsn
	}{
		{"0/0", 0},
		{"0/16B3748", 0x16B3748},
		{"16/B374D848", 0x16B374D848},
		{"FFFFFFFF/FFFFFFFF", ^Lsn(0)},
	} {
		got, err := ParseLsn(tc.in)
		if err != nil {
			t.Fatalf("ParseLsn(%q): %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("ParseLsn(%q) = %#x, want %#x", tc.in, uint64(got), uint64(tc.want))
		}
		if got.String() != tc.in {
			t.Errorf("String() = %q, want %q", got.String(), tc.in)
		}
	}
	// Lower case and padding are accepted on input.
	if l, err := ParseLsn("00000016/b374d848"); err != nil || l != 0x16B374D848 {
		t.Errorf("ParseLsn padded = %v, %v", l, err)
	}
}

func TestLsnInvalid(t *testing.T) {
	for _, s := range []string{"", "0", "/1", "1/", "G/0", "100000000/0", "0/100000000", "1/2/3"} {
		if _, err := ParseLsn(s); err == nil {
			t.Errorf("ParseLsn(%q) succeeded", s)
		}
	}
}

func TestLsnJSON(t *testing.T) {
	type doc struct {
		Lsn Lsn `json:"lsn"`
	}
	b, err := json.Marshal(doc{Lsn: 0x16B374D848})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"lsn":"16/B374D848"}` {
		t.Errorf("marshal = %s", b)
	}
	var d doc
	if err := json.Unmarshal(b, &d); err != nil || d.Lsn != 0x16B374D848 {
		t.Errorf("unmarshal = %v, %v", d.Lsn, err)
	}
}

func TestIDs(t *testing.T) {
	tn := NewTenantID()
	if tn.IsZero() {
		t.Fatal("NewTenantID returned zero")
	}
	back, err := ParseTenantID(tn.String())
	if err != nil || back != tn {
		t.Fatalf("tenant round trip: %v, %v", back, err)
	}
	if _, err := ParseTimelineID("de200bd42b49cc1814412c7e592dd6e9"); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"", "abc", "de200bd42b49cc1814412c7e592dd6eZ", "de200bd42b49cc1814412c7e592dd6e9aa"} {
		if _, err := ParseTimelineID(s); err == nil {
			t.Errorf("ParseTimelineID(%q) succeeded", s)
		}
	}
	b, _ := json.Marshal(map[string]TimelineID{"t": {}})
	if string(b) != `{"t":"00000000000000000000000000000000"}` {
		t.Errorf("marshal = %s", b)
	}
}

func TestEndpointHost(t *testing.T) {
	if got := EndpointHost("ep-a-1", "r1.example.net", false); got != "ep-a-1.r1.example.net" {
		t.Errorf("got %q", got)
	}
	if got := EndpointHost("ep-a-1", "r1.example.net", true); got != "ep-a-1-pooler.r1.example.net" {
		t.Errorf("got %q", got)
	}
	id, pooled := SplitEndpointish("ep-a-1-pooler")
	if id != "ep-a-1" || !pooled || ComputePort(pooled) != 6432 {
		t.Errorf("SplitEndpointish pooled = %q %v", id, pooled)
	}
	id, pooled = SplitEndpointish("ep-a-1")
	if id != "ep-a-1" || pooled || ComputePort(pooled) != 5432 {
		t.Errorf("SplitEndpointish = %q %v", id, pooled)
	}
}

func TestConnString(t *testing.T) {
	got := ConnString("alice", "p@ss/w", "ep-a-1", "r1.example.net", "app", true)
	want := "postgresql://alice:p%40ss%2Fw@ep-a-1-pooler.r1.example.net/app?sslmode=require"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if got := ConnString("bob", "", "ep-a-1", "d", "postgres", false); got != "postgresql://bob@ep-a-1.d/postgres?sslmode=require" {
		t.Errorf("got %s", got)
	}
}

func TestValidateEndpointID(t *testing.T) {
	for _, ok := range []string{"ep-cool-darkness-123456", "ep-1"} {
		if err := ValidateEndpointID(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "ep-", "cool-1", "ep-Cool", "ep-a_b", "ep-a-", "ep-a-pooler", "ep-" + string(make([]byte, 60))} {
		if err := ValidateEndpointID(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
