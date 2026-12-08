package pgident

import (
	"fmt"
	"net/netip"
	"strings"
)

// IPPattern is one entry of an IP allow list, parsed the way the Neon proxy
// parses allowed_ips (proxy/src/auth/credentials.rs, parse_ip_pattern). The
// proxy turns a pattern it cannot parse into one that matches nothing, so
// every pattern must pass ParseIPPattern before it is stored.
type IPPattern struct {
	Prefix     netip.Prefix // set for a CIDR
	Start, End netip.Addr   // set for a range or a single address
}

// ParseIPPattern accepts "a.b.c.d", "a.b.c.d-e.f.g.h" or a CIDR (v4 or v6).
func ParseIPPattern(s string) (IPPattern, error) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return IPPattern{}, err
		}
		return IPPattern{Prefix: p}, nil
	}
	if a, b, ok := strings.Cut(s, "-"); ok {
		start, err := netip.ParseAddr(a)
		if err != nil {
			return IPPattern{}, err
		}
		end, err := netip.ParseAddr(b)
		if err != nil {
			return IPPattern{}, err
		}
		if start.Is4() != end.Is4() || end.Less(start) {
			return IPPattern{}, fmt.Errorf("pgident: invalid range %q", s)
		}
		return IPPattern{Start: start, End: end}, nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return IPPattern{}, err
	}
	if a.Zone() != "" {
		return IPPattern{}, fmt.Errorf("pgident: zoned address %q", s)
	}
	return IPPattern{Start: a, End: a}, nil
}

// Contains reports whether ip matches p.
func (p IPPattern) Contains(ip netip.Addr) bool {
	if p.Prefix.IsValid() {
		return p.Prefix.Contains(ip)
	}
	return p.Start.IsValid() && !ip.Less(p.Start) && !p.End.Less(ip)
}
