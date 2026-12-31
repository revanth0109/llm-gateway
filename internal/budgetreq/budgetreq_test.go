package budgetreq

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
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
	r3 := Request{
		ID: "br_3", Team: "eng", RequestedBy: "app", CurrentMonthlyBudgetUSD: 50, MonthlyBudgetUSD: 100,
		Reason: "team launch traffic", Status: StatusPending, RequestedAt: now.Add(2 * time.Second),
	}
	for _, r := range []Request{r1, r2, r3} {
		if err := s.Create(ctx, r); err != nil {
			t.Fatalf("create %s: %v", r.ID, err)
		}
	}
	if err := s.Create(ctx, r1); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate create error = %v, want ErrExists", err)
	}

	// A key and a team can each have only one pending request.
	dupKey := Request{
		ID: "br_dup_key", Key: "app", DailyBudgetUSD: 20,
		Reason: "second key request", Status: StatusPending, RequestedAt: now.Add(3 * time.Second),
	}
	if err := s.Create(ctx, dupKey); !errors.Is(err, ErrPending) {
		t.Fatalf("duplicate pending key error = %v, want ErrPending", err)
	}
	dupTeam := Request{
		ID: "br_dup_team", Team: "eng", RequestedBy: "app", DailyBudgetUSD: 20,
		Reason: "second team request", Status: StatusPending, RequestedAt: now.Add(3 * time.Second),
	}
	if err := s.Create(ctx, dupTeam); !errors.Is(err, ErrPending) {
		t.Fatalf("duplicate pending team error = %v, want ErrPending", err)
	}

	got, ok, err := s.Get(ctx, "br_1")
	if err != nil || !ok || got.Key != "app" || got.DailyBudgetUSD != 10 || got.Reason == "" {
		t.Fatalf("get br_1: ok=%v err=%v req=%+v", ok, err, got)
	}
	teamReq, ok, err := s.Get(ctx, "br_3")
	if err != nil || !ok || teamReq.Team != "eng" || teamReq.Key != "" || teamReq.RequestedBy != "app" {
		t.Fatalf("get br_3: ok=%v err=%v req=%+v", ok, err, teamReq)
	}
	if _, ok, err := s.Get(ctx, "missing"); err != nil || ok {
		t.Fatalf("get missing: ok=%v err=%v", ok, err)
	}

	all, err := s.List(ctx, "", "", "")
	if err != nil || len(all) != 3 || all[0].ID != "br_3" {
		t.Fatalf("list all: err=%v list=%+v", err, all)
	}
	own, err := s.List(ctx, "app", "", "")
	if err != nil || len(own) != 1 || own[0].ID != "br_1" {
		t.Fatalf("list by key: err=%v list=%+v", err, own)
	}
	team, err := s.List(ctx, "", "eng", "")
	if err != nil || len(team) != 1 || team[0].ID != "br_3" {
		t.Fatalf("list by team: err=%v list=%+v", err, team)
	}
	// A key with a team sees its own requests and its team requests.
	both, err := s.List(ctx, "app", "eng", "")
	if err != nil || len(both) != 2 || both[0].ID != "br_3" || both[1].ID != "br_1" {
		t.Fatalf("list by key and team: err=%v list=%+v", err, both)
	}

	// Resolve moves a pending request to its final state once.
	at := now.Add(4 * time.Second)
	resolved, err := s.Resolve(ctx, "br_1", StatusApproved, "admin", "ok", at)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if resolved.Status != StatusApproved || resolved.ReviewedBy != "admin" || resolved.ReviewNote != "ok" ||
		resolved.ReviewedAt == nil || !resolved.ReviewedAt.Equal(at) {
		t.Fatalf("resolved request = %+v", resolved)
	}
	if _, err := s.Resolve(ctx, "br_1", StatusApproved, "other-admin", "", at); !errors.Is(err, ErrReviewed) {
		t.Fatalf("second resolve error = %v, want ErrReviewed", err)
	}
	if _, err := s.Resolve(ctx, "br_1", StatusRejected, "other-admin", "", at); !errors.Is(err, ErrReviewed) {
		t.Fatalf("reject after approve error = %v, want ErrReviewed", err)
	}
	if _, err := s.Resolve(ctx, "missing", StatusApproved, "admin", "", at); !errors.Is(err, ErrNotFound) {
		t.Fatalf("resolve missing error = %v, want ErrNotFound", err)
	}

	approved, err := s.List(ctx, "", "", StatusApproved)
	if err != nil || len(approved) != 1 || approved[0].ReviewNote != "ok" || approved[0].ReviewedBy != "admin" {
		t.Fatalf("list approved: err=%v list=%+v", err, approved)
	}

	// Once the key request is reviewed, the key can ask again.
	again := Request{
		ID: "br_4", Key: "app", CurrentDailyBudgetUSD: 10, DailyBudgetUSD: 25,
		Reason: "launch day traffic", Status: StatusPending, RequestedAt: now.Add(5 * time.Second),
	}
	if err := s.Create(ctx, again); err != nil {
		t.Fatalf("create after review: %v", err)
	}

	// Reopen undoes a review claim.
	if _, err := s.Resolve(ctx, "br_2", StatusRejected, "admin", "use cache", at); err != nil {
		t.Fatalf("resolve reject: %v", err)
	}
	reopened, err := s.Reopen(ctx, "br_2")
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if reopened.Status != StatusPending || reopened.ReviewedBy != "" || reopened.ReviewedAt != nil || reopened.ReviewNote != "" {
		t.Fatalf("reopened request = %+v", reopened)
	}
	if _, err := s.Reopen(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("reopen missing error = %v, want ErrNotFound", err)
	}
}

