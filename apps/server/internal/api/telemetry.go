package api

import (
	"context"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	projectv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1"
)

type telemetryServer struct{ *Handler }

func (s telemetryServer) SetTelemetryExport(ctx context.Context, req *projectv1.SetTelemetryExportRequest) (*projectv1.SetTelemetryExportResponse, error) {
	res, err := s.svc.SetTelemetryExport(ctx, idempotency(ctx), control.SetTelemetryExportInput{
		ProjectID:          req.GetProjectId(),
		OTLPEndpoint:       req.GetOtlpEndpoint(),
		Protocol:           telemetryProtocolFromProto(req.GetProtocol()),
		Headers:            req.GetHeaders(),
		KeepHeaders:        req.GetKeepHeaders(),
		ResourceAttributes: req.GetResourceAttributes(),
		Metrics:            req.GetMetrics(),
		Logs:               req.GetLogs(),
	})
	if err != nil {
		return nil, err
	}
	out := &projectv1.SetTelemetryExportResponse{}
	out.SetExport(telemetryExportToProto(&res.Export))
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}

func (s telemetryServer) GetTelemetryExport(ctx context.Context, req *projectv1.GetTelemetryExportRequest) (*projectv1.GetTelemetryExportResponse, error) {
	e, err := s.svc.GetTelemetryExport(ctx, req.GetProjectId())
	if err != nil {
		return nil, err
	}
	out := &projectv1.GetTelemetryExportResponse{}
	out.SetExport(telemetryExportToProto(&e))
	return out, nil
}

func (s telemetryServer) DeleteTelemetryExport(ctx context.Context, req *projectv1.DeleteTelemetryExportRequest) (*projectv1.DeleteTelemetryExportResponse, error) {
	res, err := s.svc.DeleteTelemetryExport(ctx, idempotency(ctx), req.GetProjectId())
	if err != nil {
		return nil, err
	}
	out := &projectv1.DeleteTelemetryExportResponse{}
	out.SetExport(telemetryExportToProto(&res.Export))
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}

// telemetryExportToProto converts an export; header values never leave
// the service.
func telemetryExportToProto(e *core.TelemetryExport) *projectv1.TelemetryExport {
	out := &projectv1.TelemetryExport{}
	out.SetProjectId(e.ProjectID)
	out.SetOtlpEndpoint(e.OTLPEndpoint)
	out.SetHeaderNames(e.HeaderNames)
	out.SetMetrics(e.Metrics)
	out.SetLogs(e.Logs)
	out.SetProtocol(telemetryProtocolToProto(e.Protocol))
	if len(e.ResourceAttributes) > 0 {
		out.SetResourceAttributes(e.ResourceAttributes)
	}
	out.SetCreateTime(timestamp(e.CreatedAt))
	out.SetUpdateTime(timestamp(e.UpdatedAt))
	return out
}

func telemetryProtocolFromProto(p projectv1.TelemetryProtocol) core.TelemetryProtocol {
	switch p {
	case projectv1.TelemetryProtocol_TELEMETRY_PROTOCOL_OTLP_GRPC:
		return core.TelemetryProtocolOTLPGRPC
	case projectv1.TelemetryProtocol_TELEMETRY_PROTOCOL_DATADOG:
		return core.TelemetryProtocolDatadog
	case projectv1.TelemetryProtocol_TELEMETRY_PROTOCOL_OTLP_HTTP:
		return core.TelemetryProtocolOTLPHTTP
	default:
		return ""
	}
}

func telemetryProtocolToProto(p core.TelemetryProtocol) projectv1.TelemetryProtocol {
	switch p.Effective() {
	case core.TelemetryProtocolOTLPGRPC:
		return projectv1.TelemetryProtocol_TELEMETRY_PROTOCOL_OTLP_GRPC
	case core.TelemetryProtocolDatadog:
		return projectv1.TelemetryProtocol_TELEMETRY_PROTOCOL_DATADOG
	default:
		return projectv1.TelemetryProtocol_TELEMETRY_PROTOCOL_OTLP_HTTP
	}
}
