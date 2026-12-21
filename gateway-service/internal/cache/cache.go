// Package cache is a small TTL cache that loads each missing key once.
package cache

import (
	"context"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

type entry[V any] struct {
	value   V
	expires time.Time
}

type TTL[K comparable, V any] struct {
	ttl   time.Duration
	max   int
	mu    sync.Mutex
	items map[K]entry[V]
	group singleflight.Group
}

func New[K comparable, V any](ttl time.Duration, maxEntries int) *TTL[K, V] {
	return &TTL[K, V]{ttl: ttl, max: maxEntries, items: map[K]entry[V]{}}
}

// Get returns the cached value or calls load. Errors are not cached.
// Concurrent callers for the same key share one load.
func (c *TTL[K, V]) Get(ctx context.Context, key K, load func(context.Context) (V, error)) (V, error) {
	now := time.Now()
	c.mu.Lock()
	e, ok := c.items[key]
	c.mu.Unlock()
	if ok && now.Before(e.expires) {
		return e.value, nil
	}

	v, err, _ := c.group.Do(fmt.Sprint(key), func() (any, error) {
		// The result is shared, so one caller's cancellation must not fail the others.
		lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		v, err := load(lctx)
		if err != nil {
			return v, err
		}
		c.put(key, v)
		return v, nil
	})
	if err != nil {
		var zero V
		return zero, err
	}
	return v.(V), nil
}

func (c *TTL[K, V]) put(key K, v V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if len(c.items) >= c.max {
		for k, e := range c.items {
			if now.After(e.expires) {
				delete(c.items, k)
			}
		}
		if len(c.items) >= c.max {
			clear(c.items)
		}
	}
	c.items[key] = entry[V]{value: v, expires: now.Add(c.ttl)}
}
