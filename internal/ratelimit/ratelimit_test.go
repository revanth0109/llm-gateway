package ratelimit

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestAllowBurstAndRefill(t *testing.T) {
	now := time.Unix(0, 0)
	l := New()
	l.now = func() time.Time { return now }
	ctx := context.Background()

	if !l.Allow(ctx, "k", 2) || !l.Allow(ctx, "k", 2) {
		t.Fatal("burst of 2 requests must pass")
	}
	if l.Allow(ctx, "k", 2) {
		t.Fatal("third request in the same instant must fail")
	}
	now = now.Add(30 * time.Second)
	if !l.Allow(ctx, "k", 2) {
		t.Fatal("one token must refill after 30s")
	}
	if !l.Allow(ctx, "other", 2) {
		t.Fatal("other keys have their own bucket")
	}
	if !l.Allow(ctx, "unlimited", 0) {
		t.Fatal("0 means unlimited")
	}
}

func TestRedisLimiter(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { client.Close() })
	ctx := context.Background()

	l := NewRedis(client, "gw:")
	if !l.Allow(ctx, "k", 2) || !l.Allow(ctx, "k", 2) {
		t.Fatal("burst of 2 requests must pass")
	}
	if l.Allow(ctx, "k", 2) {
		t.Fatal("third request must be limited")
	}
	if !l.Allow(ctx, "other", 2) {
		t.Fatal("other keys have their own bucket")
	}
	if !l.Allow(ctx, "unlimited", 0) {
		t.Fatal("0 means unlimited")
	}

	// A second limiter on the same Redis shares the bucket.
	l2 := NewRedis(client, "gw:")
	if l2.Allow(ctx, "k", 2) {
		t.Fatal("bucket must be shared across limiter instances")
	}
}
