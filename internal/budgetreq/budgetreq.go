// Package budgetreq stores requests to raise the daily or monthly budget of a
// virtual key or a team. A request waits in the pending state until an admin
// approves or rejects it. Only one request can be pending for a key or a team,
// and a request can be reviewed only once.
package budgetreq

import (
	"context"
	"encoding/json"
	"errors"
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

var (
	// ErrExists means a request with the same ID already exists.
	ErrExists = errors.New("budget request already exists")
	// ErrPending means the key or team already has a pending request.
	ErrPending = errors.New("budget request already pending")
	// ErrNotFound means no request has the given ID.
	ErrNotFound = errors.New("budget request not found")
	// ErrReviewed means the request is no longer pending.
	ErrReviewed = errors.New("budget request already reviewed")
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
	// Create stores req if its ID is new and neither its key nor its team has
	// another pending request. The check and the write are one atomic step.
	// It returns ErrExists or ErrPending when the request cannot be stored.
	Create(ctx context.Context, req Request) error
	Get(ctx context.Context, id string) (Request, bool, error)
	// List returns requests filtered by target key and/or team and by status.
	// When key or team is set, a request matches if it is for that key or
	// that team.
	List(ctx context.Context, key, team, status string) ([]Request, error)
	// Resolve moves a pending request to status approved or rejected and
	// records the reviewer, time and note in one atomic step. It returns
	// ErrNotFound or ErrReviewed when the request cannot be resolved.
	Resolve(ctx context.Context, id, status, reviewedBy, note string, at time.Time) (Request, error)
	// Reopen returns a reviewed request to pending and clears the review
	// fields. It is used to undo a review when the budget update fails.
	Reopen(ctx context.Context, id string) (Request, error)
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
		return fmt.Errorf("%w: %q", ErrExists, req.ID)
	}
	if req.Status == StatusPending {
		for _, r := range m.requests {
			if r.Status != StatusPending {
				continue
			}
			if req.Key != "" && r.Key == req.Key {
				return ErrPending
			}
			if req.Team != "" && r.Team == req.Team {
				return ErrPending
			}
		}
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

func (m *Memory) Resolve(_ context.Context, id, status, reviewedBy, note string, at time.Time) (Request, error) {
	if status != StatusApproved && status != StatusRejected {
		return Request{}, fmt.Errorf("invalid review status %q", status)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	req, exists := m.requests[id]
	if !exists {
		return Request{}, ErrNotFound
	}
	if req.Status != StatusPending {
		return Request{}, fmt.Errorf("%w: %s", ErrReviewed, req.Status)
	}
	req.Status = status
	req.ReviewedBy = reviewedBy
	t := at.UTC()
	req.ReviewedAt = &t
	req.ReviewNote = note
	m.requests[id] = req
	return req, nil
}

func (m *Memory) Reopen(_ context.Context, id string) (Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	req, exists := m.requests[id]
	if !exists {
		return Request{}, ErrNotFound
	}
	if req.Status == StatusPending {
		return req, nil
	}
	req.Status = StatusPending
	req.ReviewedBy = ""
	req.ReviewedAt = nil
	req.ReviewNote = ""
	m.requests[id] = req
	return req, nil
}

// Redis stores budget requests in one hash so several gateway instances share
// them. Create, Resolve and Reopen run as Lua scripts, so their checks and
// writes cannot interleave with other instances.
type Redis struct {
	client *redis.Client
	key    string
}

func NewRedis(client *redis.Client, prefix string) *Redis {
	return &Redis{client: client, key: prefix + "budgetreq:requests"}
}

// createScript stores a request only when its ID is new and its key and team
// have no pending request.
const createScript = `
if redis.call('HEXISTS', KEYS[1], ARGV[1]) == 1 then
  return 'exists'
end
local req = cjson.decode(ARGV[2])
if req.status == 'pending' then
  for _, raw in ipairs(redis.call('HVALS', KEYS[1])) do
    local other = cjson.decode(raw)
    if other.status == 'pending' then
      if req.key and req.key ~= '' and other.key == req.key then
        return 'pending'
      end
      if req.team and req.team ~= '' and other.team == req.team then
        return 'pending'
      end
    end
  end
end
redis.call('HSET', KEYS[1], ARGV[1], ARGV[2])
return 'ok'
`

// resolveScript moves one pending request to its final status.
const resolveScript = `
local raw = redis.call('HGET', KEYS[1], ARGV[1])
if not raw then
  return {'notfound'}
end
local req = cjson.decode(raw)
if req.status ~= 'pending' then
  return {'reviewed', req.status}
end
req.status = ARGV[2]
if ARGV[3] ~= '' then req.reviewed_by = ARGV[3] else req.reviewed_by = nil end
req.reviewed_at = ARGV[4]
if ARGV[5] ~= '' then req.review_note = ARGV[5] else req.review_note = nil end
local encoded = cjson.encode(req)
redis.call('HSET', KEYS[1], ARGV[1], encoded)
return {'ok', encoded}
`

// reopenScript returns a reviewed request to pending.
const reopenScript = `
local raw = redis.call('HGET', KEYS[1], ARGV[1])
if not raw then
  return {'notfound'}
end
local req = cjson.decode(raw)
if req.status == 'pending' then
  return {'ok', raw}
end
req.status = 'pending'
req.reviewed_by = nil
req.reviewed_at = nil
req.review_note = nil
local encoded = cjson.encode(req)
redis.call('HSET', KEYS[1], ARGV[1], encoded)
return {'ok', encoded}
`

func (r *Redis) Create(ctx context.Context, req Request) error {
	if req.ID == "" {
		return fmt.Errorf("budget request needs an id")
	}
	res, err := r.client.Eval(ctx, createScript, []string{r.key}, req.ID, mustJSON(req)).Text()
	if err != nil {
		return err
	}
	switch res {
	case "ok":
		return nil
	case "exists":
		return fmt.Errorf("%w: %q", ErrExists, req.ID)
	case "pending":
		return ErrPending
	default:
		return fmt.Errorf("unexpected budget request create result %q", res)
	}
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

func (r *Redis) Resolve(ctx context.Context, id, status, reviewedBy, note string, at time.Time) (Request, error) {
	if status != StatusApproved && status != StatusRejected {
		return Request{}, fmt.Errorf("invalid review status %q", status)
	}
	return r.evalRequest(ctx, resolveScript, id, status, reviewedBy, at.UTC().Format(time.RFC3339Nano), note)
}

func (r *Redis) Reopen(ctx context.Context, id string) (Request, error) {
	return r.evalRequest(ctx, reopenScript, id)
}

func (r *Redis) evalRequest(ctx context.Context, script string, args ...any) (Request, error) {
	res, err := r.client.Eval(ctx, script, []string{r.key}, args...).Slice()
	if err != nil {
		return Request{}, err
	}
	if len(res) == 0 {
		return Request{}, fmt.Errorf("empty budget request script result")
	}
	code, _ := res[0].(string)
	switch code {
	case "ok":
		raw, _ := res[1].(string)
		var req Request
		if err := json.Unmarshal([]byte(raw), &req); err != nil {
			return Request{}, err
		}
		return req, nil
	case "notfound":
		return Request{}, ErrNotFound
	case "reviewed":
		if len(res) > 1 {
			if cur, _ := res[1].(string); cur != "" {
				return Request{}, fmt.Errorf("%w: %s", ErrReviewed, cur)
			}
		}
		return Request{}, ErrReviewed
	default:
		return Request{}, fmt.Errorf("unexpected budget request script result %q", code)
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

var _ Store = (*Memory)(nil)
var _ Store = (*Redis)(nil)
