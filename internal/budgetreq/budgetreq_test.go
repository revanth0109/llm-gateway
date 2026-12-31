package budgetreq

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func testStore(t *testing.T, s Store) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	r1 := Request{
		ID: "br_1", Key: "app", CurrentDailyBudgetUSD: 5, DailyBudgetUSD: 10,
		Reason: "launch week traffic", Status: StatusPending, RequestedAt: now,
	}
	r2 := Request{
		ID: "br_2", Key: "other", CurrentMonthlyBudgetUSD: 50, MonthlyBudgetUSD: 100,
		Reason: "quarter end campaigns", Status: StatusPending, RequestedAt: now.Add(time.Second),
	}
	for _, r := range []Request{r1, r2} {
		if err := s.Create(ctx, r); err != nil {
			t.Fatalf("create %s: %v", r.ID, err)
		}
	}
	if err := s.Create(ctx, r1); err == nil {
		t.Fatal("duplicate create must fail")
	}

	got, ok, err := s.Get(ctx, "br_1")
	if err != nil || !ok || got.Key != "app" || got.DailyBudgetUSD != 10 || got.Reason == "" {
		t.Fatalf("get br_1: ok=%v err=%v req=%+v", ok, err, got)
	}
	if _, ok, err := s.Get(ctx, "missing"); err != nil || ok {
		t.Fatalf("get missing: ok=%v err=%v", ok, err)
	}

	all, err := s.List(ctx, "", "")
	if err != nil || len(all) != 2 || all[0].ID != "br_2" {
		t.Fatalf("list all: err=%v list=%+v", err, all)
	}
	own, err := s.List(ctx, "app", "")
	if err != nil || len(own) != 1 || own[0].ID != "br_1" {
		t.Fatalf("list by key: err=%v list=%+v", err, own)
	}

	got.Status = StatusApproved
	got.ReviewedBy = "admin"
	got.ReviewNote = "ok"
	if err := s.Update(ctx, got); err != nil {
		t.Fatalf("update: %v", err)
	}
	approved, err := s.List(ctx, "", StatusApproved)
	if err != nil || len(approved) != 1 || approved[0].ReviewNote != "ok" || approved[0].ReviewedBy != "admin" {
		t.Fatalf("list approved: err=%v list=%+v", err, approved)
	}
}

func TestMemoryStore(t *testing.T) {
	testStore(t, NewMemory())
}

func TestRedisStore(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { client.Close() })
	testStore(t, NewRedis(client, "gw:"))
}
