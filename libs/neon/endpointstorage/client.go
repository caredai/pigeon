// Package endpointstorage is a client for Neon's endpoint_storage, which
// keeps per-endpoint objects such as the LFC state computes offload and
// prewarm from (../neon endpoint_storage/src/app.rs). Computes talk to it
// directly with the token in their spec; Pigeon only deletes a purged
// tenant's objects.
package endpointstorage

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/caredai/pigeon/libs/pgident"
)

// TenantTokenFunc signs a token that deletes every object of tenant
// (endpoint_storage DeletePrefixClaims with only tenant_id set).
type TenantTokenFunc func(tenant pgident.TenantID) (string, error)

// Client talks to endpoint_storage at BaseURL, e.g. http://endpoint-storage:9993.
type Client struct {
	BaseURL string
	HTTP    *http.Client
	Token   TenantTokenFunc
}

// DeleteTenant deletes every object of tenant: DELETE /{tenant_id}. Deleting
// a tenant with no objects succeeds.
func (c *Client) DeleteTenant(ctx context.Context, tenant pgident.TenantID) error {
	tok, err := c.Token(tenant)
	if err != nil {
		return fmt.Errorf("endpointstorage: token: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, strings.TrimSuffix(c.BaseURL, "/")+"/"+tenant.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("endpointstorage: delete tenant %s: %w", tenant, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("endpointstorage: delete tenant %s: %s: %s", tenant, resp.Status, strings.TrimSpace(string(body)))
	}
	return nil
}
