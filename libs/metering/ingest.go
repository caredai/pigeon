package metering

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/caredai/pigeon/libs/core"
)

// MaxBody caps a push. The pageserver sends at most 1000 events per
// request and the proxy and the autoscaler-agent fewer.
const MaxBody = 32 << 20

// Routes of the ingestion endpoints. Point the pageserver's
// metric_collection_endpoint at http://<pigeon>/metering/v1/pageserver,
// the proxy's --metric-collection-endpoint at
// http://<pigeon>/metering/v1/proxy, and the autoscaler-agent's billing
// http.url at http://<pigeon>/metering/v1/autoscaler (it appends
// /usage_events).
const (
	PathPageserver = "/metering/v1/pageserver"
	PathProxy      = "/metering/v1/proxy"
	PathAutoscaler = "/metering/v1/autoscaler/usage_events"
)

// Ingester stores pushes. None of the three sources authenticates, so
// serve it on a listener only the data plane can reach.
type Ingester struct {
	Store core.Store
	// Log defaults to slog.Default().
	Log *slog.Logger
	// Now defaults to time.Now.
	Now func() time.Time
}

// Register adds the three routes to mux.
func (i *Ingester) Register(mux *http.ServeMux) {
	mux.Handle("POST "+PathPageserver, i.Handler(core.UsageSourcePageserver))
	mux.Handle("POST "+PathProxy, i.Handler(core.UsageSourceProxy))
	mux.Handle("POST "+PathAutoscaler, i.Handler(core.UsageSourceAutoscaler))
}

// Handler stores the pushes of one source. It answers 200 once the
// samples are committed, including repeats and events it skipped; 400 to
// a body that is not {"events": [...]}, which the pageserver does not
// retry; and 500 when the store fails, which the sources retry a few
// times before they drop the batch.
func (i *Ingester) Handler(source core.UsageSource) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log := i.Log
		if log == nil {
			log = slog.Default()
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBody))
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "read body", http.StatusBadRequest)
			return
		}
		parsed, err := Parse(source, body)
		if err != nil {
			log.WarnContext(r.Context(), "metering push rejected", "source", source, "err", err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if parsed.Invalid > 0 {
			log.WarnContext(r.Context(), "metering events skipped", "source", source, "invalid", parsed.Invalid, "err", parsed.FirstErr)
		}
		now := time.Now
		if i.Now != nil {
			now = i.Now
		}
		inserted := 0
		if len(parsed.Samples) > 0 {
			err = i.Store.InTx(r.Context(), func(tx core.Tx) error {
				inserted, err = tx.InsertUsageSamples(r.Context(), parsed.Samples, now())
				return err
			})
			if err != nil {
				log.ErrorContext(r.Context(), "metering push not stored", "source", source, "err", err)
				http.Error(w, "store", http.StatusInternalServerError)
				return
			}
		}
		log.DebugContext(r.Context(), "metering push", "source", source, "events", len(parsed.Samples)+parsed.Ignored+parsed.Invalid,
			"inserted", inserted, "ignored", parsed.Ignored)
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintln(w, "ok")
	})
}
