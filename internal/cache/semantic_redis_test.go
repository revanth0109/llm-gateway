package cache

import (
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestRedisSemanticVectorHit(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer client.Close()
	s := NewRedisSemantic(client, "gw:", 10)

	s.StoreVector("k1", "m1", []float32{1, 0, 0}, []byte(`{"ok":true}`), time.Minute)
	got, ok := s.LookupVector("m1", []float32{0.95, 0.05, 0}, 0.9)
	if !ok || string(got) != `{"ok":true}` {
		t.Fatalf("close vector missed: ok=%v value=%q", ok, got)
	}
	if _, ok := s.LookupVector("m1", []float32{0, 1, 0}, 0.9); ok {
		t.Fatal("far vector must miss")
	}
	if _, ok := s.LookupVector("other-model", []float32{1, 0, 0}, 0.9); ok {
		t.Fatal("a different model must not hit")
	}
}

func TestRedisSemanticHit(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer client.Close()
	s := NewRedisSemantic(client, "gw:", 10)

	s.Store("k1", "m1", "What is the capital of France?", []byte(`{"ok":true}`), time.Minute)
	got, ok := s.Lookup("m1", "Whats the capital of France?", 0.75)
	if !ok {
		t.Fatal("similar prompt missed")
	}
	if string(got) != `{"ok":true}` {
		t.Fatalf("value = %q", got)
	}
	if _, ok := s.Lookup("other-model", "Whats the capital of France?", 0.75); ok {
		t.Fatal("a different model must not hit")
	}
	if _, ok := s.Lookup("m1", "Write a poem about the sea", 0.75); ok {
		t.Fatal("a different prompt must not hit")
	}
}
