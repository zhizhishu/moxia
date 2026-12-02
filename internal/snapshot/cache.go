// Package snapshot provides immutable, lock-free runtime configuration reads.
package snapshot

import (
	"sync"
	"sync/atomic"
)

type cacheState[K comparable, V any] struct{ values map[K]V }

// Cache serializes writers and publishes one immutable map per mutation. Both
// inputs and outputs are copied, so readers cannot mutate a published snapshot.
// Its zero value is usable; NewCache adds deep copying for reference-bearing V.
type Cache[K comparable, V any] struct {
	mu    sync.Mutex
	state atomic.Pointer[cacheState[K, V]]
	clone func(V) V
}

func NewCache[K comparable, V any](clone func(V) V) *Cache[K, V] {
	return &Cache[K, V]{clone: clone}
}

func (c *Cache[K, V]) copyValue(v V) V {
	if c.clone != nil {
		return c.clone(v)
	}
	return v
}

func (c *Cache[K, V]) Get(k K) (V, bool) {
	s := c.state.Load()
	if s != nil {
		if v, ok := s.values[k]; ok {
			return c.copyValue(v), true
		}
	}
	var zero V
	return zero, false
}

func (c *Cache[K, V]) GetAll() map[K]V {
	out := make(map[K]V)
	if s := c.state.Load(); s != nil {
		for k, v := range s.values {
			out[k] = c.copyValue(v)
		}
	}
	return out
}

func (c *Cache[K, V]) next() map[K]V {
	out := make(map[K]V)
	if s := c.state.Load(); s != nil {
		for k, v := range s.values {
			out[k] = v
		}
	}
	return out
}

func (c *Cache[K, V]) publish(values map[K]V) {
	c.state.Store(&cacheState[K, V]{values: values})
}

func (c *Cache[K, V]) Set(k K, v V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	next := c.next()
	next[k] = c.copyValue(v)
	c.publish(next)
}

func (c *Cache[K, V]) ReplaceAll(values map[K]V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	next := make(map[K]V, len(values))
	for k, v := range values {
		next[k] = c.copyValue(v)
	}
	c.publish(next)
}

func (c *Cache[K, V]) Update(k K, fn func(V, bool) (V, bool)) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	next := c.next()
	v, ok := next[k]
	v, keep := fn(c.copyValue(v), ok)
	if !keep {
		delete(next, k)
		c.publish(next)
		var zero V
		return zero, false
	}
	next[k] = c.copyValue(v)
	c.publish(next)
	return c.copyValue(v), true
}

func (c *Cache[K, V]) Del(keys ...K) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	next := c.next()
	count := 0
	for _, k := range keys {
		if _, ok := next[k]; ok {
			delete(next, k)
			count++
		}
	}
	c.publish(next)
	return count
}

func (c *Cache[K, V]) Clear() { c.ReplaceAll(nil) }
func (c *Cache[K, V]) Len() int {
	if s := c.state.Load(); s != nil {
		return len(s.values)
	}
	return 0
}
func (c *Cache[K, V]) Exists(keys ...K) bool {
	s := c.state.Load()
	for _, k := range keys {
		if s == nil {
			return false
		}
		if _, ok := s.values[k]; !ok {
			return false
		}
	}
	return true
}
