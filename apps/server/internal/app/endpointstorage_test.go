package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/crypto"
	"github.com/caredai/pigeon/libs/pgident"
)

type deleteOnly struct {
	core.Storage
	err error
}

func (d deleteOnly) DeleteTenant(context.Context, pgident.TenantID) error { return d.err }

func TestTenantCleanup(t *testing.T) {
	signer, err := crypto.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	var deletes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deletes = append(deletes, r.Method+" "+r.URL.Path)
	}))
	defer srv.Close()
	tenant, _ := pgident.ParseTenantID("3aa8fcc61f6d357410b7de754b1d9001")
	cfg := EndpointStorageConfig{URL: srv.URL}

	if s := withEndpointStorage(deleteOnly{}, EndpointStorageConfig{}, signer); s != (deleteOnly{}) {
		t.Fatal("wrapped without endpoint_storage")
	}
	if err := withEndpointStorage(deleteOnly{}, cfg, signer).DeleteTenant(context.Background(), tenant); err != nil {
		t.Fatal(err)
	}
	gone := withEndpointStorage(deleteOnly{err: core.ErrNotFound}, cfg, signer)
	if err := gone.DeleteTenant(context.Background(), tenant); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("retry after storage deleted the tenant: %v", err)
	}
	failing := withEndpointStorage(deleteOnly{err: errors.New("storcon down")}, cfg, signer)
	if err := failing.DeleteTenant(context.Background(), tenant); err == nil {
		t.Fatal("storage failure hidden")
	}
	if len(deletes) != 2 || deletes[0] != "DELETE /"+tenant.String() {
		t.Fatalf("endpoint_storage calls %v", deletes)
	}
}
