package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
)

// SetTelemetryExportInput configures where a project's tenant telemetry
// goes (architecture §4.6).
type SetTelemetryExportInput struct {
	ProjectID string
	// OTLPEndpoint is the receiver base URL; https unless the server
	// allows plain http (Config.AllowInsecureTelemetry).
	OTLPEndpoint string
	// Protocol selects the wire format (default TelemetryProtocolOTLPHTTP).
	Protocol core.TelemetryProtocol
	// Headers are sent with every export request, typically the
	// receiver's credentials. They replace the stored ones, unless
	// KeepHeaders is set.
	Headers map[string]string
	// KeepHeaders keeps the stored headers (Headers must be empty). It
	// is refused when OTLPEndpoint changes, so stored credentials are
	// never sent to a URL they were not given for.
	KeepHeaders bool
	// ResourceAttributes are optional custom OTLP resource attributes (or
	// Datadog tags) merged into exported metrics and logs.
	ResourceAttributes map[string]string
	Metrics            bool
	Logs               bool
}

// TelemetryExportResult is a project's export and the Operations a change
// scheduled. Export.SealedHeaders is always nil: header values never leave
// the service.
type TelemetryExportResult struct {
	Export     core.TelemetryExport
	Operations []core.Operation
}

// telemetryAAD binds sealed headers to their project.
func telemetryAAD(projectID string) []byte { return []byte("pigeon/telemetry-export/" + projectID) }

// OpenTelemetryHeaders returns the header values of an export, sealed
// with box.
func OpenTelemetryHeaders(box core.SecretBox, e *core.TelemetryExport) (map[string]string, error) {
	if len(e.SealedHeaders) == 0 {
		return nil, nil
	}
	if box == nil {
		return nil, fmt.Errorf("control: telemetry export of project %s has sealed headers but no secrets key is configured", e.ProjectID)
	}
	pt, err := box.Open(e.SealedHeaders, telemetryAAD(e.ProjectID))
	if err != nil {
		return nil, fmt.Errorf("control: telemetry export of project %s: %w", e.ProjectID, err)
	}
	var h map[string]string
	if err := json.Unmarshal(pt, &h); err != nil {
		return nil, fmt.Errorf("control: telemetry export of project %s: headers: %w", e.ProjectID, err)
	}
	return h, nil
}

// validate checks the input on its own.
func (in *SetTelemetryExportInput) validate(allowInsecure bool) error {
	if err := core.ValidateOTLPEndpoint(in.OTLPEndpoint); err != nil {
		return err
	}
	if u, _ := url.Parse(in.OTLPEndpoint); u.Scheme != "https" && !allowInsecure {
		return invalidf("otlp_endpoint must be an https URL")
	}
	if !in.Protocol.Valid() {
		return invalidf("unknown telemetry protocol %q", in.Protocol)
	}
	if !in.Metrics && !in.Logs {
		return invalidf("a telemetry export needs metrics, logs or both")
	}
	if in.KeepHeaders && len(in.Headers) > 0 {
		return invalidf("keep_headers and headers are exclusive")
	}
	if err := core.ValidateResourceAttributes(in.ResourceAttributes); err != nil {
		return err
	}
	return core.ValidateTelemetryHeaders(in.Headers)
}

