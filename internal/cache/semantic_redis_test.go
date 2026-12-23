package cache

import (
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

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
