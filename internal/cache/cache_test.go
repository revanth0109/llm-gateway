package cache

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestMemorySetGet(t *testing.T) {
	ctx := context.Background()
	c := NewMemory(2)
	if err := c.Set(ctx, "a", []byte("1"), time.Minute); err != nil {
		t.Fatal(err)
	}
	v, ok, err := c.Get(ctx, "a")
	if err != nil || !ok || string(v) != "1" {
		t.Fatalf("unexpected get: %q %v %v", v, ok, err)
	}
	if _, ok, _ := c.Get(ctx, "missing"); ok {
		t.Fatal("missing key must miss")
	}
}

func TestMemoryExpiry(t *testing.T) {
	ctx := context.Background()
	c := NewMemory(4)
	if err := c.Set(ctx, "a", []byte("1"), time.Millisecond); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if _, ok, _ := c.Get(ctx, "a"); ok {
		t.Fatal("entry must expire")
	}
}

func TestMemoryEvictsOldest(t *testing.T) {
	ctx := context.Background()
	c := NewMemory(2)
	for _, k := range []string{"a", "b", "c"} {
		if err := c.Set(ctx, k, []byte(k), time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok, _ := c.Get(ctx, "a"); ok {
		t.Fatal("oldest entry must be evicted")
	}
	if _, ok, _ := c.Get(ctx, "c"); !ok {
		t.Fatal("newest entry must stay")
	}
}

func TestRedisSetGetAndExpiry(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { client.Close() })
	ctx := context.Background()
	c := NewRedis(client, "gw:")

	if err := c.Set(ctx, "a", []byte("1"), time.Minute); err != nil {
		t.Fatal(err)
	}
	v, ok, err := c.Get(ctx, "a")
	if err != nil || !ok || string(v) != "1" {
		t.Fatalf("unexpected get: %q %v %v", v, ok, err)
	}
	if !mr.Exists("gw:cache:a") {
		t.Fatal("entry must be stored under the prefix")
	}
	if _, ok, _ := c.Get(ctx, "missing"); ok {
		t.Fatal("missing key must miss")
	}
	mr.FastForward(2 * time.Minute)
	if _, ok, _ := c.Get(ctx, "a"); ok {
		t.Fatal("entry must expire")
	}
}

func TestKeyIsStableAndDistinct(t *testing.T) {
	k1, err := Key(map[string]string{"a": "b"})
	if err != nil {
		t.Fatal(err)
	}
	k2, _ := Key(map[string]string{"a": "b"})
	k3, _ := Key(map[string]string{"a": "c"})
	if k1 != k2 || k1 == k3 {
		t.Fatalf("unexpected keys: %s %s %s", k1, k2, k3)
	}
}
