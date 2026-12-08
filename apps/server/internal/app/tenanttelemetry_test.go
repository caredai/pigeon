package app

import (
	"encoding/base64"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
)

func TestTenantTelemetryConfig(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	for name, tc := range map[string]struct {
		mutate func(*Config)
		want   string
	}{
		"off":              {func(*Config) {}, ""},
		"secrets key":      {func(c *Config) { c.TenantTelemetry.SecretsKey = key }, ""},
		"bad key":          {func(c *Config) { c.TenantTelemetry.SecretsKey = "c2hvcnQ=" }, "PIGEON_SECRETS_KEY"},
		"metrics":          {func(c *Config) { c.TenantTelemetry.MetricsInterval = time.Minute }, ""},
		"metrics too fast": {func(c *Config) { c.TenantTelemetry.MetricsInterval = time.Millisecond }, "tenant metrics interval"},
		"logs addr":        {func(c *Config) { c.TenantTelemetry.LogsAddr = ":10514" }, ""},
		"bad logs addr":    {func(c *Config) { c.TenantTelemetry.LogsAddr = "10514" }, "--tenant-logs-addr"},
		"logs host on neonvm": {func(c *Config) {
			c.Runtime = RuntimeNeonVM
			c.TenantTelemetry.LogsExportHost = "pigeon-logs.pigeon.svc:10514"
		}, ""},
		"logs host on docker": {func(c *Config) { c.TenantTelemetry.LogsExportHost = "pigeon:10514" }, "needs --runtime neonvm"},
		"bad logs host": {func(c *Config) {
			c.Runtime = RuntimeNeonVM
			c.TenantTelemetry.LogsExportHost = "pigeon"
		}, "--tenant-logs-export-host"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := validConfig(t, RoleAll)
			tc.mutate(&cfg)
			err := cfg.Validate()
			switch {
			case tc.want == "" && err != nil:
				t.Fatal(err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}

	// The key seals what it opens; no key, no box.
	tc := TenantTelemetryConfig{SecretsKey: key, AllowInsecure: true}
	var c control.Config
	tc.serviceConfig(&c)
	if c.Secrets == nil || !c.AllowInsecureTelemetry {
		t.Fatalf("service config: %+v", c)
	}
	sealed, err := c.Secrets.Seal([]byte("x"), []byte("aad"))
	if err != nil {
		t.Fatal(err)
	}
	if pt, err := c.Secrets.Open(sealed, []byte("aad")); err != nil || string(pt) != "x" {
		t.Fatalf("open: %q %v", pt, err)
	}
	c = control.Config{}
	(&TenantTelemetryConfig{}).serviceConfig(&c)
	if c.Secrets != nil {
		t.Fatal("secrets without a key")
	}
}

func TestTenantTelemetryWiring(t *testing.T) {
	p := &process{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := control.New(controltest.NewStore(), &controltest.Jobs{}, control.Config{RegionID: "local", RoleSecret: controltest.RoleSecret()})
	rt := controltest.NewRuntime()
	tasks, err := tenantTelemetry(TenantTelemetryConfig{}, p, func() *control.Service { return svc }, rt, nil, log)
	if err != nil || len(tasks) != 0 || len(p.background) != 0 {
		t.Fatalf("off: %v %v %d", tasks, err, len(p.background))
	}
	tasks, err = tenantTelemetry(TenantTelemetryConfig{MetricsInterval: time.Minute, LogsAddr: "127.0.0.1:0"}, p, func() *control.Service { return svc }, rt, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, c := range p.closers {
			c()
		}
	}()
	if len(tasks) != 1 || tasks[0].Name != "tenant_metrics" || len(p.background) != 1 {
		t.Fatalf("on: %v %d", tasks, len(p.background))
	}
	// With no exports, a scrape does nothing and succeeds.
	if err := tasks[0].Run(t.Context()); err != nil {
		t.Fatal(err)
	}
}
