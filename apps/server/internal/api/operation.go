package api

import (
	"context"

	"github.com/caredai/pigeon/libs/control"
	operationv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/operation/v1"
)

type operationServer struct{ *Handler }

func (s operationServer) GetOperation(ctx context.Context, req *operationv1.GetOperationRequest) (*operationv1.GetOperationResponse, error) {
	op, err := s.svc.GetOperation(ctx, req.GetProjectId(), req.GetOperationId())
	if err != nil {
		return nil, err
	}
	out := &operationv1.GetOperationResponse{}
	out.SetOperation(operationToProto(&op))
	return out, nil
}

func (s operationServer) ListOperations(ctx context.Context, req *operationv1.ListOperationsRequest) (*operationv1.ListOperationsResponse, error) {
	before, err := parsePageToken(req.GetPageToken())
	if err != nil {
		return nil, err
	}
	ops, err := s.svc.ListOperations(ctx, control.ListOperationsParams{
		ProjectID: req.GetProjectId(), BeforeID: before, PageSize: int(req.GetPageSize()),
	})
	if err != nil {
		return nil, err
	}
	out := &operationv1.ListOperationsResponse{}
	out.SetOperations(operationsToProto(ops))
	if len(ops) > 0 {
		if tok := nextPageToken(len(ops), int(req.GetPageSize()), ops[len(ops)-1].ID); tok != "" {
			out.SetNextPageToken(tok)
		}
	}
	return out, nil
}
