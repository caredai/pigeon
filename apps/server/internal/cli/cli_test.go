package cli

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caredai/pigeon/apps/server/internal/app"
)

func run(t *testing.T, env map[string]string, args ...string) (app.Config, error) {
	t.Helper()
	var got app.Config
	record := func(_ context.Context, cfg app.Config, _ *slog.Logger) error {
		got = cfg
		return nil
	}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	var out bytes.Buffer
	root := newRoot(&out, &out, lookup, record, record)
	root.SetArgs(args)
	err := root.Execute()
	return got, err
}

func TestServeFlagsAndEnv(t *testing.T) {
	env := map[string]string{
		"PIGEON_DATABASE_URL":         "postgres://env",
		"PIGEON_SPEC_URL":             "http://env:8080",
		"PIGEON_SAFEKEEPERS":          "sk1:5454,sk2:5454",
		"PIGEON_WAKE_TIMEOUT":         "5s",
		"PIGEON_SIGNING_KEY":          "PEM",
		"PIGEON_PROXY_TOKEN":          "secret",
		"PIGEON_ROLE":                 "worker",
		"PIGEON_API_TOKEN":            "api-secret",
		"PIGEON_DOCKER_PUBLISH_PORTS": "true",
		"PIGEON_STORCON_URL":          "http://storcon:1234",
		"PIGEON_STORCON_HOOK_TOKEN":   "hook-secret",
		"PIGEON_TOPOLOGY":             "storcon",
		"PIGEON_STORAGE_AUTH":         "true",
	}
	cfg, err := run(t, env, "serve", "--spec-url", "http://flag:8080", "--role", "api")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DatabaseURL != "postgres://env" || cfg.SpecURL != "http://flag:8080" || cfg.Role != app.RoleAPI {
		t.Errorf("flag/env precedence: %+v", cfg)
	}
	if !slices.Equal(cfg.Storage.Safekeepers, []string{"sk1:5454", "sk2:5454"}) || cfg.Storage.ControllerURL != "http://storcon:1234" || cfg.WakeTimeout != 5*time.Second || !cfg.Docker.PublishPorts {
		t.Errorf("env values: %+v", cfg)
	}
	if cfg.SigningKeyPEM != "PEM" || cfg.ProxyToken != "secret" || cfg.APIToken != "api-secret" ||
		cfg.Storage.HookToken != "hook-secret" || cfg.Storage.Topology != app.TopologyStorcon || cfg.Version != Version ||
		!cfg.Storage.Auth || cfg.Storage.TokenTTL != 0 {
		t.Errorf("secrets: %+v", cfg)
	}
	if cfg.SpecTokenTTL != 24*time.Hour || cfg.RiverSchema != "river" || cfg.Docker.HostIP != "127.0.0.1" || cfg.RegionID != "local" {
		t.Errorf("defaults: %+v", cfg)
	}
	if cfg.ScaleToZeroInterval != 15*time.Second || cfg.ReaperInterval != time.Minute || cfg.ComputeStaleAfter != 5*time.Minute {
		t.Errorf("sweep defaults: %+v", cfg)
	}
	if cfg.PurgeInterval != time.Hour || cfg.BranchExpiryInterval != time.Minute || cfg.StuckOperationInterval != 5*time.Minute || cfg.StuckOperationAfter != 30*time.Minute {
		t.Errorf("purge, branch-expiry and stuck-operation defaults: %+v", cfg)
	}
	if cfg.MaintenanceInterval != 5*time.Minute || cfg.MaintenanceWindow != "1-7 03:00-04:00" ||
		cfg.MaintenanceAfter != 28*24*time.Hour || cfg.MaintenanceNotice != 24*time.Hour {
		t.Errorf("maintenance defaults: %+v", cfg)
	}
	if cfg.TimelineReapInterval != time.Hour || cfg.TimelineGrace != time.Hour {
		t.Errorf("timeline reaper defaults: %+v", cfg)
	}
	if cfg.Cache.Size != 10000 || cfg.Cache.TTL != time.Minute || cfg.Cache.ValkeyURL != "" || cfg.Cache.Bus != "" {
		t.Errorf("cache defaults: %+v", cfg.Cache)
	}

	if _, err := run(t, map[string]string{"PIGEON_WAKE_TIMEOUT": "soon"}, "serve"); err == nil || !strings.Contains(err.Error(), "PIGEON_WAKE_TIMEOUT") {
		t.Errorf("bad env value: %v", err)
	}
	if _, err := run(t, nil, "serve", "--role", "nope"); err == nil {
		t.Error("bad role accepted")
	}
}

func TestMigrateFlags(t *testing.T) {
	cfg, err := run(t, map[string]string{"PIGEON_DATABASE_URL": "postgres://env"}, "migrate", "--river-schema", "jobs")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DatabaseURL != "postgres://env" || cfg.RiverSchema != "jobs" {
		t.Errorf("migrate: %+v", cfg)
	}
}

func TestEnvVar(t *testing.T) {
	if got := EnvVar("docker-host-ip"); got != "PIGEON_DOCKER_HOST_IP" {
		t.Errorf("EnvVar = %s", got)
	}
}
