package crypto

import (
	"bytes"
	"encoding/base64"
	"errors"
	"testing"
)

func TestEnvelopeRoundTrip(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	e, err := ParseEnvelopeKey(base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatal(err)
	}
	pt := []byte(`{"Authorization":"Bearer s3cret"}`)
	sealed, err := e.Seal(pt, []byte("project-a"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("s3cret")) {
		t.Fatal("plaintext visible in sealed value")
	}
	got, err := e.Open(sealed, []byte("project-a"))
	if err != nil || !bytes.Equal(got, pt) {
		t.Fatalf("Open = %q, %v", got, err)
	}
	again, _ := e.Seal(pt, []byte("project-a"))
	if bytes.Equal(again, sealed) {
		t.Error("two seals of one value are equal")
	}

	// Bound to the owner.
	if _, err := e.Open(sealed, []byte("project-b")); !errors.Is(err, ErrEnvelope) {
		t.Errorf("other aad: %v", err)
	}
	// Tampering anywhere fails.
	for _, i := range []int{0, 2, 10, 60, len(sealed) - 1} {
		bad := bytes.Clone(sealed)
		bad[i] ^= 1
		if _, err := e.Open(bad, []byte("project-a")); !errors.Is(err, ErrEnvelope) {
			t.Errorf("byte %d flipped: %v", i, err)
		}
	}
	if _, err := e.Open(sealed[:20], nil); !errors.Is(err, ErrEnvelope) {
		t.Errorf("truncated: %v", err)
	}
	// Another key is recognized as such.
	other, _ := NewEnvelope(bytes.Repeat([]byte{8}, 32))
	if _, err := other.Open(sealed, []byte("project-a")); !errors.Is(err, ErrEnvelope) {
		t.Errorf("other key: %v", err)
	}
}

func TestParseEnvelopeKey(t *testing.T) {
	key := bytes.Repeat([]byte{0xfb}, 32)
	for _, s := range []string{
		base64.StdEncoding.EncodeToString(key),
		base64.RawURLEncoding.EncodeToString(key) + "\n",
	} {
		if _, err := ParseEnvelopeKey(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	for _, s := range []string{"", "not base64!", base64.StdEncoding.EncodeToString(key[:16])} {
		if _, err := ParseEnvelopeKey(s); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
}
