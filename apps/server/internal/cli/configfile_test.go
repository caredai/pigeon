package cli

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/caredai/pigeon/apps/server/internal/app"
)

func TestTOMLConfigPrecedenceAndMultipleAPITokens(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "pigeon.toml")
	content := `# pigeon.toml test config
role = "api"
http_addr = ":9090"
region_id = "us-east-1"
preload_libraries = ["pg_stat_statements", "pg_cron"]

[neonvm]
warm_pool_size = 4
extra_network = true
`
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	var got app.Config
	var stdout, stderr bytes.Buffer
	env := map[string]string{
		"PIGEON_CONFIG":     cfgPath,
		"PIGEON_REGION_ID":  "eu-west-1", // env overrides TOML
		"PIGEON_API_TOKEN":  "primary-key",
		"PIGEON_API_TOKENS": "rot-key-1, rot-key-2",
	}
	root := newRoot(&stdout, &stderr, func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}, func(_ context.Context, c app.Config, _ *slog.Logger) error {
		got = c
		return nil
	}, nil)
	// CLI flag overrides both env and TOML.
	root.SetArgs([]string{"serve", "--http-addr", ":7070"})
	if err := root.Execute(); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if got.Role != app.RoleAPI {
		t.Errorf("role = %q, want api", got.Role)
	}
	if got.HTTPAddr != ":7070" {
		t.Errorf("http_addr = %q, want :7070 (CLI flag override)", got.HTTPAddr)
	}
	if got.RegionID != "eu-west-1" {
		t.Errorf("region_id = %q, want eu-west-1 (env override)", got.RegionID)
	}
	if !slices.Equal(got.PreloadLibraries, []string{"pg_stat_statements", "pg_cron"}) {
		t.Errorf("preload_libraries = %v", got.PreloadLibraries)
	}
	if got.NeonVM.WarmPoolSize != 4 || !got.NeonVM.ExtraNetwork {
		t.Errorf("neonvm = %+v", got.NeonVM)
	}
	if got.APIToken != "primary-key" || !slices.Equal(got.APITokens, []string{"rot-key-1", "rot-key-2"}) {
		t.Errorf("api tokens = %q %v", got.APIToken, got.APITokens)
	}
}
