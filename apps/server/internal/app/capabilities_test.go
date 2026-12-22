package app

import (
	"slices"
	"testing"

	"github.com/caredai/pigeon/libs/neon/computespec"
)

func TestCapabilities(t *testing.T) {
	cfg := Config{PreloadLibraries: []string{"pg_stat_statements", "pg_cron"}}
	cfg.DataAPI.URL = "https://data.example.test"
	caps, err := capabilities(&cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	vs := caps.GetPostgresVersions()
	if len(vs) != 1 || vs[0].GetVersion() != 19 || !vs[0].GetDefault() {
		t.Fatalf("versions %v", vs)
	}
	if got := vs[0].GetPreloadedLibraries(); !slices.Equal(got, []string{"neon", "pg_stat_statements", "pg_cron"}) {
		t.Errorf("preloaded %v", got)
	}
	names := map[string]bool{}
	for _, e := range vs[0].GetExtensions() {
		names[e.GetName()] = true
		if e.GetName() == "anon" && !e.GetUnstable() {
			t.Error("anon is not unstable")
		}
		if e.GetName() == "pg_cron" && e.GetPreloadLibrary() != "pg_cron" {
			t.Error("pg_cron preload library")
		}
	}
	if !names["vector"] || !names["postgis"] || names["neon_test_utils"] || names["pageinspect"] {
		t.Errorf("extensions %v", names)
	}
	if caps.GetCompute().GetMinCu() != 0.25 || caps.GetCompute().GetMaxFixedCu() != 56 {
		t.Errorf("compute %v", caps.GetCompute())
	}
	var lmd bool
	for _, s := range caps.GetPostgresSettings() {
		if s.GetName() == "log_min_duration_statement" {
			lmd = s.GetMin() == -1 && s.GetUnit() == "ms"
		}
	}
	if !lmd {
		t.Error("log_min_duration_statement missing or wrong")
	}
	f := caps.GetFeatures()
	if !f.GetDataApi() || !f.GetAnonymizedBranches() || f.GetTimeTravel() || f.GetTelemetryExport() || f.GetRemoteExtensions() {
		t.Errorf("features %v", f)
	}

	// With a remote extension index, remote extensions are merged and marked remote.
	cfg.RemoteExtensions.BaseURL = "https://pigeon-assets.cared.dev/extensions"
	rx := &computespec.RemoteExtSpec{
		PublicExtensions: []string{"anon", "my_remote_ext"},
		ExtensionData: map[string]computespec.ExtensionData{
			"anon": {
				ArchivePath: "build/amd64/v19/extensions/anon.tar.zst",
				ControlData: map[string]string{
					"anon.control": "default_version = '3.4.0'\ntrusted = true\n",
				},
			},
			"my_remote_ext": {
				ArchivePath: "build/amd64/v19/extensions/my_remote_ext.tar.zst",
				ControlData: map[string]string{
					"my_remote_ext.control": "default_version = '0.9.0'\ncomment = 'On-demand extension'\ntrusted = true\n",
				},
			},
		},
	}
	capsRemote, err := capabilities(&cfg, rx)
	if err != nil {
		t.Fatal(err)
	}
	if !capsRemote.GetFeatures().GetRemoteExtensions() {
		t.Error("features.remote_extensions should be true")
	}
	remoteFlags := map[string]bool{}
	for _, e := range capsRemote.GetPostgresVersions()[0].GetExtensions() {
		remoteFlags[e.GetName()] = e.GetRemote()
	}
	if !remoteFlags["anon"] || !remoteFlags["my_remote_ext"] || remoteFlags["vector"] {
		t.Errorf("remote flags: anon=%v my_remote_ext=%v vector=%v", remoteFlags["anon"], remoteFlags["my_remote_ext"], remoteFlags["vector"])
	}
}
