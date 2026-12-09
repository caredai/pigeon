package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/caredai/pigeon/apps/server/internal/hook"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/crypto"
	"github.com/caredai/pigeon/libs/neon/computectl"
	"github.com/caredai/pigeon/libs/neon/computespec"
)

// probeTimeout bounds one /status call; a wake-up polls again after it.
const probeTimeout = 2 * time.Second

// ComputeCtlProbe returns a control.ComputeProbe that asks the compute's
// compute_ctl for /status, authenticated with a token from signer. The
// compute is ready when compute_ctl reports "running"; "failed" and the
// termination states are failures. Until compute_ctl answers at all the
// compute is just not ready yet.
func ComputeCtlProbe(signer *crypto.Signer, hc *http.Client) control.ComputeProbe {
	token := func(_ context.Context, computeID string) (string, error) {
		return signer.ComputeToken(computeID, time.Now(), time.Minute)
	}
	return func(ctx context.Context, c core.ComputeInstance) (bool, error) {
		if c.HTTPAddr == "" {
			return false, nil
		}
		ctx, cancel := context.WithTimeout(ctx, probeTimeout)
		defer cancel()
		cl := &computectl.Client{BaseURL: "http://" + c.HTTPAddr, ComputeID: c.ComputeID, HTTP: hc, Token: token}
		st, err := cl.Status(ctx)
		if err != nil {
			// compute_ctl is not up yet; the caller polls again.
			return false, nil
		}
		switch st.Status {
		case computectl.StatusRunning:
			return true, nil
		case computectl.StatusFailed:
			msg := "compute_ctl reports failed"
			if st.Error != nil {
				msg += ": " + *st.Error
			}
			return false, errors.New(msg)
		case computectl.StatusTerminated, computectl.StatusTerminationPendingFast, computectl.StatusTerminationPendingImmediate:
			return false, errors.New("compute_ctl is terminating")
		}
		return false, nil
	}
}

// terminateTimeout bounds one /terminate call; mode fast waits up to 30 s.
const terminateTimeout = 40 * time.Second

// ComputeCtlTerminator returns a control.ComputeTerminator that asks the
// compute's compute_ctl to shut Postgres down (/terminate?mode=fast), so
// the last WAL reaches the safekeepers before the runtime stops the
// compute.
func ComputeCtlTerminator(signer *crypto.Signer, hc *http.Client) control.ComputeTerminator {
	token := func(_ context.Context, computeID string) (string, error) {
		return signer.ComputeToken(computeID, time.Now(), time.Minute)
	}
	return func(ctx context.Context, c core.ComputeInstance) error {
		if c.HTTPAddr == "" {
			return errors.New("compute has no HTTP address")
		}
		ctx, cancel := context.WithTimeout(ctx, terminateTimeout)
		defer cancel()
		cl := &computectl.Client{BaseURL: "http://" + c.HTTPAddr, ComputeID: c.ComputeID, HTTP: hc, Token: token}
		_, err := cl.Terminate(ctx, computectl.TerminateFast)
		return err
	}
}

// ComputeCtlSchemaDump returns a control.SchemaDumpFunc that streams a
// database's schema from the compute's compute_ctl /database_schema.
func ComputeCtlSchemaDump(signer *crypto.Signer, hc *http.Client) control.SchemaDumpFunc {
	token := func(_ context.Context, computeID string) (string, error) {
		return signer.ComputeToken(computeID, time.Now(), time.Minute)
	}
	return func(ctx context.Context, c core.ComputeInstance, database string) (io.ReadCloser, error) {
		if c.HTTPAddr == "" {
			return nil, errors.New("compute has no HTTP address")
		}
		cl := &computectl.Client{BaseURL: "http://" + c.HTTPAddr, ComputeID: c.ComputeID, HTTP: hc, Token: token}
		return cl.DatabaseSchema(ctx, database)
	}
}

