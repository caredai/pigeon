package computeplan

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
)

// UserSetting is one postgresql.conf parameter an endpoint may set through
// its pg_settings (architecture §4.6). Only logging parameters are on the
// list: they let a tenant tune what reaches its telemetry export, such as
// the slow-query threshold, without touching resources Pigeon sizes. Each
// has PostgreSQL context sighup or superuser, so a change is applied with
// a reload (apply_config), never a restart.
type UserSetting struct {
	Name string
	// Enum, if set, lists the accepted values.
	Enum []string
	// Bool accepts on and off.
	Bool bool
	// Min and Max bound an integer value (in the parameter's base unit)
	// when Enum is empty and Bool is false. Unit names that base unit
	// for the documentation; values carry no unit suffix.
	Min, Max int64
	Unit     string
}

// msPerDay bounds the duration thresholds: a statement or autovacuum run
// longer than a day is logged anyway with any threshold up to a day.
const msPerDay = 24 * 60 * 60 * 1000

// UserSettings is the allowlist, by name. auto_explain is not on it: the
// compute preloads only neon (libs/neon/computespec), and auto_explain's
// parameters exist only once the library is loaded.
var UserSettings = map[string]UserSetting{
	// The slow-query log: statements running at least this long (-1 off).
	"log_min_duration_statement": {Name: "log_min_duration_statement", Min: -1, Max: msPerDay, Unit: "ms"},
	"log_statement":              {Name: "log_statement", Enum: []string{"none", "ddl", "mod", "all"}},
	"log_lock_waits":             {Name: "log_lock_waits", Bool: true},
	// Temporary files at least this large (-1 off); the image default
	// is 1 GiB.
	"log_temp_files":              {Name: "log_temp_files", Min: -1, Max: math.MaxInt32, Unit: "kB"},
	"log_autovacuum_min_duration": {Name: "log_autovacuum_min_duration", Min: -1, Max: msPerDay, Unit: "ms"},
	// Debug levels, info and notice are left out: they flood the export.
	"log_min_messages":        {Name: "log_min_messages", Enum: []string{"warning", "error", "log", "fatal", "panic"}},
	"log_min_error_statement": {Name: "log_min_error_statement", Enum: []string{"warning", "error", "log", "fatal", "panic"}},
	// Bind parameters in statement and error logs (-1 whole, 0 none).
	"log_parameter_max_length":          {Name: "log_parameter_max_length", Min: -1, Max: 1 << 20, Unit: "B"},
	"log_parameter_max_length_on_error": {Name: "log_parameter_max_length_on_error", Min: -1, Max: 1 << 20, Unit: "B"},
	"log_checkpoints":                   {Name: "log_checkpoints", Bool: true},
	"log_replication_commands":          {Name: "log_replication_commands", Bool: true},
}

// UserSettingNames returns the allowlist's names, sorted.
func UserSettingNames() []string { return slices.Sorted(maps.Keys(UserSettings)) }

// Validate checks one value.
func (s UserSetting) Validate(v string) error {
	switch {
	case len(s.Enum) > 0:
		if !slices.Contains(s.Enum, v) {
			return fmt.Errorf("%s must be one of %s", s.Name, strings.Join(s.Enum, ", "))
		}
	case s.Bool:
		if v != "on" && v != "off" {
			return fmt.Errorf("%s must be on or off", s.Name)
		}
	default:
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < s.Min || n > s.Max {
			return fmt.Errorf("%s must be an integer from %d to %d (%s)", s.Name, s.Min, s.Max, s.Unit)
		}
	}
	return nil
}

// ValidateUserSettings checks endpoint pg_settings against the allowlist:
// known names (lower case) and values within their bounds. A nil or
// empty map is valid.
func ValidateUserSettings(settings map[string]string) error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(settings)) {
		s, ok := UserSettings[name]
		if !ok {
			errs = append(errs, fmt.Errorf("pg_settings: %q is not a setting endpoints may change", name))
			continue
		}
		if err := s.Validate(settings[name]); err != nil {
			errs = append(errs, fmt.Errorf("pg_settings: %w", err))
		}
	}
	return errors.Join(errs...)
}
