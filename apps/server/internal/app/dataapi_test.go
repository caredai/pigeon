package app

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func TestDataAPIConfig(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	on := func(c *Config) {
		c.TenantTelemetry.SecretsKey = key
		c.DataAPI.URL = "https://api.example.com/data-api"
		c.DataAPI.ProxyAddr = "proxy:4432"
	}
	for name, tc := range map[string]struct {
		mutate func(*Config)
		want   string
	}{
		"off":             {func(*Config) {}, ""},
		"on":              {on, ""},
		"no secrets key":  {func(c *Config) { on(c); c.TenantTelemetry.SecretsKey = "" }, "PIGEON_SECRETS_KEY"},
		"no proxy":        {func(c *Config) { on(c); c.DataAPI.ProxyAddr = "" }, "--data-api-proxy-addr"},
		"bad url":         {func(c *Config) { on(c); c.DataAPI.URL = "api.example.com" }, "--data-api-url"},
		"api path":        {func(c *Config) { on(c); c.DataAPI.URL = "https://api.example.com/v1/data" }, "collides"},
		"bad sslmode":     {func(c *Config) { on(c); c.DataAPI.ProxySSLMode = "always" }, "sslmode"},
		"reaper too fast": {func(c *Config) { on(c); c.DataAPI.ReapInterval = time.Millisecond }, "reap interval"},
		"keys too fast":   {func(c *Config) { on(c); c.DataAPI.KeyRefreshInterval = time.Millisecond }, "key refresh interval"},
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
	for url, want := range map[string]string{
		"https://api.example.com":           "/data-api",
		"https://api.example.com/":          "/data-api",
		"https://api.example.com/rest/":     "/rest",
		"http://localhost:8080/data-api":    "/data-api",
		"https://example.com/a/b/data-api/": "/a/b/data-api",
	} {
		if got := (&DataAPIConfig{URL: url}).prefix(); got != want {
			t.Errorf("prefix(%s) = %s, want %s", url, got, want)
		}
	}
}
