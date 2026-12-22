package store

import (
	"context"
	"slices"

	"github.com/google/uuid"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/store/db"
)

func toTelemetryExport(r db.ProjectTelemetryExport) core.TelemetryExport {
	e := core.TelemetryExport{
		ProjectID:     r.ProjectID.String(),
		OTLPEndpoint:  r.OtlpEndpoint,
		Protocol:      core.TelemetryProtocol(r.Protocol),
		HeaderNames:   slices.Clone(r.HeaderNames),
		SealedHeaders: r.SealedHeaders,
		Metrics:       r.Metrics,
		Logs:          r.Logs,
		CreatedAt:     utc(r.CreatedAt),
		UpdatedAt:     utc(r.UpdatedAt),
	}
	if len(e.HeaderNames) == 0 {
		e.HeaderNames = nil
	}
	return e
}

// GetTelemetryExport implements core.Tx.
func (t *Tx) GetTelemetryExport(ctx context.Context, projectID string) (core.TelemetryExport, error) {
	pid, err := parseID("project", projectID)
	if err != nil {
		return core.TelemetryExport{}, err
	}
	r, err := t.q.GetTelemetryExport(ctx, pid)
	if err != nil {
		return core.TelemetryExport{}, mapErr(err, "telemetry export of project %s", projectID)
	}
	return toTelemetryExport(r), nil
}

// PutTelemetryExport implements core.Tx.
func (t *Tx) PutTelemetryExport(ctx context.Context, e *core.TelemetryExport) error {
	pid, err := parseID("project", e.ProjectID)
	if err != nil {
		return err
	}
	names := e.HeaderNames
	if names == nil {
		names = []string{}
	}
	return mapErr(t.q.PutTelemetryExport(ctx, db.PutTelemetryExportParams{
		ProjectID: pid, OtlpEndpoint: e.OTLPEndpoint, Protocol: string(e.Protocol.Effective()),
		HeaderNames: names, SealedHeaders: e.SealedHeaders,
		Metrics: e.Metrics, Logs: e.Logs, CreatedAt: e.CreatedAt, UpdatedAt: e.UpdatedAt,
	}), "put telemetry export of project %s", e.ProjectID)
}

// DeleteTelemetryExport implements core.Tx.
func (t *Tx) DeleteTelemetryExport(ctx context.Context, projectID string) error {
	pid, err := parseID("project", projectID)
	if err != nil {
		return err
	}
	n, err := t.q.DeleteTelemetryExport(ctx, pid)
	return affected(n, err, "telemetry export of project %s", projectID)
}

// ListTelemetryExports implements core.Tx.
func (t *Tx) ListTelemetryExports(ctx context.Context, afterProjectID string, limit int) ([]core.TelemetryExport, error) {
	var after *uuid.UUID
	if afterProjectID != "" {
		id, err := parseID("project", afterProjectID)
		if err != nil {
			return nil, err
		}
		after = &id
	}
	rows, err := t.q.ListTelemetryExports(ctx, db.ListTelemetryExportsParams{AfterProjectID: after, MaxRows: int32(limit)})
	if err != nil {
		return nil, mapErr(err, "list telemetry exports")
	}
	out := make([]core.TelemetryExport, 0, len(rows))
	for _, r := range rows {
		out = append(out, toTelemetryExport(r))
	}
	return out, nil
}
