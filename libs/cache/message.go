package cache

import (
	"encoding/json"
	"fmt"

	"github.com/caredai/pigeon/libs/core"
)

// The proxy's invalidation notifications. Contract: ../neon
// proxy/src/redis/notifications.rs (Notification, InvalidateEndpoint,
// InvalidateProject, InvalidateRole; deserialize_json_string in
// proxy/src/util.rs), checked at neon 9df141174 on 2026-12-07. A message is
// {"topic": "<topic>", "data": "<JSON object as a string>"}; unknown topics
// and extra fields are ignored. The proxy applies each message again after
// 20 s (INVALIDATION_LAG) to catch answers it was caching meanwhile. In
// caredai/neon (6fec1f22b, 2026-12-12) the endpoint and project topics
// also drop the proxy's cached wake_compute answers for those endpoints,
// which Pigeon relies on when it stops or replaces a compute.
const (
	// ProxyChannel is the pub/sub channel the proxy subscribes to.
	ProxyChannel = "neondb-proxy-ws-updates"

	topicEndpoint = "/endpoint_settings_update"
	topicProject  = "/project_settings_update"
	topicRole     = "/role_setting_update"
)

// Aliases the proxy also accepts for the same notifications.
var topicAliases = map[string]string{
	"/allowed_ips_updated":                        topicProject,
	"/block_public_or_vpc_access_updated":         topicProject,
	"/allowed_vpc_endpoints_updated_for_projects": topicProject,
	"/password_updated":                           topicRole,
}

type message struct {
	Topic string `json:"topic"`
	Data  string `json:"data"`
}

// header is the part of a message read before its topic is known: data
// may be anything under a topic the proxy does not know.
type header struct {
	Topic string          `json:"topic"`
	Data  json.RawMessage `json:"data"`
}

type messageData struct {
	EndpointID  string   `json:"endpoint_id,omitempty"`
	EndpointIDs []string `json:"endpoint_ids,omitempty"`
	ProjectID   string   `json:"project_id,omitempty"`
	ProjectIDs  []string `json:"project_ids,omitempty"`
	RoleName    string   `json:"role_name,omitempty"`
}

// EncodeMessage returns the proxy notification for inv.
func EncodeMessage(inv core.Invalidation) (string, error) {
	var (
		topic string
		d     messageData
	)
	switch inv.Kind {
	case core.InvalidateProject:
		topic, d = topicProject, messageData{ProjectID: inv.ProjectID}
	case core.InvalidateEndpoint:
		topic, d = topicEndpoint, messageData{EndpointID: inv.EndpointID}
	case core.InvalidateRole:
		topic, d = topicRole, messageData{ProjectID: inv.ProjectID, RoleName: inv.RoleName}
	default:
		return "", fmt.Errorf("cache: unknown invalidation kind %q", inv.Kind)
	}
	if (topic == topicEndpoint && d.EndpointID == "") || (topic != topicEndpoint && d.ProjectID == "") ||
		(topic == topicRole && d.RoleName == "") {
		return "", fmt.Errorf("cache: incomplete invalidation %+v", inv)
	}
	data, err := json.Marshal(d)
	if err != nil {
		return "", err
	}
	out, err := json.Marshal(message{Topic: topic, Data: string(data)})
	return string(out), err
}

// DecodeMessage parses a notification as the proxy would. Topics Pigeon
// does not cache by (accounts) and unknown ones yield nothing.
func DecodeMessage(payload string) ([]core.Invalidation, error) {
	var m header
	if err := json.Unmarshal([]byte(payload), &m); err != nil {
		return nil, fmt.Errorf("cache: notification: %w", err)
	}
	topic := m.Topic
	if t, ok := topicAliases[topic]; ok {
		topic = t
	}
	if topic != topicEndpoint && topic != topicProject && topic != topicRole {
		return nil, nil
	}
	var (
		raw string
		d   messageData
	)
	if err := json.Unmarshal(m.Data, &raw); err != nil {
		return nil, fmt.Errorf("cache: notification %s: data is not a JSON string: %w", m.Topic, err)
	}
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		return nil, fmt.Errorf("cache: notification %s: %w", m.Topic, err)
	}
	var out []core.Invalidation
	switch topic {
	case topicEndpoint:
		for _, id := range append(d.EndpointIDs, d.EndpointID) {
			if id != "" {
				out = append(out, core.EndpointChanged(id))
			}
		}
	case topicProject:
		for _, id := range append(d.ProjectIDs, d.ProjectID) {
			if id != "" {
				out = append(out, core.ProjectChanged(id))
			}
		}
	case topicRole:
		if d.ProjectID != "" && d.RoleName != "" {
			out = append(out, core.RoleChanged(d.ProjectID, d.RoleName))
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("cache: notification %s has no IDs", m.Topic)
	}
	return out, nil
}