// ComputeCtlActivity returns a control.ComputeActivity that reads
// last_active from the compute's compute_ctl /status (neon
// libs/compute_api/src/responses.rs), or start_time before the first
// activity. A compute that is not running reports an error, so the
// scale-to-zero sweep leaves it to the reaper.
func ComputeCtlActivity(signer *crypto.Signer, hc *http.Client) control.ComputeActivity {
	token := func(_ context.Context, computeID string) (string, error) {
		return signer.ComputeToken(computeID, time.Now(), time.Minute)
	}
	return func(ctx context.Context, c core.ComputeInstance) (time.Time, error) {
		if c.HTTPAddr == "" {
			return time.Time{}, errors.New("compute has no HTTP address")
		}
		ctx, cancel := context.WithTimeout(ctx, probeTimeout)
		defer cancel()
		cl := &computectl.Client{BaseURL: "http://" + c.HTTPAddr, ComputeID: c.ComputeID, HTTP: hc, Token: token}
		st, err := cl.Status(ctx)
		switch {
		case err != nil:
			return time.Time{}, err
		case st.Status != computectl.StatusRunning:
			return time.Time{}, fmt.Errorf("compute_ctl is %s", st.Status)
		case st.LastActive != nil:
			return *st.LastActive, nil
		case !st.StartTime.IsZero():
			return st.StartTime, nil
		}
		return time.Time{}, errors.New("compute_ctl reports no start time")
	}
}

// configureTimeout bounds one /configure call, which waits until
// compute_ctl has applied the spec.
const configureTimeout = time.Minute

// ComputeCtlConfigurer returns a control.ComputeConfigurer that builds the
// compute's spec exactly as the spec pull does (hook.SpecInput) and pushes
// it with compute_ctl's /configure (neon compute_tools/src/http/routes/
// configure.rs). compute_ctl accepts it only while running and answers
// 500 when applying fails, leaving the compute failed; that, or a later
// 412 whose /status says failed, is reported as control.ErrComputeBroken.
func ComputeCtlConfigurer(signer *crypto.Signer, hc *http.Client, topo hook.Topology, pw *hook.Prewarm, rx *computespec.RemoteExtSpec, jwks crypto.JWKS) (control.ComputeConfigurer, error) {
	keys, err := json.Marshal(jwks)
	if err != nil {
		return nil, err
	}
	ctlConfig, err := json.Marshal(computespec.ComputeCtlConfig{JWKS: keys})
	if err != nil {
		return nil, err
	}
	token := func(_ context.Context, computeID string) (string, error) {
		return signer.ComputeToken(computeID, time.Now(), time.Minute)
	}
	return func(ctx context.Context, c core.ComputeInstance, cc control.ComputeConfig) error {
		if c.HTTPAddr == "" {
			return errors.New("compute has no HTTP address")
		}
		st, err := topo.Storage(ctx, cc.Project.TenantID, cc.Branch.CurrentTimelineID)
		if err != nil {
			return fmt.Errorf("storage topology: %w", err)
		}
		in, err := hook.SpecInput(&cc, &st, pw)
		if err != nil {
			return err
		}
		hook.AddRemoteExtensions(&in, rx)
		spec, err := computespec.Build(in)
		if err != nil {
			return err
		}
		body, err := json.Marshal(spec)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, configureTimeout)
		defer cancel()
		cl := &computectl.Client{BaseURL: "http://" + c.HTTPAddr, ComputeID: c.ComputeID, HTTP: hc, Token: token}
		err = cl.Configure(ctx, body, ctlConfig)
		var ce *computectl.Error
		switch {
		case err == nil:
			return nil
		case errors.As(err, &ce) && ce.Status == http.StatusInternalServerError:
			return fmt.Errorf("%w: %w", control.ErrComputeBroken, err)
		case computectl.IsInvalidStatus(err):
			if s, serr := cl.Status(ctx); serr == nil && s.Status == computectl.StatusFailed {
				return fmt.Errorf("%w: %w", control.ErrComputeBroken, err)
			}
		}
		return err
	}, nil
}

// loadRemoteExtensions reads the configured ext_index.json; with no
// configuration, computes get no remote extensions.
func loadRemoteExtensions(ctx context.Context, hc *http.Client, cfg RemoteExtConfig) (*computespec.RemoteExtSpec, error) {
	if cfg.IndexURL == "" {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return computespec.FetchRemoteExtSpec(ctx, hc, cfg.IndexURL)
}
