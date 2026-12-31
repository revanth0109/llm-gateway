// Package keystore stores virtual gateway keys and teams, in memory or Redis.
// Keys are kept as SHA-256 hashes of their values, never as plain text.
package keystore

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// Key is a virtual gateway key created at run time. ValueHash holds the
// lowercase hex SHA-256 digest of the key value.
type Key struct {
	Name             string     `json:"name"`
	ValueHash        string     `json:"value_hash,omitempty"`
	Team             string     `json:"team,omitempty"`
	BudgetUSD        float64    `json:"budget_usd,omitempty"` // daily budget
	MonthlyBudgetUSD float64    `json:"monthly_budget_usd,omitempty"`
	RateLimitRPM     int        `json:"rate_limit_rpm,omitempty"`
	AllowedRoutes    []string   `json:"allowed_routes,omitempty"`
	Disabled         bool       `json:"disabled,omitempty"`
	ExpiresAt        *time.Time `json:"expires_at,omitempty"`
}

// Expired reports whether the key is not valid at now.
func (k Key) Expired(now time.Time) bool {
	return k.ExpiresAt != nil && !k.ExpiresAt.IsZero() && !now.Before(*k.ExpiresAt)
}

// Team groups keys and can carry its own daily budget and rate limit.
type Team struct {
	Name             string  `json:"name"`
	BudgetUSD        float64 `json:"budget_usd,omitempty"` // daily budget
	MonthlyBudgetUSD float64 `json:"monthly_budget_usd,omitempty"`
	RateLimitRPM     int     `json:"rate_limit_rpm,omitempty"`
}

