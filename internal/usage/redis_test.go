package usage

import (
	"context"
	"math"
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

func TestRedisSpentMonthIncludesEarlierUsage(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { client.Close() })
	ctx := context.Background()
	s := NewRedis(client, "gw:")

	// Usage recorded before monthly totals existed is stored only in the
	// daily hashes. Seed those hashes directly, like old gateway records.
	for day, cost := range map[string]string{
		"2026-05-01": "0.30",
		"2026-05-15": "0.20",
		"2026-04-30": "9.99",
		"2026-06-01": "7.77",
	} {
		if err := client.HSet(ctx, "gw:usage:dev:"+day, "cost", cost).Err(); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.SpentMonth(ctx, "dev", time.Date(2026, 5, 20, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(got-0.5) > 1e-9 {
		t.Fatalf("month spent from earlier usage = %v, want 0.5", got)
	}

	// New usage adds to the same daily hashes and is counted once.
	now := time.Now().UTC()
	if err := client.HSet(ctx, "gw:usage:dev2:"+DayKey(now), "cost", "1.25").Err(); err != nil {
		t.Fatal(err)
	}
	if err := s.Add(ctx, Record{Key: "dev2", Model: "mock-small", CostUSD: 0.25, At: now}); err != nil {
		t.Fatal(err)
	}
	got, err = s.SpentMonth(ctx, "dev2", now)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(got-1.5) > 1e-9 {
		t.Fatalf("month spent with old and new usage = %v, want 1.5", got)
	}
	sum, err := s.Summary(ctx, "dev2", 7)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(sum.SpentMonth-1.5) > 1e-9 {
		t.Fatalf("summary month spent = %v, want 1.5", sum.SpentMonth)
	}
}
