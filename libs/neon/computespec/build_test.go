package computespec

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/caredai/pigeon/libs/pgident"
)

const scram = "SCRAM-SHA-256$4096:c2FsdA==$c3RvcmVk:c2VydmVy"

func validInput(t *testing.T) Input {
	t.Helper()
	tenant, err := pgident.ParseTenantID("3aa8fcc61f6d357410b7de754b1d9001")
	if err != nil {
		t.Fatal(err)
	}
	timeline, err := pgident.ParseTimelineID("de200bd42b49cc1814412c7e592dd6e9")
	if err != nil {
		t.Fatal(err)
	}
	pw := scram
	return Input{
		ProjectID:   "proj-1",
		BranchID:    "br-1",
		EndpointID:  "ep-cool-darkness-123456",
		OperationID: "0193a2c4-0000-7000-8000-000000000001",
		TenantID:    tenant,
		TimelineID:  timeline,
		Mode:        Mode{Kind: ModePrimary},
		PgVersion:   19,
		Pageservers: []Shard{{PageserverID: 1, LibpqURL: "postgresql://ps-1:6400"}},
		Safekeepers: []string{"sk-1:5454", "sk-2:5454", "sk-3:5454"},
		Roles:       []Role{{Name: "app", EncryptedPassword: &pw}},
		Databases:   []Database{{Name: "appdb", Owner: "app"}},
		Settings: map[string]string{
			"work_mem":         "4MB",
			"max_connections":  "112",
			"jit":              "off",
			"search_path":      "public, app",
			"application_name": "x'\nshared_preload_libraries = 'evil",
		},
		PgBouncer:             map[string]string{"default_pool_size": "64"},
		SuspendTimeoutSeconds: 300,
	}
}

func TestBuildJSON(t *testing.T) {
	s, err := Build(validInput(t))
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]any{
		"format_version":          1.0,
		"mode":                    "Primary",
		"tenant_id":               "3aa8fcc61f6d357410b7de754b1d9001",
		"timeline_id":             "de200bd42b49cc1814412c7e592dd6e9",
		"endpoint_id":             "ep-cool-darkness-123456",
		"suspend_timeout_seconds": 300.0,
		"reconfigure_concurrency": 1.0,
	} {
		if m[k] != want {
			t.Errorf("%s = %v, want %v", k, m[k], want)
		}
	}
	shards := m["pageserver_connection_info"].(map[string]any)["shards"].(map[string]any)
	if _, ok := shards["0000"]; !ok {
		t.Errorf("unsharded tenant key 0000 missing: %v", shards)
	}
	for _, k := range []string{"swap_size_bytes", "disk_quota_bytes", "safekeepers_generation"} {
		if _, ok := m[k]; ok {
			t.Errorf("%s should be omitted when unset", k)
		}
	}

	var names []string
	types := map[string]string{}
	for _, o := range s.Cluster.Settings {
		names = append(names, o.Name)
		types[o.Name] = o.Vartype
	}
	if !slices.IsSorted(names) {
		t.Errorf("settings not sorted: %v", names)
	}
	for name, want := range map[string]string{
		"work_mem": "integer", "max_connections": "integer", "jit": "bool",
		"search_path": "string", "application_name": "string",
	} {
		if types[name] != want {
			t.Errorf("%s vartype = %q, want %q", name, types[name], want)
		}
	}

	var back Spec
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatalf("round trip: %v", err)
	}
	if back.Mode != s.Mode || *back.TenantID != *s.TenantID {
		t.Errorf("round trip changed the spec")
	}
}

// settingValues returns the spec's cluster settings by name.
func settingValues(s *Spec) map[string]string {
	out := map[string]string{}
	for _, o := range s.Cluster.Settings {
		if o.Value != nil {
			out[o.Name] = *o.Value
		}
	}
	return out
}

func TestDefaultSettings(t *testing.T) {
	s, err := Build(validInput(t))
	if err != nil {
		t.Fatal(err)
	}
	got := settingValues(s)
	for name, want := range map[string]string{
		// Without these the compute cannot start or be reached.
		"shared_preload_libraries":  PreloadLibraries,
		"listen_addresses":          "*",
		"synchronous_standby_names": "walproposer",
		// The user's value wins over the default (100).
		"max_connections": "112",
		"work_mem":        "4MB",
	} {
		if got[name] != want {
			t.Errorf("%s = %q, want %q", name, got[name], want)
		}
	}
	if _, ok := got["recovery_prefetch"]; ok {
		t.Error("a primary got the replica setting recovery_prefetch")
	}

	in := validInput(t)
	in.Mode = Mode{Kind: ModeReplica}
	s, err = Build(in)
	if err != nil {
		t.Fatal(err)
	}
	if v := settingValues(s)["recovery_prefetch"]; v != "off" {
		t.Errorf("replica recovery_prefetch = %q, want off", v)
	}
}

