package core

import (
	"time"

	"github.com/caredai/pigeon/libs/pgident"
)

// UsageSource is the data-plane component that pushed a usage sample
// (architecture §5.1 item 6).
type UsageSource string

const (
	UsageSourcePageserver UsageSource = "pageserver"
	UsageSourceProxy      UsageSource = "proxy"
	UsageSourceAutoscaler UsageSource = "autoscaler"
)

// Valid reports whether s is a known source.
func (s UsageSource) Valid() bool {
	switch s {
	case UsageSourcePageserver, UsageSourceProxy, UsageSourceAutoscaler:
		return true
	}
	return false
}

// Raw metric names Pigeon keeps from the data plane's consumption_metrics
// pushes. Others are dropped when a push is parsed.
const (
	// pageserver, absolute, per timeline.
	MetricTimelineLogicalSize    = "timeline_logical_size"
	MetricWrittenSizeSinceParent = "written_size_since_parent"
	MetricPitrHistorySinceParent = "pitr_history_size_since_parent"
	// proxy, incremental, per endpoint; egress only.
	MetricProxyIOBytes = "proxy_io_bytes_per_client"
	// autoscaler-agent, incremental, per endpoint; vCPU-seconds.
	MetricEffectiveComputeSeconds = "effective_compute_seconds"
)

// UsageSample is one consumption_metrics event as Pigeon stores it.
//
// On insert, the sample names the object the data plane reported (Tenant
// and Timeline for the pageserver, EndpointID for the proxy and the
// autoscaler-agent) and the store resolves it to ProjectID and BranchID;
// a sample that resolves to no project is dropped. Read back by
// ClaimUsageSamples, the IDs are the resolved ones and Root says whether
// Timeline has no ancestor.
type UsageSample struct {
	// ID is assigned by the store.
	ID     int64
	Source UsageSource
	// IdempotencyKey deduplicates a sample per source: a repeated push
	// inserts nothing.
	IdempotencyKey string
	Metric         string

	Tenant     pgident.TenantID
	Timeline   pgident.TimelineID
	EndpointID string

	ProjectID string
	BranchID  string
	Root      bool

	// StartTime is set for incremental metrics; At is the stop time of an
	// incremental metric and the time of an absolute one.
	StartTime time.Time
	At        time.Time
	Value     int64
}

// Incremental reports whether s covers [StartTime, At) rather than giving
// a value at At.
func (s *UsageSample) Incremental() bool { return !s.StartTime.IsZero() }

// WebhookStatus is where a WebhookMessage is in its delivery.
type WebhookStatus string

const (
	WebhookPending   WebhookStatus = "pending"
	WebhookDelivered WebhookStatus = "delivered"
	// WebhookAbandoned: every attempt failed; it is not retried.
	WebhookAbandoned WebhookStatus = "abandoned"
)

// WebhookMessage is an outbound Standard Webhooks message (architecture
// §5.2 item 4), stored in the transaction that produced it and delivered
// later, so it exists if and only if that transaction commits.
type WebhookMessage struct {
	// ID is the webhook-id header: one per message, kept across retries,
	// so the receiver can deduplicate.
	ID string
	// Type is the payload's "type", for example "usage.batch".
	Type string
	// Body is the exact JSON payload that is signed and sent.
	Body      []byte
	CreatedAt time.Time

	Status        WebhookStatus
	Attempts      int
	NextAttemptAt time.Time
	// FinishedAt is when it was delivered or abandoned.
	FinishedAt time.Time
	LastError  string
}

// WebhookAttempt is the outcome of one delivery attempt.
type WebhookAttempt struct {
	ID string
	At time.Time
	// Err is empty when the receiver accepted the message.
	Err string
	// NextAttemptAt is when to retry after a failure; zero abandons the
	// message.
	NextAttemptAt time.Time
}
