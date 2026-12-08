// Package pgident holds pure identifier types shared by Pigeon and the Neon
// data plane: WAL positions (LSN), tenant and timeline IDs, and the hostnames
// and connection strings that clients use to reach an endpoint.
//
// The package has no I/O and no dependencies outside the standard library.
package pgident

import (
	"fmt"
	"strconv"
	"strings"
)

// Lsn is a PostgreSQL WAL position (XLogRecPtr).
type Lsn uint64

// InvalidLsn is the zero LSN, which PostgreSQL treats as invalid.
const InvalidLsn Lsn = 0

// ParseLsn parses the "X/Y" text form that PostgreSQL and Neon use, where X
// and Y are the high and low 32 bits in hexadecimal.
func ParseLsn(s string) (Lsn, error) {
	hi, lo, ok := strings.Cut(s, "/")
	if !ok || hi == "" || lo == "" {
		return 0, fmt.Errorf("pgident: invalid LSN %q: want X/Y", s)
	}
	h, err := strconv.ParseUint(hi, 16, 32)
	if err != nil {
		return 0, fmt.Errorf("pgident: invalid LSN %q: %w", s, err)
	}
	l, err := strconv.ParseUint(lo, 16, 32)
	if err != nil {
		return 0, fmt.Errorf("pgident: invalid LSN %q: %w", s, err)
	}
	return Lsn(h<<32 | l), nil
}

// String returns the "X/Y" form in upper-case hex without padding, as Neon
// prints it (utils::lsn::Lsn) and PostgreSQL up to 18 did. PostgreSQL 19
// pads the low half to eight digits ("0/014FC6C0"); ParseLsn reads both.
func (l Lsn) String() string {
	return fmt.Sprintf("%X/%X", uint64(l)>>32, uint64(l)&0xFFFFFFFF)
}

// IsValid reports whether l is not InvalidLsn.
func (l Lsn) IsValid() bool { return l != InvalidLsn }

// MarshalText implements encoding.TextMarshaler.
func (l Lsn) MarshalText() ([]byte, error) { return []byte(l.String()), nil }

// UnmarshalText implements encoding.TextUnmarshaler.
func (l *Lsn) UnmarshalText(b []byte) error {
	v, err := ParseLsn(string(b))
	if err != nil {
		return err
	}
	*l = v
	return nil
}
