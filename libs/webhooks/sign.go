// Package webhooks delivers Pigeon's outbound messages to the upstream
// platform as Standard Webhooks (architecture §5.2 item 4): an HTTP POST
// of the message body with the webhook-id, webhook-timestamp and
// webhook-signature headers, the signature an HMAC-SHA256 over
// "<id>.<timestamp>.<body>" (https://www.standardwebhooks.com, spec
// v1). Messages wait in the store's outbox (core.WebhookMessage), written
// in the transaction that produced them; the Sender claims due ones,
// posts them, and retries failures with backoff.
package webhooks

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// SecretPrefix starts a Standard Webhooks secret.
const SecretPrefix = "whsec_"

// Signer signs and verifies messages with one secret.
type Signer struct {
	key []byte
}

// ParseSecret reads a secret: "whsec_" followed by base64 of 24 to 64
// random bytes, as Standard Webhooks libraries generate it.
func ParseSecret(s string) (*Signer, error) {
	raw, ok := strings.CutPrefix(s, SecretPrefix)
	if !ok {
		return nil, fmt.Errorf("webhooks: secret must start with %q", SecretPrefix)
	}
	key, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return nil, fmt.Errorf("webhooks: secret: %w", err)
	}
	if len(key) < 24 || len(key) > 64 {
		return nil, fmt.Errorf("webhooks: secret is %d bytes, want 24 to 64", len(key))
	}
	return &Signer{key: key}, nil
}

// Sign returns the webhook-signature header value for a message.
func (s *Signer) Sign(id string, at time.Time, body []byte) string {
	return "v1," + base64.StdEncoding.EncodeToString(s.mac(id, at.Unix(), body))
}

func (s *Signer) mac(id string, unix int64, body []byte) []byte {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(id))
	m.Write([]byte{'.'})
	m.Write([]byte(strconv.FormatInt(unix, 10)))
	m.Write([]byte{'.'})
	m.Write(body)
	return m.Sum(nil)
}

// ErrSignature is returned by Verify for a message that does not verify.
var ErrSignature = errors.New("webhooks: no valid signature")

// Verify checks the headers of a received message the way a receiver
// does: one of the space-separated v1 signatures must match, and the
// timestamp must be within tolerance of now.
func (s *Signer) Verify(id, timestamp, signatures string, body []byte, now time.Time, tolerance time.Duration) error {
	unix, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return fmt.Errorf("webhooks: timestamp %q: %w", timestamp, err)
	}
	if d := now.Sub(time.Unix(unix, 0)); d > tolerance || d < -tolerance {
		return fmt.Errorf("webhooks: timestamp %d is %v away", unix, d)
	}
	want := s.mac(id, unix, body)
	for sig := range strings.FieldsSeq(signatures) {
		v, b64, ok := strings.Cut(sig, ",")
		if !ok || v != "v1" {
			continue
		}
		got, err := base64.StdEncoding.DecodeString(b64)
		if err == nil && hmac.Equal(got, want) {
			return nil
		}
	}
	return ErrSignature
}
