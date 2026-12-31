package cache

import (
	"math"
	"strings"
	"sync"
	"time"
)

// SemanticCache finds likely repeats by text similarity. It is implemented
// in memory and in Redis.
type SemanticCache interface {
	Lookup(model, prompt string, threshold float64) ([]byte, bool)
	Store(key, model, prompt string, value []byte, ttl time.Duration)
}

// VectorCache is a semantic cache that compares embedding vectors with cosine
// similarity. It is used when cache.semantic_model is set.
type VectorCache interface {
	LookupVector(model string, vec []float32, threshold float64) ([]byte, bool)
	StoreVector(key, model string, vec []float32, value []byte, ttl time.Duration)
}

// Semantic is a small in-process cache that finds likely repeats by text
// similarity. It compares character trigrams of the normalized prompt, so a
// small rewording can hit. It does not call an embedding model.
type Semantic struct {
	mu    sync.Mutex
	max   int
	items []semanticEntry
}

type semanticEntry struct {
	key     string
	model   string
	grams   map[string]struct{}
	vec     []float32
	value   []byte
	expires time.Time
}

func NewSemantic(max int) *Semantic {
	if max <= 0 {
		max = 500
	}
	return &Semantic{max: max}
}

// normalize keeps lower-case letters, digits and single spaces.
func normalize(s string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			space = false
			continue
		}
		if !space {
			b.WriteByte(' ')
			space = true
		}
	}
	return strings.TrimSpace(b.String())
}

func trigrams(s string) map[string]struct{} {
	s = normalize(s)
	out := map[string]struct{}{}
	runes := []rune(s)
	if len(runes) == 0 {
		return out
	}
	if len(runes) < 3 {
		out[string(runes)] = struct{}{}
		return out
	}
	for i := 0; i+3 <= len(runes); i++ {
		out[string(runes[i:i+3])] = struct{}{}
	}
	return out
}

// jaccard returns the Jaccard similarity of two gram sets.
func jaccard(a, b map[string]struct{}) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	inter := 0
	for g := range a {
		if _, ok := b[g]; ok {
			inter++
		}
	}
	return float64(inter) / float64(len(a)+len(b)-inter)
}

// Similarity returns the Jaccard similarity of two prompts in [0, 1].
func Similarity(a, b string) float64 {
	return jaccard(trigrams(a), trigrams(b))
}

// Cosine returns the cosine similarity of two vectors in [-1, 1].
func Cosine(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

// Lookup returns a cached response for the same model when the prompt
// similarity is at least threshold.
func (s *Semantic) Lookup(model, prompt string, threshold float64) ([]byte, bool) {
	if s == nil {
		return nil, false
	}
	grams := trigrams(prompt)
	if len(grams) == 0 {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	best := -1
	bestScore := 0.0
	kept := s.items[:0]
	for _, e := range s.items {
		if !e.expires.IsZero() && now.After(e.expires) {
			continue
		}
		kept = append(kept, e)
		if e.model != model {
			continue
		}
		if score := jaccard(grams, e.grams); score >= threshold && (best < 0 || score > bestScore) {
			bestScore = score
			best = len(kept) - 1
		}
	}
	s.items = kept
	if best < 0 {
		return nil, false
	}
	hit := s.items[best]
	// Move the hit to the front for LRU eviction.
	copy(s.items[1:best+1], s.items[0:best])
	s.items[0] = hit
	return append([]byte(nil), hit.value...), true
}

// Store adds or replaces an entry for key. Older entries are dropped when the
// cache is full.
func (s *Semantic) Store(key, model, prompt string, value []byte, ttl time.Duration) {
	if s == nil {
		return
	}
	grams := trigrams(prompt)
	if len(grams) == 0 {
		return
	}
	var exp time.Time
	if ttl > 0 {
		exp = time.Now().Add(ttl)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := semanticEntry{
		key: key, model: model, grams: grams,
		value: append([]byte(nil), value...), expires: exp,
	}
	for i, e := range s.items {
		if e.key == key {
			s.items = append(s.items[:i], s.items[i+1:]...)
			break
		}
	}
	s.items = append([]semanticEntry{entry}, s.items...)
	if len(s.items) > s.max {
		s.items = s.items[:s.max]
	}
}

// LookupVector returns a cached response for the same model when the cosine
// similarity of the vectors is at least threshold.
func (s *Semantic) LookupVector(model string, vec []float32, threshold float64) ([]byte, bool) {
	if s == nil || len(vec) == 0 {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	best := -1
	bestScore := 0.0
	kept := s.items[:0]
	for _, e := range s.items {
		if !e.expires.IsZero() && now.After(e.expires) {
			continue
		}
		kept = append(kept, e)
		if e.model != model || len(e.vec) != len(vec) {
			continue
		}
		if score := Cosine(vec, e.vec); score >= threshold && (best < 0 || score > bestScore) {
			bestScore = score
			best = len(kept) - 1
		}
	}
	s.items = kept
	if best < 0 {
		return nil, false
	}
	hit := s.items[best]
	copy(s.items[1:best+1], s.items[0:best])
	s.items[0] = hit
	return append([]byte(nil), hit.value...), true
}

// StoreVector adds or replaces an entry with its embedding vector.
func (s *Semantic) StoreVector(key, model string, vec []float32, value []byte, ttl time.Duration) {
	if s == nil || len(vec) == 0 {
		return
	}
	var exp time.Time
	if ttl > 0 {
		exp = time.Now().Add(ttl)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := semanticEntry{
		key: key, model: model, vec: append([]float32(nil), vec...),
		value: append([]byte(nil), value...), expires: exp,
	}
	for i, e := range s.items {
		if e.key == key {
			s.items = append(s.items[:i], s.items[i+1:]...)
			break
		}
	}
	s.items = append([]semanticEntry{entry}, s.items...)
	if len(s.items) > s.max {
		s.items = s.items[:s.max]
	}
}

var _ SemanticCache = (*Semantic)(nil)
var _ VectorCache = (*Semantic)(nil)

func (s *Semantic) Len() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.items)
}
