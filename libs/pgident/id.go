package pgident

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
)

// id128 is the 16-byte identifier Neon uses for tenants and timelines,
// written as 32 lower-case hex digits.
type id128 [16]byte

func parseID(kind, s string) (id128, error) {
	var id id128
	if len(s) != 32 {
		return id, fmt.Errorf("pgident: invalid %s ID %q: want 32 hex digits", kind, s)
	}
	if _, err := hex.Decode(id[:], []byte(s)); err != nil {
		return id, fmt.Errorf("pgident: invalid %s ID %q: %w", kind, s, err)
	}
	return id, nil
}

func newID() id128 {
	var id id128
	_, _ = rand.Read(id[:]) // crypto/rand.Read never fails (Go 1.24+)
	return id
}

// TenantID identifies a Neon tenant. Pigeon maps each project to one tenant.
type TenantID id128

// NewTenantID returns a random tenant ID.
func NewTenantID() TenantID { return TenantID(newID()) }

// ParseTenantID parses 32 hex digits.
func ParseTenantID(s string) (TenantID, error) {
	id, err := parseID("tenant", s)
	return TenantID(id), err
}

func (t TenantID) String() string { return hex.EncodeToString(t[:]) }

// IsZero reports whether t is the all-zero ID.
func (t TenantID) IsZero() bool { return t == TenantID{} }

// MarshalText implements encoding.TextMarshaler.
func (t TenantID) MarshalText() ([]byte, error) { return []byte(t.String()), nil }

// UnmarshalText implements encoding.TextUnmarshaler.
func (t *TenantID) UnmarshalText(b []byte) error {
	v, err := ParseTenantID(string(b))
	if err != nil {
		return err
	}
	*t = v
	return nil
}

// TimelineID identifies a Neon timeline, the immutable storage object behind
// a branch.
type TimelineID id128

// NewTimelineID returns a random timeline ID.
func NewTimelineID() TimelineID { return TimelineID(newID()) }

// ParseTimelineID parses 32 hex digits.
func ParseTimelineID(s string) (TimelineID, error) {
	id, err := parseID("timeline", s)
	return TimelineID(id), err
}

func (t TimelineID) String() string { return hex.EncodeToString(t[:]) }

// IsZero reports whether t is the all-zero ID.
func (t TimelineID) IsZero() bool { return t == TimelineID{} }

// MarshalText implements encoding.TextMarshaler.
func (t TimelineID) MarshalText() ([]byte, error) { return []byte(t.String()), nil }

// UnmarshalText implements encoding.TextUnmarshaler.
func (t *TimelineID) UnmarshalText(b []byte) error {
	v, err := ParseTimelineID(string(b))
	if err != nil {
		return err
	}
	*t = v
	return nil
}