func testStoreConcurrency(t *testing.T, s Store) {
	t.Helper()
	ctx := context.Background()
	const workers = 12

	start := make(chan struct{})
	var wg sync.WaitGroup
	var keyCreated, keyPending, teamCreated, teamPending int32
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			err := s.Create(ctx, Request{
				ID: fmt.Sprintf("br_key_%d", i), Key: "app", DailyBudgetUSD: 10,
				Reason: "concurrent key request", Status: StatusPending, RequestedAt: time.Now().UTC(),
			})
			switch {
			case err == nil:
				atomic.AddInt32(&keyCreated, 1)
			case errors.Is(err, ErrPending):
				atomic.AddInt32(&keyPending, 1)
			default:
				t.Errorf("create key request %d: %v", i, err)
			}
			err = s.Create(ctx, Request{
				ID: fmt.Sprintf("br_team_%d", i), Team: "eng", RequestedBy: "app", DailyBudgetUSD: 10,
				Reason: "concurrent team request", Status: StatusPending, RequestedAt: time.Now().UTC(),
			})
			switch {
			case err == nil:
				atomic.AddInt32(&teamCreated, 1)
			case errors.Is(err, ErrPending):
				atomic.AddInt32(&teamPending, 1)
			default:
				t.Errorf("create team request %d: %v", i, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	if keyCreated != 1 || keyPending != workers-1 {
		t.Fatalf("concurrent key creates: created=%d pending=%d", keyCreated, keyPending)
	}
	if teamCreated != 1 || teamPending != workers-1 {
		t.Fatalf("concurrent team creates: created=%d pending=%d", teamCreated, teamPending)
	}

	keyReqs, err := s.List(ctx, "app", "", StatusPending)
	if err != nil || len(keyReqs) != 1 {
		t.Fatalf("pending key requests: err=%v list=%+v", err, keyReqs)
	}
	teamReqs, err := s.List(ctx, "", "eng", StatusPending)
	if err != nil || len(teamReqs) != 1 {
		t.Fatalf("pending team requests: err=%v list=%+v", err, teamReqs)
	}

	// Only one of several simultaneous reviews can win.
	const reviewers = 8
	req := keyReqs[0]
	start = make(chan struct{})
	var won, lost int32
	for i := 0; i < reviewers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, err := s.Resolve(ctx, req.ID, StatusApproved, fmt.Sprintf("admin%d", i), "ok", time.Now().UTC())
			switch {
			case err == nil:
				atomic.AddInt32(&won, 1)
			case errors.Is(err, ErrReviewed):
				atomic.AddInt32(&lost, 1)
			default:
				t.Errorf("resolve %d: %v", i, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	if won != 1 || lost != reviewers-1 {
		t.Fatalf("concurrent reviews: won=%d lost=%d", won, lost)
	}
	got, ok, err := s.Get(ctx, req.ID)
	if err != nil || !ok || got.Status != StatusApproved || got.ReviewedBy == "" || got.ReviewedAt == nil {
		t.Fatalf("request after concurrent reviews: ok=%v err=%v req=%+v", ok, err, got)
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

func TestMemoryStoreConcurrency(t *testing.T) {
	testStoreConcurrency(t, NewMemory())
}

func TestRedisStoreConcurrency(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { client.Close() })
	testStoreConcurrency(t, NewRedis(client, "gw:"))
}
