package cache

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/redis/go-redis/v9"
)

// RedisSemantic is a semantic cache stored in Redis, so all gateway instances
// share it. Each model has one hash of entries; Lookup compares up to max
// entries by character-trigram similarity.
type RedisSemantic struct {
	client *redis.Client
	prefix string
	max    int
}

func NewRedisSemantic(client *redis.Client, prefix string, max int) *RedisSemantic {
	if max <= 0 {
		max = 500
	}
	return &RedisSemantic{client: client, prefix: prefix + "semantic:", max: max}
}

type redisSemEntry struct {
	Key   string    `json:"k"`
	Grams []string  `json:"g,omitempty"`
	Vec   []float32 `json:"vec,omitempty"`
	Value []byte    `json:"v"`
	Exp   int64     `json:"e"`
}

func (s *RedisSemantic) itemsKey(model string) string { return s.prefix + "items:" + model }

func (s *RedisSemantic) Store(key, model, prompt string, value []byte, ttl time.Duration) {
	grams := trigrams(prompt)
	if len(grams) == 0 {
		return
	}
	list := make([]string, 0, len(grams))
	for g := range grams {
		list = append(list, g)
	}
	s.storeEntry(key, model, redisSemEntry{Key: key, Grams: list, Value: value, Exp: expiryUnix(ttl)})
}

// StoreVector stores an entry with its embedding vector.
func (s *RedisSemantic) StoreVector(key, model string, vec []float32, value []byte, ttl time.Duration) {
	if len(vec) == 0 {
		return
	}
	s.storeEntry(key, model, redisSemEntry{Key: key, Vec: vec, Value: value, Exp: expiryUnix(ttl)})
}

func expiryUnix(ttl time.Duration) int64 {
	if ttl <= 0 {
		return 0
	}
	return time.Now().Add(ttl).Unix()
}

func (s *RedisSemantic) storeEntry(key, model string, entry redisSemEntry) {
	raw, err := json.Marshal(entry)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	items := s.itemsKey(model)
	if err := s.client.HSet(ctx, items, key, raw).Err(); err != nil {
		return
	}
	n, err := s.client.HLen(ctx, items).Result()
	if err != nil || n <= int64(s.max) {
		return
	}
	all, err := s.client.HGetAll(ctx, items).Result()
	if err != nil {
		return
	}
	type pair struct {
		field string
		exp   int64
	}
	entries := make([]pair, 0, len(all))
	for field, raw := range all {
		var e redisSemEntry
		if json.Unmarshal([]byte(raw), &e) == nil {
			entries = append(entries, pair{field: field, exp: e.Exp})
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].exp < entries[j].exp })
	remove := len(entries) - s.max
	for i := 0; i < remove; i++ {
		s.client.HDel(ctx, items, entries[i].field)
	}
}

func (s *RedisSemantic) Lookup(model, prompt string, threshold float64) ([]byte, bool) {
	grams := trigrams(prompt)
	if len(grams) == 0 {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	items := s.itemsKey(model)
	all, err := s.client.HGetAll(ctx, items).Result()
	if err != nil || len(all) == 0 {
		return nil, false
	}
	now := time.Now().Unix()
	bestScore := 0.0
	bestField := ""
	var bestValue []byte
	var expired []string
	for field, raw := range all {
		var e redisSemEntry
		if json.Unmarshal([]byte(raw), &e) != nil {
			continue
		}
		if e.Exp > 0 && now > e.Exp {
			expired = append(expired, field)
			continue
		}
		set := make(map[string]struct{}, len(e.Grams))
		for _, g := range e.Grams {
			set[g] = struct{}{}
		}
		score := jaccard(grams, set)
		if score >= threshold && (bestField == "" || score > bestScore) {
			bestScore = score
			bestField = field
			bestValue = e.Value
		}
	}
	if len(expired) > 0 {
		s.client.HDel(ctx, items, expired...)
	}
	if bestField == "" {
		return nil, false
	}
	return append([]byte(nil), bestValue...), true
}

// LookupVector compares the embedding vector with stored entries of the same
// model by cosine similarity.
func (s *RedisSemantic) LookupVector(model string, vec []float32, threshold float64) ([]byte, bool) {
	if len(vec) == 0 {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	items := s.itemsKey(model)
	all, err := s.client.HGetAll(ctx, items).Result()
	if err != nil || len(all) == 0 {
		return nil, false
	}
	now := time.Now().Unix()
	bestScore := 0.0
	bestField := ""
	var bestValue []byte
	var expired []string
	for field, raw := range all {
		var e redisSemEntry
		if json.Unmarshal([]byte(raw), &e) != nil {
			continue
		}
		if e.Exp > 0 && now > e.Exp {
			expired = append(expired, field)
			continue
		}
		if len(e.Vec) != len(vec) {
			continue
		}
		score := Cosine(vec, e.Vec)
		if score >= threshold && (bestField == "" || score > bestScore) {
			bestScore = score
			bestField = field
			bestValue = e.Value
		}
	}
	if len(expired) > 0 {
		s.client.HDel(ctx, items, expired...)
	}
	if bestField == "" {
		return nil, false
	}
	return append([]byte(nil), bestValue...), true
}

var _ SemanticCache = (*RedisSemantic)(nil)
var _ VectorCache = (*RedisSemantic)(nil)
