// Package keystore stores virtual gateway keys and teams, in memory or Redis.
package keystore

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"

	"github.com/redis/go-redis/v9"
)

// Key is a virtual gateway key created at run time.
type Key struct {
	Name          string   `json:"name"`
	Value         string   `json:"value"`
	Team          string   `json:"team,omitempty"`
	BudgetUSD     float64  `json:"budget_usd,omitempty"`
	RateLimitRPM  int      `json:"rate_limit_rpm,omitempty"`
	AllowedRoutes []string `json:"allowed_routes,omitempty"`
	Disabled      bool     `json:"disabled,omitempty"`
}

// Team groups keys and can carry its own daily budget and rate limit.
type Team struct {
	Name         string  `json:"name"`
	BudgetUSD    float64 `json:"budget_usd,omitempty"`
	RateLimitRPM int     `json:"rate_limit_rpm,omitempty"`
}

type Store interface {
	ListKeys(ctx context.Context) ([]Key, error)
	GetKey(ctx context.Context, value string) (Key, bool, error)
	PutKey(ctx context.Context, k Key) error
	DeleteKey(ctx context.Context, name string) error
	ListTeams(ctx context.Context) ([]Team, error)
	GetTeam(ctx context.Context, name string) (Team, bool, error)
	PutTeam(ctx context.Context, t Team) error
	DeleteTeam(ctx context.Context, name string) error
}

// Memory is a process-local store for tests and single-instance runs.
type Memory struct {
	mu     sync.RWMutex
	keys   map[string]Key
	values map[string]string
	teams  map[string]Team
}

func NewMemory() *Memory {
	return &Memory{keys: map[string]Key{}, values: map[string]string{}, teams: map[string]Team{}}
}

func (m *Memory) ListKeys(_ context.Context) ([]Key, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Key, 0, len(m.keys))
	for _, k := range m.keys {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *Memory) GetKey(_ context.Context, value string) (Key, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	name, ok := m.values[value]
	if !ok {
		return Key{}, false, nil
	}
	k, ok := m.keys[name]
	return k, ok, nil
}

func (m *Memory) PutKey(_ context.Context, k Key) error {
	if k.Name == "" || k.Value == "" {
		return fmt.Errorf("key needs a name and a value")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if old, ok := m.keys[k.Name]; ok && old.Value != k.Value {
		delete(m.values, old.Value)
	}
	m.keys[k.Name] = k
	m.values[k.Value] = k.Name
	return nil
}

func (m *Memory) DeleteKey(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if old, ok := m.keys[name]; ok {
		delete(m.values, old.Value)
		delete(m.keys, name)
	}
	return nil
}

func (m *Memory) ListTeams(_ context.Context) ([]Team, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Team, 0, len(m.teams))
	for _, t := range m.teams {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *Memory) GetTeam(_ context.Context, name string) (Team, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	t, ok := m.teams[name]
	return t, ok, nil
}

func (m *Memory) PutTeam(_ context.Context, t Team) error {
	if t.Name == "" {
		return fmt.Errorf("team needs a name")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.teams[t.Name] = t
	return nil
}

func (m *Memory) DeleteTeam(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.teams, name)
	return nil
}

// Redis keeps keys and teams in hashes so several gateway instances share them.
type Redis struct {
	client *redis.Client
	prefix string
}

func NewRedis(client *redis.Client, prefix string) *Redis {
	return &Redis{client: client, prefix: prefix + "keystore:"}
}

func (r *Redis) ListKeys(ctx context.Context) ([]Key, error) {
	all, err := r.client.HGetAll(ctx, r.prefix+"keys").Result()
	if err != nil {
		return nil, err
	}
	out := make([]Key, 0, len(all))
	for _, raw := range all {
		var k Key
		if json.Unmarshal([]byte(raw), &k) == nil {
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (r *Redis) GetKey(ctx context.Context, value string) (Key, bool, error) {
	name, err := r.client.HGet(ctx, r.prefix+"values", value).Result()
	if err == redis.Nil {
		return Key{}, false, nil
	}
	if err != nil {
		return Key{}, false, err
	}
	raw, err := r.client.HGet(ctx, r.prefix+"keys", name).Result()
	if err == redis.Nil {
		return Key{}, false, nil
	}
	if err != nil {
		return Key{}, false, err
	}
	var k Key
	if err := json.Unmarshal([]byte(raw), &k); err != nil {
		return Key{}, false, err
	}
	return k, true, nil
}

func (r *Redis) PutKey(ctx context.Context, k Key) error {
	if k.Name == "" || k.Value == "" {
		return fmt.Errorf("key needs a name and a value")
	}
	if old, ok, err := r.getByName(ctx, k.Name); err == nil && ok && old.Value != k.Value {
		r.client.HDel(ctx, r.prefix+"values", old.Value)
	}
	raw, _ := json.Marshal(k)
	pipe := r.client.TxPipeline()
	pipe.HSet(ctx, r.prefix+"keys", k.Name, raw)
	pipe.HSet(ctx, r.prefix+"values", k.Value, k.Name)
	_, err := pipe.Exec(ctx)
	return err
}

func (r *Redis) getByName(ctx context.Context, name string) (Key, bool, error) {
	raw, err := r.client.HGet(ctx, r.prefix+"keys", name).Result()
	if err == redis.Nil {
		return Key{}, false, nil
	}
	if err != nil {
		return Key{}, false, err
	}
	var k Key
	if err := json.Unmarshal([]byte(raw), &k); err != nil {
		return Key{}, false, err
	}
	return k, true, nil
}

func (r *Redis) DeleteKey(ctx context.Context, name string) error {
	if old, ok, err := r.getByName(ctx, name); err == nil && ok {
		r.client.HDel(ctx, r.prefix+"values", old.Value)
	}
	return r.client.HDel(ctx, r.prefix+"keys", name).Err()
}

func (r *Redis) ListTeams(ctx context.Context) ([]Team, error) {
	all, err := r.client.HGetAll(ctx, r.prefix+"teams").Result()
	if err != nil {
		return nil, err
	}
	out := make([]Team, 0, len(all))
	for _, raw := range all {
		var t Team
		if json.Unmarshal([]byte(raw), &t) == nil {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (r *Redis) GetTeam(ctx context.Context, name string) (Team, bool, error) {
	raw, err := r.client.HGet(ctx, r.prefix+"teams", name).Result()
	if err == redis.Nil {
		return Team{}, false, nil
	}
	if err != nil {
		return Team{}, false, err
	}
	var t Team
	if err := json.Unmarshal([]byte(raw), &t); err != nil {
		return Team{}, false, err
	}
	return t, true, nil
}

func (r *Redis) PutTeam(ctx context.Context, t Team) error {
	if t.Name == "" {
		return fmt.Errorf("team needs a name")
	}
	raw, _ := json.Marshal(t)
	return r.client.HSet(ctx, r.prefix+"teams", t.Name, raw).Err()
}

func (r *Redis) DeleteTeam(ctx context.Context, name string) error {
	return r.client.HDel(ctx, r.prefix+"teams", name).Err()
}

var _ Store = (*Memory)(nil)
var _ Store = (*Redis)(nil)