// SetTelemetryExport creates or replaces a project's telemetry export.
// Header values are sealed with Config.Secrets; with headers and no
// Secrets the call fails with FAILED_PRECONDITION. When the logs switch
// changes, it schedules apply_config for every running compute of the
// project, so compute_ctl starts or stops forwarding Postgres logs
// (ComputeSpec logs_export_host); metrics follow at the next scrape.
func (s *Service) SetTelemetryExport(ctx context.Context, idem Idempotency, in SetTelemetryExportInput) (TelemetryExportResult, error) {
	if err := in.validate(s.cfg.AllowInsecureTelemetry); err != nil {
		return TelemetryExportResult{}, err
	}
	var sealed []byte
	names := []string{}
	for name := range in.Headers {
		names = append(names, http.CanonicalHeaderKey(name))
	}
	slices.Sort(names)
	if len(in.Headers) > 0 {
		if s.cfg.Secrets == nil {
			return TelemetryExportResult{}, fmt.Errorf("%w: telemetry export headers need a secrets key on the server", core.ErrFailedPrecondition)
		}
		canonical := make(map[string]string, len(in.Headers))
		for name, v := range in.Headers {
			canonical[http.CanonicalHeaderKey(name)] = v
		}
		pt, err := json.Marshal(canonical)
		if err != nil {
			return TelemetryExportResult{}, err
		}
		if sealed, err = s.cfg.Secrets.Seal(pt, telemetryAAD(in.ProjectID)); err != nil {
			return TelemetryExportResult{}, fmt.Errorf("control: seal telemetry headers: %w", err)
		}
	}
	// Exclude raw secret header values from the idempotency request hash;
	// keep only the sorted canonical header names alongside the other fields.
	idemIn := struct {
		ProjectID          string
		OTLPEndpoint       string
		Protocol           core.TelemetryProtocol
		HeaderNames        []string
		KeepHeaders        bool
		ResourceAttributes map[string]string
		Metrics            bool
		Logs               bool
	}{
		ProjectID:          in.ProjectID,
		OTLPEndpoint:       in.OTLPEndpoint,
		Protocol:           in.Protocol.Effective(),
		HeaderNames:        names,
		KeepHeaders:        in.KeepHeaders,
		ResourceAttributes: in.ResourceAttributes,
		Metrics:            in.Metrics,
		Logs:               in.Logs,
	}
	return mutate(s, ctx, idem, "SetTelemetryExport", idemIn, func(tx core.Tx, at time.Time) (TelemetryExportResult, error) {
		p, err := lockLiveProject(ctx, tx, in.ProjectID)
		if err != nil {
			return TelemetryExportResult{}, err
		}
		var resAttrs map[string]string
		if len(in.ResourceAttributes) > 0 {
			resAttrs = maps.Clone(in.ResourceAttributes)
		}
		e := core.TelemetryExport{
			ProjectID: p.ID, OTLPEndpoint: in.OTLPEndpoint, Protocol: in.Protocol.Effective(), HeaderNames: names, SealedHeaders: sealed,
			ResourceAttributes: resAttrs, Metrics: in.Metrics, Logs: in.Logs, CreatedAt: at, UpdatedAt: at,
		}
		if len(names) == 0 {
			e.HeaderNames = nil
		}
		old, err := tx.GetTelemetryExport(ctx, p.ID)
		switch {
		case err == nil:
			e.CreatedAt = old.CreatedAt
		case !isNotFound(err):
			return TelemetryExportResult{}, err
		}
		if in.KeepHeaders {
			if err != nil || old.OTLPEndpoint != in.OTLPEndpoint {
				return TelemetryExportResult{}, invalidf("keep_headers needs a stored export with the same otlp_endpoint")
			}
			e.HeaderNames, e.SealedHeaders = old.HeaderNames, old.SealedHeaders
		}
		if err := tx.PutTelemetryExport(ctx, &e); err != nil {
			return TelemetryExportResult{}, err
		}
		ops := []core.Operation{}
		if old.Logs != e.Logs {
			if ops, err = s.scheduleProjectApplyConfig(ctx, tx, &p, at); err != nil {
				return TelemetryExportResult{}, err
			}
		}
		e.SealedHeaders = nil
		return TelemetryExportResult{Export: e, Operations: ops}, nil
	})
}

// GetTelemetryExport returns a live project's telemetry export, without
// header values.
func (s *Service) GetTelemetryExport(ctx context.Context, projectID string) (core.TelemetryExport, error) {
	return read(s, ctx, func(tx core.Tx) (core.TelemetryExport, error) {
		if _, err := liveProject(ctx, tx, projectID); err != nil {
			return core.TelemetryExport{}, err
		}
		e, err := tx.GetTelemetryExport(ctx, projectID)
		e.SealedHeaders = nil
		return e, err
	})
}

// DeleteTelemetryExport stops a project's telemetry export; with logs on,
// it schedules apply_config like SetTelemetryExport. NOT_FOUND when the
// project has none.
func (s *Service) DeleteTelemetryExport(ctx context.Context, idem Idempotency, projectID string) (TelemetryExportResult, error) {
	in := struct{ ProjectID string }{projectID}
	return mutate(s, ctx, idem, "DeleteTelemetryExport", in, func(tx core.Tx, at time.Time) (TelemetryExportResult, error) {
		p, err := lockLiveProject(ctx, tx, projectID)
		if err != nil {
			return TelemetryExportResult{}, err
		}
		old, err := tx.GetTelemetryExport(ctx, p.ID)
		if err != nil {
			return TelemetryExportResult{}, err
		}
		if err := tx.DeleteTelemetryExport(ctx, p.ID); err != nil {
			return TelemetryExportResult{}, err
		}
		ops := []core.Operation{}
		if old.Logs {
			if ops, err = s.scheduleProjectApplyConfig(ctx, tx, &p, at); err != nil {
				return TelemetryExportResult{}, err
			}
		}
		old.SealedHeaders = nil
		return TelemetryExportResult{Export: old, Operations: ops}, nil
	})
}

