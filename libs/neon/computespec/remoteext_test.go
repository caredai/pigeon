package computespec

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func testRemoteExt() *RemoteExtSpec {
	return &RemoteExtSpec{
		PublicExtensions: []string{"vector", "pg_hashids"},
		LibraryIndex:     map[string]string{"vector": "vector", "pg_hashids": "pg_hashids"},
		ExtensionData: map[string]ExtensionData{
			"vector":     {ControlData: map[string]string{"vector.control": "default_version = '0.8.1'\n"}, ArchivePath: "t/amd64/v19/extensions/vector.tar.zst"},
			"pg_hashids": {ControlData: map[string]string{"pg_hashids.control": "default_version = '1.3'\n"}, ArchivePath: "t/amd64/v19/extensions/pg_hashids.tar.zst"},
		},
	}
}

func TestRemoteExtValidate(t *testing.T) {
	if err := testRemoteExt().Validate(); err != nil {
		t.Fatal(err)
	}
	if got := testRemoteExt().Names(); !slices.Equal(got, []string{"pg_hashids", "vector"}) {
		t.Errorf("names %v", got)
	}
	for name, mutate := range map[string]func(*RemoteExtSpec){
		"empty":       func(r *RemoteExtSpec) { r.PublicExtensions = nil },
		"no data":     func(r *RemoteExtSpec) { delete(r.ExtensionData, "vector") },
		"no control":  func(r *RemoteExtSpec) { r.ExtensionData["vector"] = ExtensionData{ArchivePath: "x"} },
		"bad library": func(r *RemoteExtSpec) { r.LibraryIndex["x"] = "missing" },
	} {
		r := testRemoteExt()
		mutate(r)
		if r.Validate() == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestFetchRemoteExtSpec(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ext_index.json" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(testRemoteExt())
	}))
	defer srv.Close()
	r, err := FetchRemoteExtSpec(context.Background(), srv.Client(), srv.URL+"/ext_index.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.ExtensionData) != 2 {
		t.Errorf("got %+v", r)
	}
	if _, err := FetchRemoteExtSpec(context.Background(), srv.Client(), srv.URL+"/missing"); err == nil {
		t.Error("404: no error")
	}
}

func TestBuildRemoteExtensions(t *testing.T) {
	in := validInput(t)
	in.RemoteExtensions = testRemoteExt()
	s, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(s)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	rx, ok := m["remote_extensions"].(map[string]any)
	if !ok || rx["library_index"] == nil || rx["extension_data"] == nil {
		t.Errorf("remote_extensions %v", m["remote_extensions"])
	}
	in.RemoteExtensions = &RemoteExtSpec{}
	if _, err := Build(in); err == nil {
		t.Error("invalid remote extensions: no error")
	}
}
