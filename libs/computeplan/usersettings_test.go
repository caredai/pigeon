package computeplan

import (
	"strings"
	"testing"
)

func TestValidateUserSettings(t *testing.T) {
	ok := map[string]string{
		"log_min_duration_statement":  "250",
		"log_statement":               "ddl",
		"log_lock_waits":              "on",
		"log_temp_files":              "-1",
		"log_autovacuum_min_duration": "0",
		"log_min_messages":            "warning",
	}
	if err := ValidateUserSettings(ok); err != nil {
		t.Fatal(err)
	}
	if err := ValidateUserSettings(nil); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]string{
		"shared_buffers":              "1GB", // not on the list
		"Log_statement":               "all", // names are lower case
		"log_min_duration_statement":  "1s",  // no units
		"log_temp_files":              "-2",  // below -1
		"log_autovacuum_min_duration": "86400001",
		"log_statement":               "every", // not an option
		"log_lock_waits":              "true",  // on or off only
		"log_min_messages":            "debug5",
	} {
		err := ValidateUserSettings(map[string]string{name: v})
		if err == nil || !strings.Contains(err.Error(), "pg_settings") {
			t.Errorf("%s=%s: %v", name, v, err)
		}
	}
}

// Every user setting is applied with a reload: none may need a restart,
// and none may be one the platform sizes.
func TestUserSettingsAreReloadable(t *testing.T) {
	platform := PostgresSettings(Bounds{Min: 0.25, Max: 2}, DefaultLimits)
	for _, name := range UserSettingNames() {
		if RequiresRestart(name) {
			t.Errorf("%s needs a restart", name)
		}
		if _, ok := platform[name]; ok {
			t.Errorf("%s is a platform setting", name)
		}
		if UserSettings[name].Name != name {
			t.Errorf("%s: entry named %q", name, UserSettings[name].Name)
		}
	}
}

func TestUserSettingLibraries(t *testing.T) {
	if got := UserSettingLibraries(map[string]string{"log_lock_waits": "on", "unknown": "x"}); len(got) != 0 {
		t.Fatalf("no library: %v", got)
	}
	got := UserSettingLibraries(map[string]string{"auto_explain.log_min_duration": "100", "auto_explain.log_analyze": "on"})
	if len(got) != 1 || got[0] != "auto_explain" {
		t.Fatalf("auto_explain: %v", got)
	}
	if err := ValidateUserSettings(map[string]string{"auto_explain.log_format": "csv"}); err == nil {
		t.Fatal("bad log_format accepted")
	}
}
