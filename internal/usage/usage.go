// Package usage stores spend and request counts per gateway key, per day.
package usage

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

type Record struct {
	RequestID        string    `json:"request_id,omitempty"`
	Key              string    `json:"key"`
	Route            string    `json:"route"`
	Model            string    `json:"model"`
	Provider         string    `json:"provider"`
	Cache            string    `json:"cache"`
	PromptTokens     int       `json:"prompt_tokens"`
	CompletionTokens int       `json:"completion_tokens"`
	CostUSD          float64   `json:"cost_usd"`
	Status           int       `json:"status"`
	LatencyMS        int64     `json:"latency_ms"`
	At               time.Time `json:"at"`
}

type DayStat struct {
	Day              string             `json:"day"`
	Requests         int                `json:"requests"`
	CacheHits        int                `json:"cache_hits"`
	Errors           int                `json:"errors"`
	PromptTokens     int                `json:"prompt_tokens"`
	CompletionTokens int                `json:"completion_tokens"`
	CostUSD          float64            `json:"cost_usd"`
	CostByModel      map[string]float64 `json:"cost_by_model"`
}

type Summary struct {
	Key              string    `json:"key"`
	Team             string    `json:"team,omitempty"`
	BudgetUSD        float64   `json:"budget_usd"`
	MonthlyBudgetUSD float64   `json:"monthly_budget_usd"`
	SpentToday       float64   `json:"spent_today"`
	SpentMonth       float64   `json:"spent_month"`
	TotalCost        float64   `json:"total_cost_usd"`
	Requests         int       `json:"total_requests"`
	Days             []DayStat `json:"days"`
	Recent           []Record  `json:"recent,omitempty"`
}

type Store interface {
	Add(ctx context.Context, rec Record) error
	SpentOn(ctx context.Context, key string, day time.Time) (float64, error)
	SpentMonth(ctx context.Context, key string, month time.Time) (float64, error)
	Summary(ctx context.Context, key string, days int) (Summary, error)
	Logs(ctx context.Context, key string, limit int) ([]Record, error)
}

func DayKey(t time.Time) string   { return t.UTC().Format("2006-01-02") }
func MonthKey(t time.Time) string { return t.UTC().Format("2006-01") }

func mergeRecord(stat *DayStat, rec Record) {
	if stat.CostByModel == nil {
		stat.CostByModel = map[string]float64{}
	}
	stat.Requests++
	stat.PromptTokens += rec.PromptTokens
	stat.CompletionTokens += rec.CompletionTokens
	stat.CostUSD += rec.CostUSD
	stat.CostByModel[rec.Model] += rec.CostUSD
	if rec.Cache == "hit" || rec.Cache == "semantic" {
		stat.CacheHits++
	}
	if rec.Status >= 400 {
		stat.Errors++
	}
}

func sortDays(days []DayStat) {
	sort.Slice(days, func(i, j int) bool { return days[i].Day < days[j].Day })
}

func emptyDay(day string) DayStat {
	return DayStat{Day: day, CostByModel: map[string]float64{}}
}

// Memory keeps usage in process memory. It is the fallback when Redis is off.
type Memory struct {
	mu     sync.Mutex
	days   map[string]map[string]*DayStat // key -> day -> stat
	recent map[string][]Record
}

func NewMemory() *Memory {
	return &Memory{days: map[string]map[string]*DayStat{}, recent: map[string][]Record{}}
}

func (m *Memory) Add(_ context.Context, rec Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rec.At.IsZero() {
		rec.At = time.Now()
	}
	day := DayKey(rec.At)
	if m.days[rec.Key] == nil {
		m.days[rec.Key] = map[string]*DayStat{}
	}
	st, ok := m.days[rec.Key][day]
	if !ok {
		d := emptyDay(day)
		st = &d
		m.days[rec.Key][day] = st
	}
	mergeRecord(st, rec)

	log := append(m.recent[rec.Key], rec)
	if len(log) > 100 {
		log = log[len(log)-100:]
	}
	m.recent[rec.Key] = log
	return nil
}

func (m *Memory) SpentOn(_ context.Context, key string, day time.Time) (float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if st, ok := m.days[key][DayKey(day)]; ok {
		return st.CostUSD, nil
	}
	return 0, nil
}

// SpentMonth returns the total cost of a key in a UTC month.
func (m *Memory) SpentMonth(_ context.Context, key string, month time.Time) (float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.spentMonthLocked(key, MonthKey(month)), nil
}

func (m *Memory) spentMonthLocked(key, month string) float64 {
	total := 0.0
	for day, st := range m.days[key] {
		if strings.HasPrefix(day, month) {
			total += st.CostUSD
		}
	}
	return total
}

// clampLimit keeps a log limit between 1 and 100, default 50.
func clampLimit(limit int) int {
	if limit <= 0 {
		return 50
	}
	if limit > 100 {
		return 100
	}
	return limit
}

// Logs returns the newest records first, up to limit.
func (m *Memory) Logs(_ context.Context, key string, limit int) ([]Record, error) {
	limit = clampLimit(limit)
	m.mu.Lock()
	defer m.mu.Unlock()
	src := m.recent[key]
	out := make([]Record, 0, limit)
	for i := len(src) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, src[i])
	}
	return out, nil
}

func (m *Memory) Summary(_ context.Context, key string, days int) (Summary, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if days <= 0 {
		days = 7
	}
	out := Summary{Key: key, Recent: append([]Record(nil), m.recent[key]...)}
	start := time.Now().UTC().AddDate(0, 0, -(days - 1))
	for day, st := range m.days[key] {
		if day < DayKey(start) {
			continue
		}
		cp := *st
		cp.CostByModel = map[string]float64{}
		for k, v := range st.CostByModel {
			cp.CostByModel[k] = v
		}
		out.Days = append(out.Days, cp)
		out.TotalCost += st.CostUSD
		out.Requests += st.Requests
	}
	sortDays(out.Days)
	now := time.Now()
	out.SpentToday = out.totalFor(DayKey(now))
	out.SpentMonth = m.spentMonthLocked(key, MonthKey(now))
	return out, nil
}

func (s Summary) totalFor(day string) float64 {
	for _, d := range s.Days {
		if d.Day == day {
			return d.CostUSD
		}
	}
	return 0
}

var _ = fmt.Sprintf
