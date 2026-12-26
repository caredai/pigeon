package core

import (
	"context"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// TelemetryProtocol selects the wire format of a TelemetryExport.
type TelemetryProtocol string

const (
	TelemetryProtocolOTLPHTTP TelemetryProtocol = "otlp_http"
	TelemetryProtocolOTLPGRPC TelemetryProtocol = "otlp_grpc"
	TelemetryProtocolDatadog  TelemetryProtocol = "datadog"
)

// Valid reports whether p is a known protocol.
func (p TelemetryProtocol) Valid() bool {
	switch p {
	case "", TelemetryProtocolOTLPHTTP, TelemetryProtocolOTLPGRPC, TelemetryProtocolDatadog:
		return true
	}
	return false
}

// Effective returns p, defaulting empty to TelemetryProtocolOTLPHTTP.
func (p TelemetryProtocol) Effective() TelemetryProtocol {
	if p == "" {
		return TelemetryProtocolOTLPHTTP
	}
	return p
}

// TelemetryExport is where a project's tenant telemetry goes
// (architecture §4.6): its computes' metrics, scraped from their
// exporters, and its Postgres logs, both labeled with the project, branch
// and endpoint and pushed over OTLP/HTTP, OTLP/gRPC, or Datadog Intake.
// This is tenant data and kept apart from Pigeon's own telemetry, whose
// metrics never carry these IDs.
type TelemetryExport struct {
	ProjectID string
	// OTLPEndpoint is the base URL of the receiver.
	OTLPEndpoint string
	// Protocol selects the wire format (default TelemetryProtocolOTLPHTTP).
	Protocol TelemetryProtocol
	// HeaderNames are the names of the headers sent with every request,
	// in canonical form and sorted; the values are in SealedHeaders.
	HeaderNames []string
	// SealedHeaders is the JSON object of the headers (name to value),
	// sealed by a SecretBox with the project ID as associated data. Nil
	// when there are none.
	SealedHeaders []byte
	// ResourceAttributes are custom OTLP resource attributes (or Datadog
	// tags) merged into exported metrics and logs.
	ResourceAttributes map[string]string
	// Metrics and Logs select the signals; at least one is set.
	Metrics   bool
	Logs      bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

// SecretBox seals values Pigeon must be able to read back (envelope
// encryption, libs/crypto). aad binds a sealed value to its owner.
type SecretBox interface {
	Seal(plaintext, aad []byte) ([]byte, error)
	Open(sealed, aad []byte) ([]byte, error)
}

// TelemetryStore is the part of Tx that holds telemetry exports.
type TelemetryStore interface {
	// GetTelemetryExport returns a project's export, or ErrNotFound.
	GetTelemetryExport(ctx context.Context, projectID string) (TelemetryExport, error)
	// PutTelemetryExport creates or replaces a project's export; the
	// project must exist. CreatedAt is kept on a replace.
	PutTelemetryExport(ctx context.Context, e *TelemetryExport) error
	// DeleteTelemetryExport deletes a project's export, or returns
	// ErrNotFound if it has none.
	DeleteTelemetryExport(ctx context.Context, projectID string) error
	// ListTelemetryExports returns up to limit exports of live projects
	// (not deleted) with a project ID above afterProjectID, in project
	// ID order.
	ListTelemetryExports(ctx context.Context, afterProjectID string, limit int) ([]TelemetryExport, error)
}

// Limits of a telemetry export's headers.
const (
	MaxTelemetryHeaders        = 16
	MaxTelemetryHeaderValueLen = 4096
	maxTelemetryURLLen         = 2048
)

// headerToken is RFC 9110's token, the syntax of a field name.
var headerToken = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")

// reservedTelemetryHeaders are set by Pigeon or by HTTP itself.
var reservedTelemetryHeaders = []string{
	"host", "content-length", "content-type", "content-encoding", "transfer-encoding",
	"connection", "keep-alive", "te", "trailer", "upgrade", "proxy-authorization", "proxy-connection",
}

// ValidateOTLPEndpoint checks an export's base URL: http or https (the
// service decides whether http is allowed), a host, and no credentials,
// query or fragment, which would leak into logs or be dropped.
func ValidateOTLPEndpoint(s string) error {
	if s == "" || len(s) > maxTelemetryURLLen {
		return invalidf("otlp_endpoint must be 1–%d bytes", maxTelemetryURLLen)
	}
	u, err := url.Parse(s)
	if err != nil {
		return invalidf("otlp_endpoint: %v", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return invalidf("otlp_endpoint must be an http or https URL")
	}
	if u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return invalidf("otlp_endpoint must have a host and no user info, query or fragment")
	}
	return nil
}

// ValidateTelemetryHeaders checks an export's headers: at most
// MaxTelemetryHeaders, token names (case-insensitively distinct, none
// that HTTP or Pigeon sets) and values without control characters.
func ValidateTelemetryHeaders(h map[string]string) error {
	if len(h) > MaxTelemetryHeaders {
		return invalidf("at most %d headers", MaxTelemetryHeaders)
	}
	seen := map[string]bool{}
	for name, v := range h {
		lower := strings.ToLower(name)
		if !headerToken.MatchString(name) {
			return invalidf("header name %q is not a token", name)
		}
		if seen[lower] {
			return invalidf("header %q given twice", name)
		}
		seen[lower] = true
		if slices.Contains(reservedTelemetryHeaders, lower) {
			return invalidf("header %q is set by Pigeon", name)
		}
		if len(v) > MaxTelemetryHeaderValueLen {
			return invalidf("header %q is longer than %d bytes", name, MaxTelemetryHeaderValueLen)
		}
		for _, r := range v {
			if r < 0x20 && r != '\t' || r == 0x7f {
				return invalidf("header %q contains a control character", name)
			}
		}
	}
	return nil
}

// Limits of custom tenant telemetry resource attributes.
const (
	MaxTelemetryResourceAttributes = 16
	maxResourceAttrKeyLen          = 64
	maxResourceAttrValueLen        = 256
)

var (
	resourceAttrKey      = regexp.MustCompile("^[A-Za-z0-9._-]+$")
	reservedResourceKeys = []string{"project_id", "branch_id", "endpoint_id", "compute_id", "service.name"}
)

// ValidateResourceAttributes checks custom OTLP resource attributes on a
// TelemetryExport.
func ValidateResourceAttributes(attrs map[string]string) error {
	if len(attrs) > MaxTelemetryResourceAttributes {
		return invalidf("at most %d resource_attributes", MaxTelemetryResourceAttributes)
	}
	for k, v := range attrs {
		if k == "" || len(k) > maxResourceAttrKeyLen || !resourceAttrKey.MatchString(k) {
			return invalidf("resource attribute key %q is invalid", k)
		}
		if slices.Contains(reservedResourceKeys, k) {
			return invalidf("resource attribute key %q is reserved by Pigeon", k)
		}
		if len(v) > maxResourceAttrValueLen {
			return invalidf("resource attribute %q is longer than %d bytes", k, maxResourceAttrValueLen)
		}
		for _, r := range v {
			if r < 0x20 || r == 0x7f {
				return invalidf("resource attribute %q contains a control character", k)
			}
		}
	}
	return nil
}
