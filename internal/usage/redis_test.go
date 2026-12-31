package usage

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestRedisStore(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { client.Close() })
	ctx := context.Background()
	s := NewRedis(client, "gw:")
	now := time.Now()

	for i := 0; i < 3; i++ {
		rec := Record{Key: "dev", Model: "mock-small", Cache: "miss", PromptTokens: 10, CompletionTokens: 5, CostUSD: 0.25, Status: 200, At: now}
		if i == 2 {
			rec.Cache = "hit"
			rec.CostUSD = 0
		}
		if err := s.Add(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}

	spent, err := s.SpentOn(ctx, "dev", now)
	if err != nil {
		t.Fatal(err)
	}
	if spent != 0.5 {
		t.Fatalf("spent = %v, want 0.5", spent)
	}
	month, err := s.SpentMonth(ctx, "dev", now)
	if err != nil {
		t.Fatal(err)
	}
	if month != 0.5 {
		t.Fatalf("month spent = %v, want 0.5", month)
	}

	sum, err := s.Summary(ctx, "dev", 7)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Requests != 3 || len(sum.Days) != 1 {
		t.Fatalf("unexpected summary: %+v", sum)
	}
	d := sum.Days[0]
	if d.CacheHits != 1 || d.PromptTokens != 30 || d.CompletionTokens != 15 || d.CostUSD != 0.5 {
		t.Fatalf("unexpected day stat: %+v", d)
	}
	if sum.SpentToday != 0.5 || sum.SpentMonth != 0.5 || len(sum.Recent) != 3 {
		t.Fatalf("unexpected summary totals: %+v", sum)
	}
	if got := sum.Recent[0].Status; got != 200 {
		t.Fatalf("recent record missing: %+v", sum.Recent[0])
	}
}
