package app

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/crypto"
	"github.com/caredai/pigeon/libs/neon/computectl"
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
