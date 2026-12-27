// Package audit records admin changes to keys, teams and configuration.
package audit

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// Entry is one admin change.
type Entry struct {
	Time   time.Time `json:"time"`
	Actor  string    `json:"actor"`
	Action string    `json:"action"` // create | update | delete | reload
	Kind   string    `json:"kind"`   // key | team | config
	Name   string    `json:"name"`
	Detail string    `json:"detail,omitempty"`
}

type Store interface {
	Add(ctx context.Context, e Entry) error
	List(ctx context.Context, limit int) ([]Entry, error)
}

// maxEntries is the number of entries kept per store.
const maxEntries = 500

func clampLimit(limit int) int {
	if limit <= 0 {
		return 50
	}
	if limit > 200 {
		return 200
	}
	return limit
}

// Memory keeps the newest entries in process memory.
type Memory struct {
	mu      sync.Mutex
	entries []Entry
	max     int
}

func NewMemory() *Memory {
	return &Memory{max: maxEntries}
}

func (m *Memory) Add(_ context.Context, e Entry) error {
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = append([]Entry{e}, m.entries...)
	if len(m.entries) > m.max {
		m.entries = m.entries[:m.max]
	}
	return nil
}

func (m *Memory) List(_ context.Context, limit int) ([]Entry, error) {
	limit = clampLimit(limit)
	m.mu.Lock()
	defer m.mu.Unlock()
	n := len(m.entries)
	if n > limit {
		n = limit
	}
	out := make([]Entry, n)
	copy(out, m.entries[:n])
	return out, nil
}

// Redis keeps the newest entries in a list, so all instances share them.
type Redis struct {
	client *redis.Client
	key    string
	max    int
}

func NewRedis(client *redis.Client, prefix string) *Redis {
	return &Redis{client: client, key: prefix + "audit", max: maxEntries}
}

func (r *Redis) Add(ctx context.Context, e Entry) error {
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	pipe := r.client.TxPipeline()
	pipe.LPush(ctx, r.key, raw)
	pipe.LTrim(ctx, r.key, 0, int64(r.max-1))
	_, err = pipe.Exec(ctx)
	return err
}

func (r *Redis) List(ctx context.Context, limit int) ([]Entry, error) {
	limit = clampLimit(limit)
	raw, err := r.client.LRange(ctx, r.key, 0, int64(limit-1)).Result()
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(raw))
	for _, item := range raw {
		var e Entry
		if json.Unmarshal([]byte(item), &e) == nil {
			out = append(out, e)
		}
	}
	return out, nil
}

var _ Store = (*Memory)(nil)
var _ Store = (*Redis)(nil)
