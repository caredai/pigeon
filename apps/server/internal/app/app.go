// Package app is Pigeon's composition root: the only place that wires
// infrastructure modules to core ports (architecture §3.1).
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"time"
)

// Role selects which parts of the control plane a process runs.
type Role string

const (
	RoleAll    Role = "all"
	RoleAPI    Role = "api"
	RoleWorker Role = "worker"
)

// ParseRole validates a --role value.
func ParseRole(s string) (Role, error) {
	switch r := Role(s); r {
	case RoleAll, RoleAPI, RoleWorker:
		return r, nil
	}
	return "", fmt.Errorf("unknown role %q (want all, api or worker)", s)
}

// Config is the process configuration.
type Config struct {
	Role     Role
	HTTPAddr string
	Version  string
}

// Run serves until ctx is done. Every role serves /healthz and /readyz; the
// api role will also serve the Connect and REST APIs.
func Run(ctx context.Context, cfg Config, log *slog.Logger) error {
	ln, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		return err
	}
	return serve(ctx, cfg, log, ln)
}

func serve(ctx context.Context, cfg Config, log *slog.Logger, ln net.Listener) error {
	var ready atomic.Bool
	srv := &http.Server{
		Handler:           NewMux(&ready),
		ReadHeaderTimeout: 10 * time.Second,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	ready.Store(true)
	log.Info("pigeon started", "role", cfg.Role, "addr", ln.Addr().String(), "version", cfg.Version)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	ready.Store(false)
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return err
	}
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	log.Info("pigeon stopped")
	return nil
}

// NewMux returns the health endpoints plus whatever each register adds
// (for example hook.Handler.Register). /healthz reports liveness; /readyz
// reports 503 until ready is set and again during shutdown.
func NewMux(ready *atomic.Bool, register ...func(*http.ServeMux)) *http.ServeMux {
	mux := http.NewServeMux()
	for _, r := range register {
		r(mux)
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !ready.Load() {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	return mux
}
