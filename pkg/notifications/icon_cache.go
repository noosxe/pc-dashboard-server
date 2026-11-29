package notifications

import (
	"sync"
	"time"
)

// cache is a bounded map that evicts expired and then least recently used
// entries. A zero ttl means entries do not expire.
type cache[V any] struct {
	mu      sync.Mutex
	max     int
	ttl     time.Duration
	uses    uint64
	entries map[string]*cacheEntry[V]
}

type cacheEntry[V any] struct {
	value   V
	expires time.Time
	lastUse uint64
}

func newCache[V any](max int, ttl time.Duration) *cache[V] {
	return &cache[V]{max: max, ttl: ttl, entries: make(map[string]*cacheEntry[V])}
}

func (c *cache[V]) expired(e *cacheEntry[V], now time.Time) bool {
	return c.ttl > 0 && now.After(e.expires)
}

func (c *cache[V]) get(key string) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	e, ok := c.entries[key]
	if !ok || c.expired(e, time.Now()) {
		var zero V
		return zero, false
	}
	c.uses++
	e.lastUse = c.uses
	return e.value, true
}

func (c *cache[V]) put(key string, value V) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now()
	if _, ok := c.entries[key]; !ok && len(c.entries) >= c.max {
		var oldest string
		var oldestUse uint64
		for k, e := range c.entries {
			if c.expired(e, now) {
				delete(c.entries, k)
			} else if oldestUse == 0 || e.lastUse < oldestUse {
				oldest, oldestUse = k, e.lastUse
			}
		}
		if len(c.entries) >= c.max {
			delete(c.entries, oldest)
		}
	}
	c.uses++
	c.entries[key] = &cacheEntry[V]{value: value, expires: now.Add(c.ttl), lastUse: c.uses}
}

// flightGroup lets concurrent callers asking for the same key share one
// computation.
type flightGroup[V any] struct {
	mu    sync.Mutex
	calls map[string]*flightCall[V]
}

type flightCall[V any] struct {
	done  chan struct{}
	value V
}

func (g *flightGroup[V]) do(key string, compute func() V) V {
	g.mu.Lock()
	if call, ok := g.calls[key]; ok {
		g.mu.Unlock()
		<-call.done
		return call.value
	}
	if g.calls == nil {
		g.calls = make(map[string]*flightCall[V])
	}
	call := &flightCall[V]{done: make(chan struct{})}
	g.calls[key] = call
	g.mu.Unlock()

	defer func() {
		g.mu.Lock()
		delete(g.calls, key)
		g.mu.Unlock()
		close(call.done)
	}()
	call.value = compute()
	return call.value
}
