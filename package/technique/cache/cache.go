// Package cache stores values for a limited time, in memory or in Redis.
package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	gocache "github.com/patrickmn/go-cache"
	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/singleflight"
)

// Store keeps encoded values. A ttl of 0 keeps a value until it is deleted.
type Store interface {
	Get(ctx context.Context, key string) (value []byte, found bool, err error)
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
	Delete(ctx context.Context, keys ...string) error
}

// Memory is a Store inside the process.
type Memory struct{ c *gocache.Cache }

// NewMemory creates a Memory that drops expired values at the given interval.
func NewMemory(cleanup time.Duration) *Memory {
	return &Memory{gocache.New(gocache.NoExpiration, cleanup)}
}

// Get implements Store.
func (m *Memory) Get(_ context.Context, key string) ([]byte, bool, error) {
	v, ok := m.c.Get(key)
	if !ok {
		return nil, false, nil
	}
	return append([]byte(nil), v.([]byte)...), true, nil
}

// Set implements Store.
func (m *Memory) Set(_ context.Context, key string, value []byte, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = gocache.NoExpiration
	}
	m.c.Set(key, append([]byte(nil), value...), ttl)
	return nil
}

// Delete implements Store.
func (m *Memory) Delete(_ context.Context, keys ...string) error {
	for _, k := range keys {
		m.c.Delete(k)
	}
	return nil
}

// Redis is a Store shared by all instances.
type Redis struct {
	c      redis.UniversalClient
	prefix string
}

// NewRedis creates a Redis store whose keys start with prefix.
func NewRedis(c redis.UniversalClient, prefix string) *Redis { return &Redis{c, prefix} }

// Get implements Store.
func (r *Redis) Get(ctx context.Context, key string) ([]byte, bool, error) {
	b, err := r.c.Get(ctx, r.prefix+key).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, false, nil
	}
	return b, err == nil, err
}

// Set implements Store.
func (r *Redis) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return r.c.Set(ctx, r.prefix+key, value, max(ttl, 0)).Err()
}

// Delete implements Store.
func (r *Redis) Delete(ctx context.Context, keys ...string) error {
	for _, k := range keys { // one by one: a cluster refuses keys of several slots
		if err := r.c.Del(ctx, r.prefix+k).Err(); err != nil {
			return err
		}
	}
	return nil
}

// Cache reads and writes typed values as JSON.
type Cache[T any] struct {
	store  Store
	flight singleflight.Group
}

// New creates a typed view of a store.
func New[T any](s Store) *Cache[T] { return &Cache[T]{store: s} }

// Get returns a cached value.
func (c *Cache[T]) Get(ctx context.Context, key string) (v T, found bool, err error) {
	b, found, err := c.store.Get(ctx, key)
	if err != nil || !found {
		return v, false, err
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return v, false, fmt.Errorf("cache: decode %s: %w", key, err)
	}
	return v, true, nil
}

// Set stores a value.
func (c *Cache[T]) Set(ctx context.Context, key string, v T, ttl time.Duration) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("cache: encode %s: %w", key, err)
	}
	return c.store.Set(ctx, key, b, ttl)
}

// Delete removes values.
func (c *Cache[T]) Delete(ctx context.Context, keys ...string) error {
	return c.store.Delete(ctx, keys...)
}

// GetOrLoad returns the cached value, or calls load and caches its result.
// Concurrent callers in this process share one load, which therefore does not
// end when a single caller gives up. When the store fails, load is still used.
func (c *Cache[T]) GetOrLoad(ctx context.Context, key string, ttl time.Duration, load func(context.Context) (T, error)) (T, error) {
	if v, found, err := c.Get(ctx, key); err == nil && found {
		return v, nil
	}
	ch := c.flight.DoChan(key, func() (any, error) {
		shared := context.WithoutCancel(ctx)
		v, err := load(shared)
		if err == nil {
			_ = c.Set(shared, key, v, ttl)
		}
		return v, err
	})
	var zero T
	select {
	case r := <-ch:
		if r.Err != nil {
			return zero, r.Err
		}
		v, _ := r.Val.(T)
		return v, nil
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}
