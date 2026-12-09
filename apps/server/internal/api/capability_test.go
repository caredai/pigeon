package api

import (
	"context"
	"net/http"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/caredai/pigeon/libs/control"
	capabilityv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/capability/v1"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/capability/v1/capabilityv1connect"
)

func TestGetCapabilities(t *testing.T) {
	caps := &capabilityv1.Capabilities{}
	f := &capabilityv1.Features{}
	f.SetDataApi(true)
	caps.SetFeatures(f)
	c := newClientsWith(t, testToken, func(_ *control.Config, a *Config) { a.Capabilities = caps })
	cl := capabilityv1connect.NewCapabilityServiceClient(c.hc, c.url)
	got, err := cl.GetCapabilities(context.Background(), &capabilityv1.GetCapabilitiesRequest{})
	if err != nil || !got.GetCapabilities().GetFeatures().GetDataApi() {
		t.Fatalf("connect: %v %v", got, err)
	}
	status, body := c.rest(t, http.MethodGet, "/v1/capabilities", testToken, "", nil)
	var resp capabilityv1.GetCapabilitiesResponse
	if err := protojson.Unmarshal(body, &resp); status != http.StatusOK || err != nil || !resp.GetCapabilities().GetFeatures().GetDataApi() {
		t.Fatalf("rest: %d %s %v", status, body, err)
	}
	// Authenticated like every other RPC.
	status, _ = c.rest(t, http.MethodGet, "/v1/capabilities", "", "", nil)
	if status != http.StatusUnauthorized {
		t.Errorf("without a token: %d", status)
	}

	none := newClients(t, testToken)
	_, err = capabilityv1connect.NewCapabilityServiceClient(none.hc, none.url).GetCapabilities(context.Background(), &capabilityv1.GetCapabilitiesRequest{})
	wantCode(t, "unconfigured", err, connect.CodeUnimplemented)
}
