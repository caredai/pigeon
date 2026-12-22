package app

import (
	"fmt"
	"slices"
	"strings"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/neon/computespec"
	"github.com/caredai/pigeon/libs/neon/extensions"
	capabilityv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/capability/v1"
)

// capabilities builds GetCapabilities' answer from the configuration:
// PostgreSQL 19 with its image's extensions (libs/neon/extensions), any
// configured remote extension index, preloads, Neon's compute limits, the
// pg_settings allowlist, and the optional features cfg configures.
func capabilities(cfg *Config, remoteExt *computespec.RemoteExtSpec) (*capabilityv1.Capabilities, error) {
	unstable := computespec.UnstableExtensions()
	exts, ok, err := extensions.Catalog(core.PgVersionGA, unstable)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("no extension catalog for PostgreSQL %d", core.PgVersionGA)
	}
	if remoteExt != nil {
		controls := make(map[string]string, len(remoteExt.ExtensionData))
		for _, name := range remoteExt.Names() {
			for file, content := range remoteExt.ExtensionData[name].ControlData {
				controls[file] = content
			}
		}
		exts = extensions.MergeRemote(exts, controls, unstable)
	}
	v := &capabilityv1.PostgresVersion{}
	v.SetVersion(core.PgVersionGA)
	v.SetDefault(true)
	v.SetPreloadedLibraries(computespec.PreloadedLibraries(core.PgVersionGA, cfg.PreloadLibraries))
	anon := false
	for i := range exts {
		e := &exts[i]
		if !e.Creatable() {
			continue
		}
		anon = anon || e.Name == "anon"
		x := &capabilityv1.Extension{}
		x.SetName(e.Name)
		x.SetDefaultVersion(e.DefaultVersion)
		x.SetDescription(e.Comment)
		x.SetRequires(e.Requires)
		x.SetPreloadLibrary(e.PreloadLibrary)
		x.SetUnstable(e.Unstable)
		x.SetRemote(e.Remote)
		v.SetExtensions(append(v.GetExtensions(), x))
	}

	l := computeplan.DefaultLimits
	limits := &capabilityv1.ComputeLimits{}
	limits.SetMinCu(float64(l.MinCU))
	limits.SetMaxAutoscalingCu(float64(l.MaxAutoscalingCU))
	limits.SetMaxAutoscalingSpan(float64(l.MaxSpan))
	limits.SetMinFixedCu(float64(l.MinFixedCU))
	limits.SetMaxFixedCu(float64(l.MaxFixedCU))

	names := make([]string, 0, len(computeplan.UserSettings))
	for name := range computeplan.UserSettings {
		names = append(names, name)
	}
	slices.Sort(names)
	settings := make([]*capabilityv1.PostgresSetting, 0, len(names))
	for _, name := range names {
		u := computeplan.UserSettings[name]
		s := &capabilityv1.PostgresSetting{}
		s.SetName(name)
		switch {
		case len(u.Enum) > 0:
			s.SetValues(u.Enum)
		case u.Bool:
			s.SetBoolean(true)
		default:
			s.SetMin(u.Min)
			s.SetMax(u.Max)
			s.SetUnit(u.Unit)
		}
		s.SetLibrary(u.Library)
		settings = append(settings, s)
	}

	f := &capabilityv1.Features{}
	f.SetAnonymizedBranches(anon)
	f.SetDataApi(cfg.DataAPI.enabled())
	f.SetTelemetryExport(strings.TrimSpace(cfg.TenantTelemetry.SecretsKey) != "")
	f.SetTimeTravel(cfg.Storage.ControllerURL != "")
	f.SetRemoteExtensions(cfg.RemoteExtensions.BaseURL != "")

	out := &capabilityv1.Capabilities{}
	out.SetPostgresVersions([]*capabilityv1.PostgresVersion{v})
	out.SetCompute(limits)
	out.SetPostgresSettings(settings)
	out.SetFeatures(f)
	return out, nil
}
