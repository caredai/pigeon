package app

import (
	"slices"
	"testing"
)

func TestCapabilities(t *testing.T) {
	cfg := Config{PreloadLibraries: []string{"pg_stat_statements", "pg_cron"}}
	cfg.DataAPI.URL = "https://data.example.test"
	caps, err := capabilities(&cfg)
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
}
