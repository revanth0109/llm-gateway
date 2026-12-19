// Package ratelimit implements per-key token buckets, in memory or in Redis.
package ratelimit

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// Limiter allows or rejects one request for a key. A limit of 0 means unlimited.
type Limiter interface {
	Allow(ctx context.Context, key string, perMinute int) bool
}

type bucket struct {
	tokens float64
	last   time.Time
}

// Keyed limits requests per minute for each gateway key in this process.
type Keyed struct {
	mu      sync.Mutex
	buckets map[string]*bucket
	now     func() time.Time
}

func New() *Keyed {
	return &Keyed{buckets: map[string]*bucket{}, now: time.Now}
}

// Allow takes one token from the key's bucket.
func (k *Keyed) Allow(_ context.Context, key string, perMinute int) bool {
	if perMinute <= 0 {
		return true
	}
	k.mu.Lock()
	defer k.mu.Unlock()

	now := k.now()
	b, ok := k.buckets[key]
	if !ok {
		b = &bucket{tokens: float64(perMinute), last: now}
		k.buckets[key] = b
	}
	elapsed := now.Sub(b.last).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * float64(perMinute) / 60.0
		if b.tokens > float64(perMinute) {
			b.tokens = float64(perMinute)
		}
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// redisTokenBucket is a token bucket shared by all gateway instances. Redis
// TIME keeps the clock the same on every instance.
var redisTokenBucket = redis.NewScript(`
local t = redis.call('TIME')
local now = tonumber(t[1]) + tonumber(t[2]) / 1000000
local rate = tonumber(ARGV[1])
local data = redis.call('HMGET', KEYS[1], 'tokens', 'ts')
local tokens = tonumber(data[1])
local ts = tonumber(data[2])
if tokens == nil then
  tokens = rate
  ts = now
end
local elapsed = now - ts
if elapsed > 0 then
  tokens = math.min(rate, tokens + elapsed * rate / 60.0)
end
local allowed = 0
if tokens >= 1 then
  tokens = tokens - 1
  allowed = 1
end
redis.call('HSET', KEYS[1], 'tokens', tostring(tokens), 'ts', tostring(now))
redis.call('PEXPIRE', KEYS[1], 120000)
return allowed
`)

// Redis keeps one token bucket per key in Redis so limits hold across
// several gateway instances. If Redis fails, requests are allowed.
type Redis struct {
	client *redis.Client
	prefix string
}

func NewRedis(client *redis.Client, prefix string) *Redis {
	return &Redis{client: client, prefix: prefix + "ratelimit:"}
}

func (r *Redis) Allow(ctx context.Context, key string, perMinute int) bool {
	if perMinute <= 0 {
		return true
	}
	n, err := redisTokenBucket.Run(ctx, r.client, []string{r.prefix + key}, perMinute).Int()
	if err != nil {
		return true
	}
	return n == 1
}

var _ Limiter = (*Keyed)(nil)
var _ Limiter = (*Redis)(nil)
var _ = fmt.Sprintf
