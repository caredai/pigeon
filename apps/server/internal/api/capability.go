package api

import (
	"context"

	connect "connectrpc.com/connect/v2"

	capabilityv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/capability/v1"
)

// capabilityServer serves the deployment's capabilities (Config.Capabilities).
type capabilityServer struct{ h *Handler }

func (s capabilityServer) GetCapabilities(context.Context, *capabilityv1.GetCapabilitiesRequest) (*capabilityv1.GetCapabilitiesResponse, error) {
	if s.h.capabilities == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, "capabilities are not configured")
	}
	out := &capabilityv1.GetCapabilitiesResponse{}
	out.SetCapabilities(s.h.capabilities)
	return out, nil
}
