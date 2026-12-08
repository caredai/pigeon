// Package cache holds Pigeon's hot-path cache (architecture §2, §5.1): an
// in-process LRU of the proxy's access-control lookups, and the
// invalidation broadcast that keeps it, the other Pigeon replicas and the
// Neon proxies in step. Invalidations travel as the proxy's own
// notifications on the Valkey channel neondb-proxy-ws-updates, so one
// PUBLISH reaches both; without Valkey, PostgreSQL LISTEN/NOTIFY carries
// them between Pigeon replicas only, and the proxies wait out their TTL.
package cache

import (
	"container/list"
	"sync"
	"time"

	"github.com/caredai/pigeon/libs/core"
)

// AccessKey identifies a cached access-control answer: an endpoint (without
// "-pooler") and the role the client connects as.
type AccessKey struct {
	EndpointID string
	Role       string
}

type accessEntry[V any] struct {
	key       AccessKey
	projectID string
	value     V
	expires   time.Time
}

// AccessCache is a size- and TTL-bounded LRU of access-control answers.
// Each entry remembers its project, so an Invalidation can drop a whole
// project or one of its roles. It is safe for concurrent use.
//
// A lookup that misses reads Epoch before it loads from the store and
// passes it to Put; Put drops the value if an invalidation arrived in
// between, since the load may have read the state from before the change.
type AccessCache[V any] struct {
	mu    sync.Mutex
	max   int
	ttl   time.Duration
	now   func() time.Time
	ll    *list.List // front: most recently used
	items map[AccessKey]*list.Element
	epoch uint64
}

// NewAccessCache returns a cache of up to size entries, each kept at most
// ttl. now defaults to time.Now.
func NewAccessCache[V any](size int, ttl time.Duration, now func() time.Time) *AccessCache[V] {
	if now == nil {
		now = time.Now
	}
	return &AccessCache[V]{max: max(size, 1), ttl: ttl, now: now, ll: list.New(), items: map[AccessKey]*list.Element{}}
}

// Get returns the live entry for k.
func (c *AccessCache[V]) Get(k AccessKey) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var zero V
	el, ok := c.items[k]
	if !ok {
		return zero, false
	}
	e := el.Value.(*accessEntry[V])
	if !c.now().Before(e.expires) {
		c.remove(el)
		return zero, false
	}
	c.ll.MoveToFront(el)
	return e.value, true
}

// Epoch returns the invalidation counter for a following Put.
func (c *AccessCache[V]) Epoch() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.epoch
}

// Put stores v for k unless an invalidation arrived since epoch was read,
// and reports whether it did.
func (c *AccessCache[V]) Put(k AccessKey, projectID string, v V, epoch uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if epoch != c.epoch {
		return false
	}
	e := &accessEntry[V]{key: k, projectID: projectID, value: v, expires: c.now().Add(c.ttl)}
	if el, ok := c.items[k]; ok {
		el.Value = e
		c.ll.MoveToFront(el)
		return true
	}
	c.items[k] = c.ll.PushFront(e)
	for c.ll.Len() > c.max {
		c.remove(c.ll.Back())
	}
	return true
}

// Invalidate drops the entries inv covers. Invalidations are rare next to
// lookups, so it scans the whole cache.
func (c *AccessCache[V]) Invalidate(inv core.Invalidation) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.epoch++
	for el := c.ll.Front(); el != nil; {
		next := el.Next()
		e := el.Value.(*accessEntry[V])
		var hit bool
		switch inv.Kind {
		case core.InvalidateProject:
			hit = e.projectID == inv.ProjectID
		case core.InvalidateEndpoint:
			hit = e.key.EndpointID == inv.EndpointID
		case core.InvalidateRole:
			hit = e.projectID == inv.ProjectID && e.key.Role == inv.RoleName
		default:
			hit = true // an unknown kind: be safe
		}
		if hit {
			c.remove(el)
		}
		el = next
	}
}

// Flush drops every entry, for when invalidations may have been missed.
func (c *AccessCache[V]) Flush() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.epoch++
	c.ll.Init()
	clear(c.items)
}

// Len returns the number of entries, expired ones included.
func (c *AccessCache[V]) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ll.Len()
}

func (c *AccessCache[V]) remove(el *list.Element) {
	delete(c.items, el.Value.(*accessEntry[V]).key)
	c.ll.Remove(el)
}
