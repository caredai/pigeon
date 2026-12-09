package cli

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/caredai/pigeon/libs/webhooks"
)

// newWebhookSink is a development receiver for Pigeon's outbound webhooks
// (the compose stack's webhook-sink service): it verifies each message's
// Standard Webhooks signature with PIGEON_WEBHOOK_SECRET, keeps the latest
// ones in memory, and lists them at GET /messages (?type= filters), so the
// end-to-end test can check what was delivered. It also stands in for a
// project's OTLP/HTTP receiver: pushes to /otlp/v1/{metrics,logs} are
// kept unverified and listed at GET /otlp/pushes (?tag= filters by the
// x-pigeon-e2e header). It is not for production.
func newWebhookSink(env lookupEnv) *cobra.Command {
	var addr string
	var keep int
	cmd := &cobra.Command{
		Use:   "webhook-sink",
		Short: "Receive and list outbound webhooks (development only)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			secret, _ := env(EnvPrefix + "WEBHOOK_SECRET")
			signer, err := webhooks.ParseSecret(secret)
			if err != nil {
				return errors.New("webhook secret (PIGEON_WEBHOOK_SECRET) is required: " + err.Error())
			}
			s := &webhookSink{signer: signer, keep: keep, now: time.Now}
			srv := &http.Server{Addr: addr, Handler: s.handler(), ReadHeaderTimeout: 10 * time.Second}
			go func() {
				<-cmd.Context().Done()
				_ = srv.Close()
			}()
			slog.Info("webhook sink listening", "addr", addr)
			if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				return err
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&addr, "addr", ":8090", "listen address")
	cmd.Flags().IntVar(&keep, "keep", 1000, "how many messages to keep")
	return cmd
}

// sinkMessage is one received webhook.
type sinkMessage struct {
	ID         string          `json:"id"`
	Type       string          `json:"type"`
	ReceivedAt time.Time       `json:"received_at"`
	Body       json.RawMessage `json:"body"`
}

type webhookSink struct {
	signer *webhooks.Signer
	keep   int
	now    func() time.Time

	mu     sync.Mutex
	msgs   []sinkMessage
	seen   map[string]bool
	pushes []otlpPush
}

// otlpPush is one OTLP/HTTP request as received; Body is the protobuf
// payload (base64 in JSON).
type otlpPush struct {
	Path       string    `json:"path"`
	Tag        string    `json:"tag"`
	ReceivedAt time.Time `json:"received_at"`
	Body       []byte    `json:"body"`
}

func (s *webhookSink) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /", s.receive)
	mux.HandleFunc("GET /messages", s.list)
	mux.HandleFunc("POST /otlp/v1/{signal}", s.receiveOTLP)
	mux.HandleFunc("GET /otlp/pushes", s.listOTLP)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	return mux
}

func (s *webhookSink) receive(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	id := r.Header.Get("webhook-id")
	if err := s.signer.Verify(id, r.Header.Get("webhook-timestamp"), r.Header.Get("webhook-signature"), body, s.now(), 5*time.Minute); err != nil {
		http.Error(w, "bad signature: "+err.Error(), http.StatusUnauthorized)
		return
	}
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(body, &head); err != nil {
		http.Error(w, "body is not JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	// Retries carry the same webhook-id; keep the first.
	if !s.seen[id] {
		s.seen[id] = true
		s.msgs = append(s.msgs, sinkMessage{ID: id, Type: head.Type, ReceivedAt: s.now(), Body: body})
		if n := len(s.msgs) - s.keep; s.keep > 0 && n > 0 {
			for _, m := range s.msgs[:n] {
				delete(s.seen, m.ID)
			}
			s.msgs = append([]sinkMessage(nil), s.msgs[n:]...)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *webhookSink) list(w http.ResponseWriter, r *http.Request) {
	typ := r.URL.Query().Get("type")
	s.mu.Lock()
	out := make([]sinkMessage, 0, len(s.msgs))
	for _, m := range s.msgs {
		if typ == "" || m.Type == typ {
			out = append(out, m)
		}
	}
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (s *webhookSink) receiveOTLP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.pushes = append(s.pushes, otlpPush{Path: r.URL.Path, Tag: r.Header.Get("x-pigeon-e2e"), ReceivedAt: s.now(), Body: body})
	if n := len(s.pushes) - s.keep; s.keep > 0 && n > 0 {
		s.pushes = append([]otlpPush(nil), s.pushes[n:]...)
	}
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(http.StatusOK)
}

func (s *webhookSink) listOTLP(w http.ResponseWriter, r *http.Request) {
	tag := r.URL.Query().Get("tag")
	s.mu.Lock()
	out := make([]otlpPush, 0, len(s.pushes))
	for _, p := range s.pushes {
		if tag == "" || p.Tag == tag {
			out = append(out, p)
		}
	}
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}
