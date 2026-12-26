package webhooks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"

	"github.com/caredai/pigeon/libs/core"
)

// Defaults for the zero fields of Config.
const (
	DefaultBatchSize   = 100
	DefaultTimeout     = 15 * time.Second
	DefaultMaxAttempts = 20
	DefaultRetryBase   = 5 * time.Second
	DefaultRetryMax    = time.Hour
)

// Config configures a Sender.
type Config struct {
	Store core.Store
	// URL receives every message.
	URL    string
	Signer *Signer
	// Client defaults to a client without its own timeout; Timeout bounds
	// each attempt.
	Client  *http.Client
	Timeout time.Duration
	// BatchSize caps the messages one run claims at a time.
	BatchSize int
	// MaxAttempts is how often a message is tried before it is abandoned.
	// With the default backoff, 20 attempts span about 16 hours.
	MaxAttempts int
	// RetryBase and RetryMax bound the backoff after a failed attempt:
	// RetryBase × 2^(attempts-1), at most RetryMax, ±20 % jitter.
	RetryBase, RetryMax time.Duration
	// OnDelivery, if set, observes each delivery attempt (result is "ok",
	// "retry", or "abandoned").
	OnDelivery func(ctx context.Context, msgType, result string, d time.Duration)
	// Log defaults to slog.Default().
	Log *slog.Logger
	// Now defaults to time.Now.
	Now func() time.Time
}

// Sender delivers the outbox.
type Sender struct {
	cfg Config
}

// NewSender checks cfg and returns a Sender.
func NewSender(cfg Config) (*Sender, error) {
	if cfg.Store == nil || cfg.URL == "" || cfg.Signer == nil {
		return nil, errors.New("webhooks: Store, URL and Signer are required")
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{}
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultTimeout
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = DefaultBatchSize
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = DefaultMaxAttempts
	}
	if cfg.RetryBase <= 0 {
		cfg.RetryBase = DefaultRetryBase
	}
	if cfg.RetryMax <= 0 {
		cfg.RetryMax = DefaultRetryMax
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Sender{cfg: cfg}, nil
}

// Run delivers the messages due now, a batch at a time, until none is
// due. It returns how many it delivered. A run that overlaps another
// claims different messages: a claim leases them for longer than one
// attempt can take.
func (s *Sender) Run(ctx context.Context) (int, error) {
	delivered := 0
	for {
		var msgs []core.WebhookMessage
		err := s.cfg.Store.InTx(ctx, func(tx core.Tx) error {
			var err error
			msgs, err = tx.ClaimWebhookMessages(ctx, s.cfg.Now(), 2*s.cfg.Timeout, s.cfg.BatchSize)
			return err
		})
		if err != nil {
			return delivered, fmt.Errorf("webhooks: claim: %w", err)
		}
		for _, m := range msgs {
			ok, err := s.attempt(ctx, m)
			if err != nil {
				return delivered, err
			}
			if ok {
				delivered++
			}
		}
		if len(msgs) < s.cfg.BatchSize {
			return delivered, nil
		}
	}
}

// attempt posts m once and records the outcome. It reports whether m was
// delivered; the error is the store's.
func (s *Sender) attempt(ctx context.Context, m core.WebhookMessage) (bool, error) {
	started := s.cfg.Now()
	sendErr := s.post(ctx, m)
	if ctx.Err() != nil {
		// Shutting down: the lease runs out and the next run retries.
		return false, ctx.Err()
	}
	a := core.WebhookAttempt{ID: m.ID, At: s.cfg.Now()}
	result := "ok"
	if sendErr != nil {
		a.Err = sendErr.Error()
		if attempts := m.Attempts + 1; attempts < s.cfg.MaxAttempts {
			result = "retry"
			a.NextAttemptAt = a.At.Add(s.backoff(attempts))
			s.cfg.Log.WarnContext(ctx, "webhook not delivered", "id", m.ID, "type", m.Type, "attempt", attempts, "err", sendErr)
		} else {
			result = "abandoned"
			s.cfg.Log.ErrorContext(ctx, "webhook abandoned", "id", m.ID, "type", m.Type, "attempts", attempts, "err", sendErr)
		}
	}
	if s.cfg.OnDelivery != nil {
		s.cfg.OnDelivery(ctx, m.Type, result, max(a.At.Sub(started), 0))
	}
	err := s.cfg.Store.InTx(ctx, func(tx core.Tx) error { return tx.RecordWebhookAttempt(ctx, a) })
	if errors.Is(err, core.ErrNotFound) {
		// Another sender finished it after this one's lease ran out.
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("webhooks: record attempt of %s: %w", m.ID, err)
	}
	return sendErr == nil, nil
}

// post sends m; any 2xx is success.
func (s *Sender) post(ctx context.Context, m core.WebhookMessage) error {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.URL, bytes.NewReader(m.Body))
	if err != nil {
		return err
	}
	at := s.cfg.Now()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("webhook-id", m.ID)
	req.Header.Set("webhook-timestamp", strconv.FormatInt(at.Unix(), 10))
	req.Header.Set("webhook-signature", s.cfg.Signer.Sign(m.ID, at, m.Body))
	res, err := s.cfg.Client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return fmt.Errorf("webhooks: %s answered %s", s.cfg.URL, res.Status)
	}
	return nil
}

// backoff is the delay after the attempts-th failure.
func (s *Sender) backoff(attempts int) time.Duration {
	d := s.cfg.RetryMax
	if attempts < 40 {
		d = min(s.cfg.RetryBase<<(attempts-1), s.cfg.RetryMax)
	}
	return time.Duration(float64(d) * (0.8 + 0.4*rand.Float64()))
}
