// Package budgetreq stores requests to raise a virtual key's daily or monthly
// budget. A request waits in the pending state until an admin approves or
// rejects it.
package budgetreq

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	StatusPending  = "pending"
	StatusApproved = "approved"
	StatusRejected = "rejected"
)

// Request is one budget increase request for a virtual key or a team. Key is
// set for a key request and Team is set for a team request.
type Request struct {
	ID                      string     `json:"id"`
	Key                     string     `json:"key,omitempty"`
	Team                    string     `json:"team,omitempty"`
	RequestedBy             string     `json:"requested_by,omitempty"`
	CurrentDailyBudgetUSD   float64    `json:"current_daily_budget_usd"`
	CurrentMonthlyBudgetUSD float64    `json:"current_monthly_budget_usd"`
	DailyBudgetUSD          float64    `json:"daily_budget_usd,omitempty"`
	MonthlyBudgetUSD        float64    `json:"monthly_budget_usd,omitempty"`
	Reason                  string     `json:"reason"`
	Status                  string     `json:"status"`
	RequestedAt             time.Time  `json:"requested_at"`
	ReviewedBy              string     `json:"reviewed_by,omitempty"`
	ReviewedAt              *time.Time `json:"reviewed_at,omitempty"`
	ReviewNote              string     `json:"review_note,omitempty"`
}

type Store interface {
	Create(ctx context.Context, req Request) error
	Get(ctx context.Context, id string) (Request, bool, error)
	// List returns requests filtered by target key and/or team and by status.
	// When key or team is set, a request matches if it is for that key or
	// that team.
	List(ctx context.Context, key, team, status string) ([]Request, error)
	Update(ctx context.Context, req Request) error
}

func filter(list []Request, key, team, status string) []Request {
	out := make([]Request, 0, len(list))
	for _, r := range list {
		if key != "" || team != "" {
			if !((key != "" && r.Key == key) || (team != "" && r.Team == team)) {
				continue
			}
		}
		if status != "" && r.Status != status {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].RequestedAt.Equal(out[j].RequestedAt) {
			return out[i].ID > out[j].ID
		}
		return out[i].RequestedAt.After(out[j].RequestedAt)
	})
	return out
}

// Memory keeps budget requests in process memory.
type Memory struct {
	mu       sync.Mutex
	requests map[string]Request
}

func NewMemory() *Memory {
	return &Memory{requests: map[string]Request{}}
}

func (m *Memory) Create(_ context.Context, req Request) error {
	if req.ID == "" {
		return fmt.Errorf("budget request needs an id")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.requests[req.ID]; exists {
		return fmt.Errorf("budget request %q already exists", req.ID)
	}
	m.requests[req.ID] = req
	return nil
}

func (m *Memory) Get(_ context.Context, id string) (Request, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.requests[id]
	return r, ok, nil
}

func (m *Memory) List(_ context.Context, key, team, status string) ([]Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := make([]Request, 0, len(m.requests))
	for _, r := range m.requests {
		list = append(list, r)
	}
	return filter(list, key, team, status), nil
}

func (m *Memory) Update(_ context.Context, req Request) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.requests[req.ID]; !exists {
		return fmt.Errorf("budget request %q not found", req.ID)
	}
	m.requests[req.ID] = req
	return nil
}

// Redis stores budget requests in one hash so several gateway instances share
// them.
type Redis struct {
	client *redis.Client
	key    string
}

func NewRedis(client *redis.Client, prefix string) *Redis {
	return &Redis{client: client, key: prefix + "budgetreq:requests"}
}

func (r *Redis) Create(ctx context.Context, req Request) error {
	if req.ID == "" {
		return fmt.Errorf("budget request needs an id")
	}
	ok, err := r.client.HSetNX(ctx, r.key, req.ID, mustJSON(req)).Result()
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("budget request %q already exists", req.ID)
	}
	return nil
}

func (r *Redis) Get(ctx context.Context, id string) (Request, bool, error) {
	raw, err := r.client.HGet(ctx, r.key, id).Result()
	if err == redis.Nil {
		return Request{}, false, nil
	}
	if err != nil {
		return Request{}, false, err
	}
	var req Request
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		return Request{}, false, err
	}
	return req, true, nil
}

func (r *Redis) List(ctx context.Context, key, team, status string) ([]Request, error) {
	all, err := r.client.HGetAll(ctx, r.key).Result()
	if err != nil {
		return nil, err
	}
	list := make([]Request, 0, len(all))
	for _, raw := range all {
		var req Request
		if json.Unmarshal([]byte(raw), &req) == nil {
			list = append(list, req)
		}
	}
	return filter(list, key, team, status), nil
}

func (r *Redis) Update(ctx context.Context, req Request) error {
	exists, err := r.client.HExists(ctx, r.key, req.ID).Result()
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("budget request %q not found", req.ID)
	}
	return r.client.HSet(ctx, r.key, req.ID, mustJSON(req)).Err()
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

var _ Store = (*Memory)(nil)
var _ Store = (*Redis)(nil)