// HashValue returns the SHA-256 digest of a key value as lowercase hex.
func HashValue(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// EqualHash compares two digests in constant time.
func EqualHash(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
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
	mu    sync.RWMutex
	keys  map[string]Key
	teams map[string]Team
}

func NewMemory() *Memory {
	return &Memory{keys: map[string]Key{}, teams: map[string]Team{}}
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
	hash := HashValue(value)
	m.mu.RLock()
	defer m.mu.RUnlock()
	var found Key
	ok := false
	// Check every key without an early exit so the time does not depend on
	// which entry matched.
	for _, k := range m.keys {
		if EqualHash(k.ValueHash, hash) {
			found, ok = k, true
		}
	}
	return found, ok, nil
}

func (m *Memory) PutKey(_ context.Context, k Key) error {
	if k.Name == "" || k.ValueHash == "" {
		return fmt.Errorf("key needs a name and a value hash")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keys[k.Name] = k
	return nil
}

func (m *Memory) DeleteKey(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.keys, name)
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

// storedKey reads both the current key format and the old one that kept the
// plain text value in the "value" JSON field.
type storedKey struct {
	Key
	Value string `json:"value,omitempty"`
}

func decodeStoredKey(raw []byte) (Key, string, error) {
	var stored storedKey
	if err := json.Unmarshal(raw, &stored); err != nil {
		return Key{}, "", err
	}
	k := stored.Key
	if k.ValueHash == "" && stored.Value != "" {
		k.ValueHash = HashValue(stored.Value)
	}
	return k, stored.Value, nil
}

// isKeyHash reports whether s is a lowercase hex SHA-256 digest.
func isKeyHash(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Migrate converts virtual keys stored in the old plain text format to SHA-256
// hashes. It removes the plain text value field from every key and deletes old
// plain text entries from the values hash. It is safe to run more than once.
func (r *Redis) Migrate(ctx context.Context) error {
	all, err := r.client.HGetAll(ctx, r.prefix+"keys").Result()
	if err != nil {
		return err
	}
	var firstErr error
	keys := make(map[string]Key, len(all))
	for name, raw := range all {
		k, legacyValue, err := decodeStoredKey([]byte(raw))
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("key %q: %w", name, err)
			}
			continue
		}
		k.Name = name
		if legacyValue != "" {
			if err := r.migrateEntry(ctx, k, legacyValue); err != nil {
				if firstErr == nil {
					firstErr = fmt.Errorf("migrate key %q: %w", name, err)
				}
				continue
			}
			keys[name] = k
			continue
		}
		if k.ValueHash == "" {
			if firstErr == nil {
				firstErr = fmt.Errorf("key %q has no value", name)
			}
			continue
		}
		if err := r.client.HSet(ctx, r.prefix+"values", k.ValueHash, name).Err(); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		keys[name] = k
	}

	values, err := r.client.HGetAll(ctx, r.prefix+"values").Result()
	if err != nil {
		if firstErr == nil {
			firstErr = err
		}
		return firstErr
	}
	var stale []string
	for field, name := range values {
		if !isKeyHash(field) {
			stale = append(stale, field)
			continue
		}
		if k, ok := keys[name]; ok && !EqualHash(k.ValueHash, field) {
			stale = append(stale, field)
		}
	}
	if len(stale) > 0 {
		if err := r.client.HDel(ctx, r.prefix+"values", stale...).Err(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// migrateEntry rewrites one old key with its hash and removes the plain text
// value from the values hash.
func (r *Redis) migrateEntry(ctx context.Context, k Key, legacyValue string) error {
	if k.ValueHash == "" {
		k.ValueHash = HashValue(legacyValue)
	}
	raw, err := json.Marshal(k)
	if err != nil {
		return err
	}
	pipe := r.client.TxPipeline()
	pipe.HSet(ctx, r.prefix+"keys", k.Name, raw)
	pipe.HSet(ctx, r.prefix+"values", k.ValueHash, k.Name)
	if legacyValue != k.ValueHash {
		pipe.HDel(ctx, r.prefix+"values", legacyValue)
	}
	_, err = pipe.Exec(ctx)
	return err
}

func (r *Redis) ListKeys(ctx context.Context) ([]Key, error) {
	all, err := r.client.HGetAll(ctx, r.prefix+"keys").Result()
	if err != nil {
		return nil, err
	}
	out := make([]Key, 0, len(all))
	for _, raw := range all {
		k, _, err := decodeStoredKey([]byte(raw))
		if err == nil {
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (r *Redis) GetKey(ctx context.Context, value string) (Key, bool, error) {
	hash := HashValue(value)
	name, err := r.client.HGet(ctx, r.prefix+"values", hash).Result()
	if err == redis.Nil {
		return r.getLegacyKey(ctx, value, hash)
	}
	if err != nil {
		return Key{}, false, err
	}
	k, legacyValue, ok, err := r.getStored(ctx, name)
	if err != nil || !ok {
		return Key{}, false, err
	}
	if !EqualHash(k.ValueHash, hash) {
		return r.getLegacyKey(ctx, value, hash)
	}
	if legacyValue != "" {
		if err := r.migrateEntry(ctx, k, legacyValue); err != nil {
			return Key{}, false, err
		}
	}
	return k, true, nil
}

// getLegacyKey reads a key from the old plain text values index and migrates
// it in place. hash is the digest of value supplied by the caller.
func (r *Redis) getLegacyKey(ctx context.Context, value, hash string) (Key, bool, error) {
	name, err := r.client.HGet(ctx, r.prefix+"values", value).Result()
	if err == redis.Nil {
		return Key{}, false, nil
	}
	if err != nil {
		return Key{}, false, err
	}
	k, legacyValue, ok, err := r.getStored(ctx, name)
	if err != nil || !ok {
		return Key{}, false, err
	}
	if legacyValue == "" || !EqualHash(k.ValueHash, hash) {
		return Key{}, false, nil
	}
	if err := r.migrateEntry(ctx, k, legacyValue); err != nil {
		return Key{}, false, err
	}
	return k, true, nil
}

func (r *Redis) PutKey(ctx context.Context, k Key) error {
	if k.Name == "" || k.ValueHash == "" {
		return fmt.Errorf("key needs a name and a value hash")
	}
	old, legacyValue, found, err := r.getStored(ctx, k.Name)
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(k)
	pipe := r.client.TxPipeline()
	pipe.HSet(ctx, r.prefix+"keys", k.Name, raw)
	pipe.HSet(ctx, r.prefix+"values", k.ValueHash, k.Name)
	if found && old.ValueHash != "" && old.ValueHash != k.ValueHash {
		pipe.HDel(ctx, r.prefix+"values", old.ValueHash)
	}
	if found && legacyValue != "" && legacyValue != k.ValueHash {
		pipe.HDel(ctx, r.prefix+"values", legacyValue)
	}
	_, err = pipe.Exec(ctx)
	return err
}

func (r *Redis) getStored(ctx context.Context, name string) (Key, string, bool, error) {
	raw, err := r.client.HGet(ctx, r.prefix+"keys", name).Result()
	if err == redis.Nil {
		return Key{}, "", false, nil
	}
	if err != nil {
		return Key{}, "", false, err
	}
	k, legacyValue, err := decodeStoredKey([]byte(raw))
	if err != nil {
		return Key{}, "", false, err
	}
	k.Name = name
	return k, legacyValue, true, nil
}

func (r *Redis) DeleteKey(ctx context.Context, name string) error {
	old, legacyValue, found, err := r.getStored(ctx, name)
	if err != nil {
		return err
	}
	pipe := r.client.TxPipeline()
	if found {
		if old.ValueHash != "" {
			pipe.HDel(ctx, r.prefix+"values", old.ValueHash)
		}
		if legacyValue != "" && legacyValue != old.ValueHash {
			pipe.HDel(ctx, r.prefix+"values", legacyValue)
		}
	}
	pipe.HDel(ctx, r.prefix+"keys", name)
	_, err = pipe.Exec(ctx)
	return err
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
