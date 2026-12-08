package controltest

import (
	"context"
	"slices"

	"github.com/caredai/pigeon/libs/core"
)

// GetTelemetryExport implements core.Tx.
func (tx *Tx) GetTelemetryExport(_ context.Context, projectID string) (core.TelemetryExport, error) {
	e, ok := tx.st.telemetry[projectID]
	if !ok {
		return core.TelemetryExport{}, notFound("telemetry export of project", projectID)
	}
	return e, nil
}

// PutTelemetryExport implements core.Tx.
func (tx *Tx) PutTelemetryExport(_ context.Context, e *core.TelemetryExport) error {
	if err := tx.write(); err != nil {
		return err
	}
	if _, ok := tx.st.projects[e.ProjectID]; !ok {
		return notFound("project", e.ProjectID)
	}
	v := *e
	v.HeaderNames = slices.Clone(e.HeaderNames)
	v.SealedHeaders = slices.Clone(e.SealedHeaders)
	if old, ok := tx.st.telemetry[e.ProjectID]; ok {
		v.CreatedAt = old.CreatedAt
	}
	tx.st.telemetry[e.ProjectID] = v
	return nil
}

// DeleteTelemetryExport implements core.Tx.
func (tx *Tx) DeleteTelemetryExport(_ context.Context, projectID string) error {
	if err := tx.write(); err != nil {
		return err
	}
	if _, ok := tx.st.telemetry[projectID]; !ok {
		return notFound("telemetry export of project", projectID)
	}
	delete(tx.st.telemetry, projectID)
	return nil
}

// ListTelemetryExports implements core.Tx.
func (tx *Tx) ListTelemetryExports(_ context.Context, afterProjectID string, limit int) ([]core.TelemetryExport, error) {
	out := sortedByID(tx.st.telemetry, func(e core.TelemetryExport) bool {
		p, ok := tx.st.projects[e.ProjectID]
		return ok && p.DeletedAt == nil && e.ProjectID > afterProjectID
	}, func(e core.TelemetryExport) string { return e.ProjectID })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
