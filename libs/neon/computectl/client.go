// Package computectl is a client for compute_ctl's external HTTP API
// (compute_tools/src/http/server.rs, Server::External). Pigeon polls
// /status for suspend decisions, pushes live config with /configure,
// suspends with /terminate, and reads schema dumps for schema-only
// branches from /database_schema.
package computectl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// TokenFunc returns a bearer token bound to computeID
// ({compute_id, aud: ["compute"], exp}).
type TokenFunc func(ctx context.Context, computeID string) (string, error)

// Client talks to one compute_ctl. BaseURL is the external server, e.g.
// http://<extraNetIP>:3080.
type Client struct {
	BaseURL   string
	ComputeID string
	HTTP      *http.Client
	Token     TokenFunc
}

// Status is compute_api::responses::ComputeStatus.
type Status string

const (
	StatusEmpty                       Status = "empty"
	StatusConfigurationPending        Status = "configuration_pending"
	StatusInit                        Status = "init"
	StatusRunning                     Status = "running"
	StatusConfiguration               Status = "configuration"
	StatusFailed                      Status = "failed"
	StatusTerminationPendingFast      Status = "termination_pending_fast"
	StatusTerminationPendingImmediate Status = "termination_pending_immediate"
	StatusTerminated                  Status = "terminated"
	StatusRefreshConfigurationPending Status = "refresh_configuration_pending"
	StatusRefreshConfiguration        Status = "refresh_configuration"
)

// StatusResponse is compute_api::responses::ComputeStatusResponse.
type StatusResponse struct {
	StartTime time.Time `json:"start_time"`
	Tenant    *string   `json:"tenant"`
	Timeline  *string   `json:"timeline"`
	Status    Status    `json:"status"`
	// LastActive is refreshed every 500 ms while the compute is in use
	// (client backends, non-walproposer walsenders, subscriptions,
	// autovacuum). Nil until the first activity.
	LastActive *time.Time `json:"last_active"`
	Error      *string    `json:"error"`
}

// IdleFor returns how long the compute has been idle at now. A compute with
// no recorded activity counts as idle since it started.
func (s *StatusResponse) IdleFor(now time.Time) time.Duration {
	since := s.StartTime
	if s.LastActive != nil {
		since = *s.LastActive
	}
	if d := now.Sub(since); d > 0 {
		return d
	}
	return 0
}

// Error is a non-2xx response; compute_ctl bodies are {"error": "..."}.
type Error struct {
	Method string
	Path   string
	Status int
	Msg    string
}

func (e *Error) Error() string {
	return fmt.Sprintf("compute_ctl: %s %s: %d %s", e.Method, e.Path, e.Status, e.Msg)
}

// IsInvalidStatus reports whether compute_ctl refused the request because
// of its current state (412), e.g. /configure while not running.
func IsInvalidStatus(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == http.StatusPreconditionFailed
}

func (c *Client) request(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(c.BaseURL, "/")+path, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != nil {
		tok, err := c.Token(ctx, c.ComputeID)
		if err != nil {
			return nil, fmt.Errorf("compute_ctl: token: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	return req, nil
}

func (c *Client) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

// errorMessage extracts compute_ctl's {"error": …} message.
func errorMessage(data []byte) string {
	var eb struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(data, &eb) == nil && eb.Error != "" {
		return eb.Error
	}
	return strings.TrimSpace(string(data))
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := c.request(ctx, method, path, body)
	if err != nil {
		return err
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return &Error{Method: method, Path: req.URL.Path, Status: resp.StatusCode, Msg: errorMessage(data)}
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("compute_ctl: %s %s: decode: %w", method, path, err)
		}
	}
	return nil
}

// Status returns the compute's state and last activity.
func (c *Client) Status(ctx context.Context) (*StatusResponse, error) {
	var s StatusResponse
	if err := c.do(ctx, http.MethodGet, "/status", nil, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// TerminateMode is compute_api::responses::TerminateMode.
type TerminateMode string

const (
	// TerminateFast waits up to 30 s so errors reach the caller.
	TerminateFast TerminateMode = "fast"
	// TerminateImmediate returns as soon as everything has stopped.
	TerminateImmediate TerminateMode = "immediate"
)

// Terminate shuts Postgres down and returns the final flushed LSN, if any.
// Repeating it on a terminated compute returns the same LSN.
func (c *Client) Terminate(ctx context.Context, mode TerminateMode) (pgident.Lsn, error) {
	var r struct {
		Lsn *pgident.Lsn `json:"lsn"`
	}
	if err := c.do(ctx, http.MethodPost, "/terminate?mode="+string(mode), nil, &r); err != nil {
		return pgident.InvalidLsn, err
	}
	if r.Lsn == nil {
		return pgident.InvalidLsn, nil
	}
	return *r.Lsn, nil
}

// DatabaseSchema streams the plain-format pg_dump --schema-only output of
// database, which compute_ctl runs as its own superuser
// (compute_tools/src/http/routes/database_schema.rs, catalog.rs
// get_database_schema). compute_ctl does not check pg_dump's exit status
// once output has started, so the caller must check that the dump is
// complete. A database the compute does not have wraps core.ErrNotFound.
// The caller closes the reader.
func (c *Client) DatabaseSchema(ctx context.Context, database string) (io.ReadCloser, error) {
	path := "/database_schema?database=" + url.QueryEscape(database)
	req, err := c.request(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 == 2 {
		return resp.Body, nil
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	e := &Error{Method: http.MethodGet, Path: req.URL.Path, Status: resp.StatusCode, Msg: errorMessage(data)}
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%w: %w", core.ErrNotFound, e)
	}
	return nil, e
}

// Configure pushes a new spec (compute_api::requests::ConfigurationRequest)
// and waits until compute_ctl has applied it. It only reloads Postgres:
// restart-required settings need a restart Operation instead.
func (c *Client) Configure(ctx context.Context, spec, computeCtlConfig json.RawMessage) error {
	req := map[string]json.RawMessage{"spec": spec, "compute_ctl_config": computeCtlConfig}
	return c.do(ctx, http.MethodPost, "/configure", req, nil)
}
