package pgident

import (
	"fmt"
	"net/url"
	"strings"
)

// PoolerSuffix marks the pooled (PgBouncer) form of an endpoint hostname. The
// proxy strips it when it looks up access control, and Pigeon answers
// wake_compute for such a name with port 6432.
const PoolerSuffix = "-pooler"

// Compute ports.
const (
	PostgresPort  = 5432
	PgBouncerPort = 6432
)

// EndpointHost returns the hostname clients use for an endpoint:
// "<endpoint_id>.<domain>", or "<endpoint_id>-pooler.<domain>" when pooled.
// The proxy reads the endpoint ID from the first SNI label.
func EndpointHost(endpointID, domain string, pooled bool) string {
	label := endpointID
	if pooled {
		label += PoolerSuffix
	}
	return label + "." + domain
}

// SplitEndpointish splits the proxy's "endpointish" value into the endpoint
// ID and whether the pooled form was requested.
func SplitEndpointish(endpointish string) (endpointID string, pooled bool) {
	if id, ok := strings.CutSuffix(endpointish, PoolerSuffix); ok {
		return id, true
	}
	return endpointish, false
}

// ComputePort is the compute port wake_compute returns for the given form.
func ComputePort(pooled bool) int {
	if pooled {
		return PgBouncerPort
	}
	return PostgresPort
}

// ConnString builds a postgres:// URI for an endpoint. The password may be
// empty. sslmode=require is always set: the proxy only accepts TLS.
func ConnString(role, password, endpointID, domain, database string, pooled bool) string {
	u := url.URL{
		Scheme:   "postgresql",
		Host:     EndpointHost(endpointID, domain, pooled),
		Path:     "/" + database,
		RawQuery: "sslmode=require",
	}
	if password != "" {
		u.User = url.UserPassword(role, password)
	} else {
		u.User = url.User(role)
	}
	return u.String()
}

// ValidateEndpointID checks the shape Pigeon gives endpoint IDs, "ep-" and
// then lower-case letters, digits and dashes, at most 63 characters so the
// ID fits in one DNS label together with PoolerSuffix.
func ValidateEndpointID(id string) error {
	const maxLen = 63 - len(PoolerSuffix)
	if !strings.HasPrefix(id, "ep-") || len(id) <= len("ep-") || len(id) > maxLen {
		return fmt.Errorf("pgident: invalid endpoint ID %q", id)
	}
	if strings.HasSuffix(id, "-") || strings.HasSuffix(id, PoolerSuffix) {
		return fmt.Errorf("pgident: invalid endpoint ID %q", id)
	}
	for _, c := range id {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return fmt.Errorf("pgident: invalid endpoint ID %q", id)
		}
	}
	return nil
}
