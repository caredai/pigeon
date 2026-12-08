package cache

import (
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/core"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func TestAccessCache(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	c := NewAccessCache[string](3, time.Minute, clk.now)
	put := func(ep, role, project, v string) {
		t.Helper()
		if !c.Put(AccessKey{ep, role}, project, v, c.Epoch()) {
			t.Fatalf("put %s/%s refused", ep, role)
		}
	}
	get := func(ep, role string) string {
		v, _ := c.Get(AccessKey{ep, role})
		return v
	}
	put("ep-a", "app", "p1", "a-app")
	put("ep-a", "admin", "p1", "a-admin")
	put("ep-b", "app", "p2", "b-app")
	if get("ep-a", "app") != "a-app" {
		t.Fatal("miss")
	}
	// LRU: ep-a/admin is the least recently used.
	put("ep-c", "app", "p2", "c-app")
	if get("ep-a", "admin") != "" || c.Len() != 3 {
		t.Fatalf("eviction: len %d", c.Len())
	}
	// TTL.
	clk.t = clk.t.Add(time.Minute)
	if get("ep-a", "app") != "" {
		t.Fatal("expired entry returned")
	}

	put("ep-a", "app", "p1", "a-app")
	put("ep-a", "admin", "p1", "a-admin")
	put("ep-b", "app", "p2", "b-app")
	c.Invalidate(core.RoleChanged("p1", "app"))
	if get("ep-a", "app") != "" || get("ep-a", "admin") == "" || get("ep-b", "app") == "" {
		t.Fatal("role invalidation")
	}
	c.Invalidate(core.EndpointChanged("ep-b"))
	if get("ep-b", "app") != "" || get("ep-a", "admin") == "" {
		t.Fatal("endpoint invalidation")
	}
	put("ep-b", "app", "p2", "b-app")
	c.Invalidate(core.ProjectChanged("p1"))
	if get("ep-a", "admin") != "" || get("ep-b", "app") == "" {
		t.Fatal("project invalidation")
	}

	// A load that raced an invalidation is not stored.
	epoch := c.Epoch()
	c.Invalidate(core.ProjectChanged("p9"))
	if c.Put(AccessKey{"ep-z", "app"}, "p9", "stale", epoch) || get("ep-z", "app") != "" {
		t.Fatal("stale put stored")
	}
	c.Flush()
	if c.Len() != 0 {
		t.Fatal("flush")
	}
}
