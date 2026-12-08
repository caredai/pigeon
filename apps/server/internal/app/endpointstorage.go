package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/crypto"
	"github.com/caredai/pigeon/libs/neon/endpointstorage"
	"github.com/caredai/pigeon/libs/pgident"
)

const endpointStorageTimeout = 30 * time.Second

// endpointStorageURL is where Pigeon reaches endpoint_storage: URL, or
// http://Addr when only the computes' address is set.
func (c EndpointStorageConfig) endpointStorageURL() string {
	if c.URL != "" {
		return c.URL
	}
	return "http://" + c.Addr
}

// tenantCleanup deletes a tenant's endpoint_storage objects (offloaded LFC
// state) after storage deletes the tenant, so delete_tenant leaves nothing
// behind. A tenant storage reports gone (core.ErrNotFound, a retry) is
// cleaned too; the object deletion is idempotent.
type tenantCleanup struct {
	core.Storage
	objects *endpointstorage.Client
}

// DeleteTenant implements core.Storage.
func (s tenantCleanup) DeleteTenant(ctx context.Context, tenant pgident.TenantID) error {
	err := s.Storage.DeleteTenant(ctx, tenant)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return err
	}
	if cerr := s.objects.DeleteTenant(ctx, tenant); cerr != nil {
		return fmt.Errorf("delete endpoint_storage objects: %w", cerr)
	}
	return err
}

// withEndpointStorage wraps storage with tenantCleanup when endpoint_storage
// is configured.
func withEndpointStorage(storage core.Storage, cfg EndpointStorageConfig, signer *crypto.Signer) core.Storage {
	if cfg.Addr == "" && cfg.URL == "" {
		return storage
	}
	return tenantCleanup{Storage: storage, objects: &endpointstorage.Client{
		BaseURL: cfg.endpointStorageURL(),
		HTTP:    &http.Client{Timeout: endpointStorageTimeout},
		Token: func(tenant pgident.TenantID) (string, error) {
			return signer.EndpointStorageTenantToken(tenant.String(), time.Now(), time.Minute)
		},
	}}
}