// The per-version defaults follow the project's major version: 17 and
// newer get io_combine_limit, 15 and newer recovery_prefetch on replicas,
// 18, which the manifest does not list, takes 17's entry, and 19 also
// trusts wal2json as a logical decoding output plugin.
func TestDefaultSettingsPerVersion(t *testing.T) {
	const plugins = "pgoutput, test_decoding, wal2json"
	for _, tc := range []struct {
		version                    int
		mode                       ModeKind
		combine, prefetch, plugins string
	}{
		{19, ModePrimary, "1", "", plugins},
		{19, ModeReplica, "1", "off", plugins},
		{20, ModeStatic, "1", "off", plugins},
		{18, ModeStatic, "1", "off", ""},
		{17, ModeReplica, "1", "off", ""},
		{16, ModeReplica, "", "off", ""},
		{14, ModeReplica, "", "", ""},
	} {
		in := validInput(t)
		in.PgVersion, in.Mode = tc.version, Mode{Kind: tc.mode, Lsn: pgident.Lsn(0x1000)}
		s, err := Build(in)
		if err != nil {
			t.Fatalf("v%d: %v", tc.version, err)
		}
		got := settingValues(s)
		if got["io_combine_limit"] != tc.combine || got["recovery_prefetch"] != tc.prefetch || got["listen_addresses"] != "*" {
			t.Errorf("v%d mode %d: io_combine_limit %q recovery_prefetch %q listen_addresses %q",
				tc.version, tc.mode, got["io_combine_limit"], got["recovery_prefetch"], got["listen_addresses"])
		}
		if slotTimeout := got["idle_replication_slot_timeout"]; (tc.version >= 19) != (slotTimeout == "144000") {
			t.Errorf("v%d: idle_replication_slot_timeout %q", tc.version, slotTimeout)
		}
		if got["output_plugin_libraries"] != tc.plugins {
			t.Errorf("v%d: output_plugin_libraries %q, want %q", tc.version, got["output_plugin_libraries"], tc.plugins)
		}
	}
}

