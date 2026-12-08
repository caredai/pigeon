package endpointstorage

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/caredai/pigeon/libs/pgident"
)

func TestDeleteTenant(t *testing.T) {
	tenant, _ := pgident.ParseTenantID("3aa8fcc61f6d357410b7de754b1d9001")
	status := http.StatusOK
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.WriteHeader(status)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL + "/", HTTP: srv.Client(), Token: func(pgident.TenantID) (string, error) { return "tok", nil }}
	if err := c.DeleteTenant(context.Background(), tenant); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodDelete || got.URL.Path != "/3aa8fcc61f6d357410b7de754b1d9001" || got.Header.Get("Authorization") != "Bearer tok" {
		t.Errorf("request %s %s %q", got.Method, got.URL.Path, got.Header.Get("Authorization"))
	}
	status = http.StatusUnauthorized
	if err := c.DeleteTenant(context.Background(), tenant); err == nil {
		t.Fatal("401 accepted")
	}
}
