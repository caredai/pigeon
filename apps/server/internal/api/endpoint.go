package api

import (
	"context"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	endpointv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/endpoint/v1"
)

type endpointServer struct{ *Handler }

func (s endpointServer) CreateEndpoint(ctx context.Context, req *endpointv1.CreateEndpointRequest) (*endpointv1.CreateEndpointResponse, error) {
	res, err := s.svc.CreateEndpoint(ctx, idempotency(ctx), control.CreateEndpointInput{
		ProjectID:       req.GetProjectId(),
		BranchID:        req.GetBranchId(),
		Type:            core.EndpointType(enumString("TYPE_", req.GetType())),
		ComputeSettings: settingsFromProto(req.GetSettings()),
	})
	if err != nil {
		return nil, err
	}
	out := &endpointv1.CreateEndpointResponse{}
	out.SetEndpoint(endpointToProto(&res.Endpoint))
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}

func (s endpointServer) GetEndpoint(ctx context.Context, req *endpointv1.GetEndpointRequest) (*endpointv1.GetEndpointResponse, error) {
	e, err := s.svc.GetEndpoint(ctx, req.GetProjectId(), req.GetEndpointId())
	if err != nil {
		return nil, err
	}
	out := &endpointv1.GetEndpointResponse{}
	out.SetEndpoint(endpointToProto(&e))
	return out, nil
}

func (s endpointServer) ListEndpoints(ctx context.Context, req *endpointv1.ListEndpointsRequest) (*endpointv1.ListEndpointsResponse, error) {
	es, err := s.svc.ListEndpoints(ctx, req.GetProjectId(), req.GetBranchId())
	if err != nil {
		return nil, err
	}
	out := &endpointv1.ListEndpointsResponse{}
	out.SetEndpoints(endpointsToProto(es))
	return out, nil
}

func (s endpointServer) UpdateEndpoint(ctx context.Context, req *endpointv1.UpdateEndpointRequest) (*endpointv1.UpdateEndpointResponse, error) {
	in := control.UpdateEndpointInput{ProjectID: req.GetProjectId(), EndpointID: req.GetEndpointId()}
	if req.HasBounds() {
		b := boundsFromProto(req.GetBounds())
		in.Bounds = &b
	}
	if req.HasSuspendTimeoutSeconds() {
		v := req.GetSuspendTimeoutSeconds()
		in.SuspendTimeoutSeconds = &v
	}
	if req.HasPgSettings() {
		v := req.GetPgSettings().GetValues()
		if v == nil {
			v = map[string]string{}
		}
		in.PgSettings = &v
	}
	res, err := s.svc.UpdateEndpoint(ctx, idempotency(ctx), in)
	if err != nil {
		return nil, err
	}
	out := &endpointv1.UpdateEndpointResponse{}
	out.SetEndpoint(endpointToProto(&res.Endpoint))
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}

func (s endpointServer) RestartEndpoint(ctx context.Context, req *endpointv1.RestartEndpointRequest) (*endpointv1.RestartEndpointResponse, error) {
	res, err := s.svc.RestartEndpoint(ctx, idempotency(ctx), req.GetProjectId(), req.GetEndpointId())
	if err != nil {
		return nil, err
	}
	out := &endpointv1.RestartEndpointResponse{}
	out.SetEndpoint(endpointToProto(&res.Endpoint))
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}

func (s endpointServer) DeleteEndpoint(ctx context.Context, req *endpointv1.DeleteEndpointRequest) (*endpointv1.DeleteEndpointResponse, error) {
	res, err := s.svc.DeleteEndpoint(ctx, idempotency(ctx), req.GetProjectId(), req.GetEndpointId())
	if err != nil {
		return nil, err
	}
	out := &endpointv1.DeleteEndpointResponse{}
	out.SetEndpoint(endpointToProto(&res.Endpoint))
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}