func TestBuildRejects(t *testing.T) {
	md5 := "md5abcdef"
	for name, mutate := range map[string]func(*Input){
		"primary without safekeepers": func(in *Input) { in.Safekeepers = nil },
		"md5 password":                func(in *Input) { in.Roles[0].EncryptedPassword = &md5 },
		"managed setting":             func(in *Input) { in.Settings["neon.timeline_id"] = "x" },
		"include directive":           func(in *Input) { in.Settings["include"] = "/etc/passwd" },
		"bad setting name":            func(in *Input) { in.Settings["a = 1\nb"] = "x" },
		"unknown db owner":            func(in *Input) { in.Databases[0].Owner = "nobody" },
		"static without lsn":          func(in *Input) { in.Mode = Mode{Kind: ModeStatic} },
		"missing shard":               func(in *Input) { in.Pageservers[0].Count = 2 },
		"bad pageserver url":          func(in *Input) { in.Pageservers[0].LibpqURL = "ps-1:6400" },
		"no tenant":                   func(in *Input) { in.TenantID = pgident.TenantID{} },
		"bad endpoint id":             func(in *Input) { in.EndpointID = "EP!" },
		"suspend below -1":            func(in *Input) { in.SuspendTimeoutSeconds = -2 },
		"pgbouncer newline":           func(in *Input) { in.PgBouncer["x"] = "1\ny=2" },
		"deleted role still listed":   func(in *Input) { in.DeleteRoles = []string{"app"} },
		"deleted db still listed":     func(in *Input) { in.DeleteDatabases = []string{"appdb"} },
		"no pg version":               func(in *Input) { in.PgVersion = 0 },
		"pg version below manifest":   func(in *Input) { in.PgVersion = 13 },
		"log destination":             func(in *Input) { in.Settings["log_destination"] = "csvlog" },
		"logs host without port":      func(in *Input) { in.LogsExportHost = "logs.example" },
		"logs host port zero":         func(in *Input) { in.LogsExportHost = "logs.example:0" },
		"logs host quote":             func(in *Input) { in.LogsExportHost = `a"b:514` },
		"preload not allowed":         func(in *Input) { in.ExtraPreloadLibraries = []string{"timescaledb"} },
		"preload too new":             func(in *Input) { in.PgVersion = 17; in.ExtraPreloadLibraries = []string{"pg_stash_advice"} },
		"default not allowed":         func(in *Input) { in.DefaultPreloadLibraries = []string{"plv8"} },
		"unquoted option": func(in *Input) {
			v := "C'; DROP TABLE t; --"
			in.Databases[0].Options = []GenericOption{{Name: "LC_COLLATE", Value: &v, Vartype: "enum"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			in := validInput(t)
			mutate(&in)
			if _, err := Build(in); err == nil {
				t.Fatal("Build accepted an invalid input")
			}
		})
	}
}

func TestLogsExportHost(t *testing.T) {
	in := validInput(t)
	s, err := Build(in)
	if err != nil || s.LogsExportHost != nil {
		t.Fatalf("without host: %v %v", s.LogsExportHost, err)
	}
	for _, host := range []string{"pigeon-logs.pigeon.svc:10514", "10.0.0.7:514", "[fd00::1]:514"} {
		in.LogsExportHost = host
		s, err := Build(in)
		if err != nil || s.LogsExportHost == nil || *s.LogsExportHost != host {
			t.Fatalf("%s: %v", host, err)
		}
		b, _ := json.Marshal(s)
		if !strings.Contains(string(b), `"logs_export_host":`) {
			t.Fatalf("%s: not in JSON: %s", host, b)
		}
	}
}

func TestExtraPreloadLibraries(t *testing.T) {
	in := validInput(t)
	in.ExtraPreloadLibraries = []string{"anon", "anon"}
	s, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range s.Cluster.Settings {
		if o.Name == "shared_preload_libraries" {
			if o.Value == nil || *o.Value != PreloadLibraries+",anon" {
				t.Fatalf("shared_preload_libraries = %v", o.Value)
			}
			return
		}
	}
	t.Fatal("no shared_preload_libraries")
}

func TestPlainRoles(t *testing.T) {
	in := validInput(t)
	s, err := Build(in)
	if err != nil || s.LocalProxyConfig != nil {
		t.Fatalf("without plain roles: %v %v", s.LocalProxyConfig, err)
	}
	in.PlainRoles = []string{"authenticator"}
	if _, err := Build(in); err == nil {
		t.Fatal("plain role outside Roles accepted")
	}
	v := "SCRAM-SHA-256$x"
	in.Roles = append(in.Roles, Role{Name: "authenticator", EncryptedPassword: &v})
	aud := "app"
	in.JWKS = &JWKSSettings{ID: "idp", JWKSURL: "https://idp.example/jwks", ProviderName: "IdP", JWTAudience: &aud}
	s, err = Build(in)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(s)
	want := `"local_proxy_config":{"jwks":[{"id":"idp","role_names":["authenticator"],"jwks_url":"https://idp.example/jwks","provider_name":"IdP","jwt_audience":"app"}]}`
	if !strings.Contains(string(b), want) {
		t.Fatalf("spec JSON lacks %s: %s", want, b)
	}
}

func TestDeltaOperations(t *testing.T) {
	in := validInput(t)
	s, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(s)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if _, ok := m["delta_operations"]; ok {
		t.Errorf("delta_operations should be omitted when empty")
	}

	in.DeleteRoles = []string{"gone"}
	in.DeleteDatabases = []string{"olddb"}
	if s, err = Build(in); err != nil {
		t.Fatal(err)
	}
	want := []DeltaOp{{Action: DeltaDeleteDB, Name: "olddb"}, {Action: DeltaDeleteRole, Name: "gone"}}
	if !slices.Equal(s.DeltaOperations, want) {
		t.Errorf("delta operations = %+v, want %+v", s.DeltaOperations, want)
	}
	b, _ = json.Marshal(s)
	var back struct {
		Delta []map[string]any `json:"delta_operations"`
	}
	if err := json.Unmarshal(b, &back); err != nil || len(back.Delta) != 2 || back.Delta[1]["action"] != "delete_role" || back.Delta[1]["name"] != "gone" {
		t.Errorf("delta_operations JSON: %s", b)
	}
	if _, ok := back.Delta[0]["new_name"]; ok {
		t.Errorf("new_name should be omitted: %s", b)
	}
}

func TestSharded(t *testing.T) {
	in := validInput(t)
	in.StripeSize = 32768
	in.Pageservers = []Shard{
		{Number: 0, Count: 2, PageserverID: 1, LibpqURL: "postgresql://ps-1:6400"},
		{Number: 1, Count: 2, PageserverID: 2, LibpqURL: "postgresql://ps-2:6400"},
	}
	s, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	ps := s.PageserverConnectionInfo
	if ps.ShardCount != 2 || *ps.StripeSize != 32768 {
		t.Errorf("shard count %d stripe %v", ps.ShardCount, ps.StripeSize)
	}
	for _, k := range []string{"0002", "0102"} {
		if _, ok := ps.Shards[k]; !ok {
			t.Errorf("shard %s missing", k)
		}
	}
}

func TestMode(t *testing.T) {
	for _, tc := range []struct {
		mode Mode
		json string
	}{
		{Mode{Kind: ModePrimary}, `"Primary"`},
		{Mode{Kind: ModeReplica}, `"Replica"`},
		{Mode{Kind: ModeStatic, Lsn: 0x16B5A50}, `{"Static":"0/16B5A50"}`},
	} {
		b, err := json.Marshal(tc.mode)
		if err != nil || string(b) != tc.json {
			t.Errorf("marshal %v = %s, %v; want %s", tc.mode, b, err, tc.json)
		}
		var m Mode
		if err := json.Unmarshal([]byte(tc.json), &m); err != nil || m != tc.mode {
			t.Errorf("unmarshal %s = %v, %v", tc.json, m, err)
		}
	}
	var m Mode
	for _, bad := range []string{`"Secondary"`, `{"Static":"nope"}`, `{}`, `1`} {
		if err := json.Unmarshal([]byte(bad), &m); err == nil {
			t.Errorf("unmarshal %s: no error", bad)
		}
	}
}

// TestDecodeNeonFixture decodes compute_api's own test spec, so a field
// whose JSON shape drifted from Neon's fails here.
func TestDecodeNeonFixture(t *testing.T) {
	b, err := os.ReadFile("testdata/neon_cluster_spec.json")
	if err != nil {
		t.Fatal(err)
	}
	var s Spec
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	if s.FormatVersion != FormatVersion || s.SuspendTimeoutSeconds != 3600 || len(s.Cluster.Roles) == 0 ||
		len(s.DeltaOperations) == 0 || s.DeltaOperations[0].Action != DeltaDeleteDB {
		t.Errorf("unexpected decode: %+v", s)
	}
}

func TestConfigResponse(t *testing.T) {
	b, err := json.Marshal(ConfigResponse{Status: StatusEmpty, ComputeCtlConfig: ComputeCtlConfig{JWKS: json.RawMessage(`{"keys":[]}`)}})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"spec":null,"status":"empty","compute_ctl_config":{"jwks":{"keys":[]},"tls":null}}`; string(b) != want {
		t.Errorf("got %s\nwant %s", b, want)
	}
}

func TestPrewarm(t *testing.T) {
	in := validInput(t)
	in.Autoprewarm = true
	if _, err := Build(in); err == nil {
		t.Fatal("prewarm without endpoint_storage accepted")
	}
	in.EndpointStorageAddr, in.EndpointStorageToken, in.OffloadLFCIntervalSeconds = "es:9993", "tok", 300
	s, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(s)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if m["endpoint_storage_addr"] != "es:9993" || m["endpoint_storage_token"] != "tok" || m["autoprewarm"] != true || m["offload_lfc_interval_seconds"] != float64(300) {
		t.Errorf("json %s", b)
	}
	b, _ = json.Marshal(mustBuild(t, validInput(t)))
	m = nil
	_ = json.Unmarshal(b, &m)
	for _, k := range []string{"endpoint_storage_addr", "endpoint_storage_token", "autoprewarm", "offload_lfc_interval_seconds"} {
		if _, ok := m[k]; ok {
			t.Errorf("%s set without prewarm", k)
		}
	}
}

func mustBuild(t *testing.T, in Input) *Spec {
	t.Helper()
	s, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestDefaultPreloadLibraries(t *testing.T) {
	for _, tc := range []struct {
		pg   int
		want string
	}{
		{19, "neon,pg_stat_statements,pg_cron,pg_stash_advice,anon"},
		{17, "neon,pg_stat_statements,pg_cron,anon"},
	} {
		in := validInput(t)
		in.PgVersion = tc.pg
		in.DefaultPreloadLibraries = []string{"pg_stat_statements", "pg_cron", "pg_stash_advice"}
		in.ExtraPreloadLibraries = []string{"anon", "pg_cron"}
		spec, err := Build(in)
		if err != nil {
			t.Fatal(err)
		}
		if got := settingValues(spec)["shared_preload_libraries"]; got != tc.want {
			t.Errorf("PostgreSQL %d: shared_preload_libraries %q, want %q", tc.pg, got, tc.want)
		}
	}
	if got := PreloadableLibraries(17); slices.Contains(got, "pg_stash_advice") || !slices.Contains(got, "pg_cron") {
		t.Errorf("PreloadableLibraries(17) = %v", got)
	}
}
