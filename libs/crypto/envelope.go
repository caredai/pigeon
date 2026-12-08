package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// Envelope encrypts the secrets Pigeon must be able to read back, such as
// the headers of a project's telemetry export (architecture §1.2):
// AES-256-GCM with a fresh data key per value, the data key itself sealed
// with the key-encryption key (KEK). The associated data binds a
// ciphertext to its owner (a project ID), so a sealed value copied to
// another row does not open there.
//
// A sealed value is
//
//	version (1) | kek id (4) | nonce (12) | sealed data key (32+16) | nonce (12) | sealed plaintext
//
// where the KEK ID is the first 4 bytes of SHA-256 over the KEK, so a
// value sealed under another key is reported as such rather than as
// corrupt.
type Envelope struct {
	kek   cipher.AEAD
	kekID [4]byte
}

const (
	envelopeVersion = 1
	dataKeyLen      = 32
	gcmNonceLen     = 12
	gcmTagLen       = 16
	envelopeHeader  = 1 + 4
	sealedDataKey   = gcmNonceLen + dataKeyLen + gcmTagLen
)

// ErrEnvelope wraps every reason a sealed value does not open.
var ErrEnvelope = errors.New("crypto: cannot open sealed value")

// NewEnvelope returns an Envelope with a 32-byte KEK.
func NewEnvelope(kek []byte) (*Envelope, error) {
	if len(kek) != 32 {
		return nil, fmt.Errorf("crypto: envelope key must be 32 bytes, got %d", len(kek))
	}
	aead, err := newGCM(kek)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(kek)
	e := &Envelope{kek: aead}
	copy(e.kekID[:], sum[:4])
	return e, nil
}

// ParseEnvelopeKey decodes a KEK given as standard or URL-safe base64
// (with or without padding), as PIGEON_SECRETS_KEY holds it.
func ParseEnvelopeKey(s string) (*Envelope, error) {
	s = strings.TrimSpace(s)
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil {
			return NewEnvelope(b)
		}
	}
	return nil, errors.New("crypto: envelope key is not base64")
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Seal encrypts plaintext bound to aad.
func (e *Envelope) Seal(plaintext, aad []byte) ([]byte, error) {
	dk := make([]byte, dataKeyLen)
	if _, err := rand.Read(dk); err != nil {
		return nil, err
	}
	out := make([]byte, 0, envelopeHeader+sealedDataKey+gcmNonceLen+len(plaintext)+gcmTagLen)
	out = append(out, envelopeVersion)
	out = append(out, e.kekID[:]...)
	header := out[:envelopeHeader]
	nonce := make([]byte, gcmNonceLen)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	out = append(out, nonce...)
	// The data key is bound to the header and the aad too.
	out = e.kek.Seal(out, nonce, dk, keyAAD(header, aad))
	data, err := newGCM(dk)
	if err != nil {
		return nil, err
	}
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	out = append(out, nonce...)
	return data.Seal(out, nonce, plaintext, aad), nil
}

// Open decrypts a value Seal produced with the same aad.
func (e *Envelope) Open(sealed, aad []byte) ([]byte, error) {
	if len(sealed) < envelopeHeader+sealedDataKey+gcmNonceLen+gcmTagLen {
		return nil, fmt.Errorf("%w: too short", ErrEnvelope)
	}
	if sealed[0] != envelopeVersion {
		return nil, fmt.Errorf("%w: version %d", ErrEnvelope, sealed[0])
	}
	header := sealed[:envelopeHeader]
	if [4]byte(sealed[1:5]) != e.kekID {
		return nil, fmt.Errorf("%w: sealed with another key", ErrEnvelope)
	}
	rest := sealed[envelopeHeader:]
	dk, err := e.kek.Open(nil, rest[:gcmNonceLen], rest[gcmNonceLen:sealedDataKey], keyAAD(header, aad))
	if err != nil {
		return nil, fmt.Errorf("%w: data key: %w", ErrEnvelope, err)
	}
	rest = rest[sealedDataKey:]
	data, err := newGCM(dk)
	if err != nil {
		return nil, err
	}
	pt, err := data.Open(nil, rest[:gcmNonceLen], rest[gcmNonceLen:], aad)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrEnvelope, err)
	}
	return pt, nil
}

func keyAAD(header, aad []byte) []byte {
	out := make([]byte, 0, len(header)+len(aad))
	return append(append(out, header...), aad...)
}
