package tenant

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExporterGet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/big" {
			_, _ = w.Write([]byte(strings.Repeat("x", 100)))
			return
		}
		_, _ = w.Write([]byte(`{"keys":[]}`))
	}))
	defer srv.Close()
	ctx := context.Background()

	guarded := NewExporter(ExporterConfig{})
	if _, err := guarded.Get(ctx, srv.URL+"/jwks", 1<<10); err == nil || !strings.Contains(err.Error(), "scheme") {
		t.Fatalf("http without AllowInsecure: %v", err)
	}
	if _, err := guarded.Get(ctx, strings.Replace(srv.URL, "http:", "https:", 1)+"/jwks", 1<<10); !errors.Is(err, ErrForbiddenAddress) {
		t.Fatalf("loopback: %v", err)
	}

	open := NewExporter(ExporterConfig{AllowInsecure: true})
	b, err := open.Get(ctx, srv.URL+"/jwks", 1<<10)
	if err != nil || string(b) != `{"keys":[]}` {
		t.Fatalf("get: %q %v", b, err)
	}
	if _, err := open.Get(ctx, srv.URL+"/big", 10); err == nil {
		t.Fatal("oversized response accepted")
	}
}
