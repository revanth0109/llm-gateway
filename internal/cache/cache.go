// Package cache provides exact-match response caching with a Redis backend and
// an in-process LRU fallback so the gateway runs without Redis.
package cache

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

type Cache interface {
	Get(ctx context.Context, key string) ([]byte, bool, error)
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
	Ping(ctx context.Context) error
	Kind() string
}

// Key builds a stable cache key from any JSON-serialisable value.
func Key(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

type entry struct {
	key     string
	value   []byte
	expires time.Time
}

// Memory is a bounded LRU cache with per-entry expiry.
type Memory struct {
	mu      sync.Mutex
	max     int
	order   *list.List
	items   map[string]*list.Element
	hits    uint64
	misses  uint64
}

func NewMemory(max int) *Memory {
	if max <= 0 {
		max = 1000
	}
	return &Memory{max: max, order: list.New(), items: map[string]*list.Element{}}
}

func (m *Memory) Kind() string { return "memory" }

func (m *Memory) Get(_ context.Context, key string) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	el, ok := m.items[key]
	if !ok {
		m.misses++
		return nil, false, nil
	}
	e := el.Value.(*entry)
	if !e.expires.IsZero() && time.Now().After(e.expires) {
		m.order.Remove(el)
		delete(m.items, key)
		m.misses++
		return nil, false, nil
	}
	m.order.MoveToFront(el)
	m.hits++
	return e.value, true, nil
}

func (m *Memory) Set(_ context.Context, key string, value []byte, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var exp time.Time
	if ttl > 0 {
		exp = time.Now().Add(ttl)
	}
	if el, ok := m.items[key]; ok {
		e := el.Value.(*entry)
		e.value = value
		e.expires = exp
		m.order.MoveToFront(el)
		return nil
	}
	el := m.order.PushFront(&entry{key: key, value: value, expires: exp})
	m.items[key] = el
	for m.order.Len() > m.max {
		last := m.order.Back()
		if last == nil {
			break
		}
		m.order.Remove(last)
		delete(m.items, last.Value.(*entry).key)
	}
	return nil
}

func (m *Memory) Ping(context.Context) error { return nil }

type Stats struct {
	Hits   uint64
	Misses uint64
	Kind   string
}

func (m *Memory) Stats() Stats {
	m.mu.Lock()
	defer m.mu.Unlock()
	return Stats{Hits: m.hits, Misses: m.misses, Kind: "memory"}
}

// Redis stores entries as a JSON value under prefix+cache:key.
type Redis struct {
	client *redis.Client
	prefix string
}

func NewRedis(client *redis.Client, prefix string) *Redis {
	return &Redis{client: client, prefix: prefix + "cache:"}
}

func (r *Redis) Kind() string { return "redis" }

func (r *Redis) Get(ctx context.Context, key string) ([]byte, bool, error) {
	v, err := r.client.Get(ctx, r.prefix+key).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return v, true, nil
}

func (r *Redis) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return r.client.Set(ctx, r.prefix+key, value, ttl).Err()
}

func (r *Redis) Ping(ctx context.Context) error { return r.client.Ping(ctx).Err() }