// TelemetryTarget is what the tenant telemetry pipeline needs of one
// project: its export with the header values, and its endpoints.
type TelemetryTarget struct {
	Export  core.TelemetryExport
	Headers map[string]string
	// Endpoints are the project's endpoints whose compute may be running
	// (starting, active, restarting or suspending).
	Endpoints []core.Endpoint
	// Err is set when the headers cannot be opened (for example, the
	// secrets key changed); the project should not be exported to.
	Err error
}

// telemetryPage is how many exports TelemetryTargets reads per
// transaction.
const telemetryPage = 200

// TelemetryTargets returns the telemetry export of every live project,
// in project ID order. It reads them in pages, each in its own
// transaction.
func (s *Service) TelemetryTargets(ctx context.Context) ([]TelemetryTarget, error) {
	var out []TelemetryTarget
	after := ""
	for {
		page, err := read(s, ctx, func(tx core.Tx) ([]TelemetryTarget, error) {
			es, err := tx.ListTelemetryExports(ctx, after, telemetryPage)
			if err != nil {
				return nil, err
			}
			page := make([]TelemetryTarget, 0, len(es))
			for _, e := range es {
				eps, err := tx.ListEndpoints(ctx, e.ProjectID, "")
				if err != nil {
					return nil, err
				}
				t := TelemetryTarget{Export: e}
				for _, ep := range eps {
					switch ep.State {
					case core.ComputeStarting, core.ComputeActive, core.ComputeRestarting, core.ComputeSuspending:
						t.Endpoints = append(t.Endpoints, ep)
					}
				}
				t.Headers, t.Err = OpenTelemetryHeaders(s.cfg.Secrets, &e)
				t.Export.SealedHeaders = nil
				page = append(page, t)
			}
			return page, nil
		})
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		if len(page) < telemetryPage {
			return out, nil
		}
		after = page[len(page)-1].Export.ProjectID
	}
}

// scheduleProjectApplyConfig schedules apply_config for every endpoint of
// the project whose compute is starting, active or restarting. Idle
// computes pull the current spec when they start.
func (s *Service) scheduleProjectApplyConfig(ctx context.Context, tx core.Tx, p *core.Project, at time.Time) ([]core.Operation, error) {
	eps, err := tx.ListEndpoints(ctx, p.ID, "")
	if err != nil {
		return nil, err
	}
	var ops []pendingOp
	for _, e := range eps {
		switch e.State {
		case core.ComputeStarting, core.ComputeActive, core.ComputeRestarting:
			ops = append(ops, newOp(at, p.ID, e.BranchID, e.ID, core.ActionApplyConfig))
		}
	}
	if len(ops) == 0 {
		return []core.Operation{}, nil
	}
	return s.schedule(ctx, tx, p.ID, ops...)
}

// userSettings validates and copies endpoint pg_settings; empty is nil.
func userSettings(m map[string]string) (map[string]string, error) {
	if err := validateUserSettings(m); err != nil {
		return nil, err
	}
	if len(m) == 0 {
		return nil, nil
	}
	return maps.Clone(m), nil
}

func validateUserSettings(m map[string]string) error {
	if err := computeplan.ValidateUserSettings(m); err != nil {
		return fmt.Errorf("%w: %w", core.ErrInvalidArgument, err)
	}
	return nil
}

func isNotFound(err error) bool { return errors.Is(err, core.ErrNotFound) }

// applyTelemetry adds the endpoint's tenant pg_settings to the compute's
// settings, with the libraries they need preloaded, and, when the project exports logs and the server runs a log
// collector, the logs export host.
func (c *Computes) applyTelemetry(ctx context.Context, tx core.Tx, out *ComputeConfig) error {
	maps.Copy(out.Settings, out.Endpoint.PgSettings)
	for _, lib := range computeplan.UserSettingLibraries(out.Endpoint.PgSettings) {
		if !slices.Contains(out.PreloadLibraries, lib) {
			out.PreloadLibraries = append(out.PreloadLibraries, lib)
		}
	}
	if c.cfg.LogsExportHost == "" {
		return nil
	}
	te, err := tx.GetTelemetryExport(ctx, out.Project.ID)
	switch {
	case isNotFound(err):
		return nil
	case err != nil:
		return err
	}
	if te.Logs {
		out.LogsExportHost = c.cfg.LogsExportHost
	}
	return nil
}
