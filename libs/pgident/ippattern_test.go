package pgident

import (
	"net/netip"
	"testing"
)

func TestIPPattern(t *testing.T) {
	for _, tc := range []struct {
		pattern, ip string
		want        bool
	}{
		{"10.0.0.0/8", "10.1.2.3", true},
		{"10.0.0.0/8", "11.0.0.1", false},
		{"192.168.1.10-192.168.1.20", "192.168.1.15", true},
		{"192.168.1.10-192.168.1.20", "192.168.1.21", false},
		{"192.168.1.10-192.168.1.20", "::1", false},
		{"203.0.113.7", "203.0.113.7", true},
		{"2001:db8::/32", "2001:db8::5", true},
	} {
		p, err := ParseIPPattern(tc.pattern)
		if err != nil {
			t.Fatalf("%s: %v", tc.pattern, err)
		}
		if got := p.Contains(netip.MustParseAddr(tc.ip)); got != tc.want {
			t.Errorf("%s contains %s = %v", tc.pattern, tc.ip, got)
		}
	}
	for _, bad := range []string{"", "10.0.0.0/33", "1.2.3.4-1.2.3.1", "1.2.3.4-::1", "fe80::1%eth0", "host.example"} {
		if _, err := ParseIPPattern(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
