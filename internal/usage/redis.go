package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// Redis keeps per-key daily counters in hashes and a capped request log.
type Redis struct {
	client *redis.Client
	prefix string
}

func NewRedis(client *redis.Client, prefix string) *Redis {
	return &Redis{client: client, prefix: prefix + "usage:"}
}

func (r *Redis) dayKey(key, day string) string {
	return fmt.Sprintf("%s%s:%s", r.prefix, key, day)
}

func (r *Redis) logKey(key string) string { return r.prefix + "log:" + key }

func (r *Redis) Add(ctx context.Context, rec Record) error {
	if rec.At.IsZero() {
		rec.At = time.Now()
	}
	day := DayKey(rec.At)
	hash := r.dayKey(rec.Key, day)
	cost := fmt.Sprintf("%.10f", rec.CostUSD)

	pipe := r.client.TxPipeline()
	pipe.HIncrBy(ctx, hash, "requests", 1)
	pipe.HIncrBy(ctx, hash, "prompt_tokens", int64(rec.PromptTokens))
	pipe.HIncrBy(ctx, hash, "completion_tokens", int64(rec.CompletionTokens))
	pipe.HIncrByFloat(ctx, hash, "cost", rec.CostUSD)
	pipe.HIncrByFloat(ctx, hash, "cost:"+rec.Model, rec.CostUSD)
	pipe.HIncrBy(ctx, hash, "req:"+rec.Model, 1)
	if rec.Cache == "hit" || rec.Cache == "semantic" {
		pipe.HIncrBy(ctx, hash, "cache_hits", 1)
	}
	if rec.Status >= 400 {
		pipe.HIncrBy(ctx, hash, "errors", 1)
	}
	pipe.Expire(ctx, hash, 200*24*time.Hour)

	if b, err := json.Marshal(rec); err == nil {
		logKey := r.logKey(rec.Key)
		pipe.LPush(ctx, logKey, b)
		pipe.LTrim(ctx, logKey, 0, 99)
		pipe.Expire(ctx, logKey, 200*24*time.Hour)
	}
	_, err := pipe.Exec(ctx)
	_ = cost
	return err
}

func atoi(s string) int {
	v, _ := strconv.Atoi(s)
	return v
}

func atof(s string) float64 {
	v, _ := strconv.ParseFloat(s, 64)
	return v
}

// Logs returns the newest stored records for a key.
func (r *Redis) Logs(ctx context.Context, key string, limit int) ([]Record, error) {
	limit = clampLimit(limit)
	raw, err := r.client.LRange(ctx, r.logKey(key), 0, int64(limit-1)).Result()
	if err != nil && err != redis.Nil {
		return nil, err
	}
	out := make([]Record, 0, len(raw))
	for _, item := range raw {
		var rec Record
		if json.Unmarshal([]byte(item), &rec) == nil {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (r *Redis) SpentOn(ctx context.Context, key string, day time.Time) (float64, error) {
	v, err := r.client.HGet(ctx, r.dayKey(key, DayKey(day)), "cost").Float64()
	if err == redis.Nil {
		return 0, nil
	}
	return v, err
}

// SpentMonth returns the total cost of a key in a UTC month. It sums the
// daily usage hashes for every day of the month, so usage recorded before
// monthly totals existed is included too.
func (r *Redis) SpentMonth(ctx context.Context, key string, month time.Time) (float64, error) {
	month = month.UTC()
	year, mon, _ := month.Date()
	start := time.Date(year, mon, 1, 0, 0, 0, 0, time.UTC)
	pipe := r.client.Pipeline()
	cmds := make([]*redis.StringCmd, 0, 31)
	for day := start; day.Month() == mon; day = day.AddDate(0, 0, 1) {
		cmds = append(cmds, pipe.HGet(ctx, r.dayKey(key, DayKey(day)), "cost"))
	}
	if _, err := pipe.Exec(ctx); err != nil && err != redis.Nil {
		return 0, err
	}
	total := 0.0
	for _, cmd := range cmds {
		v, err := cmd.Float64()
		if err == redis.Nil {
			continue
		}
		if err != nil {
			return 0, err
		}
		total += v
	}
	return total, nil
}

func (r *Redis) Summary(ctx context.Context, key string, days int) (Summary, error) {
	if days <= 0 {
		days = 7
	}
	out := Summary{Key: key}
	start := time.Now().UTC().AddDate(0, 0, -(days - 1))
	for i := 0; i < days; i++ {
		day := DayKey(start.AddDate(0, 0, i))
		vals, err := r.client.HGetAll(ctx, r.dayKey(key, day)).Result()
		if err != nil && err != redis.Nil {
			return out, err
		}
		if len(vals) == 0 {
			continue
		}
		st := emptyDay(day)
		st.Requests = atoi(vals["requests"])
		st.CacheHits = atoi(vals["cache_hits"])
		st.Errors = atoi(vals["errors"])
		st.PromptTokens = atoi(vals["prompt_tokens"])
		st.CompletionTokens = atoi(vals["completion_tokens"])
		st.CostUSD = atof(vals["cost"])
		for field, v := range vals {
			if len(field) > 5 && field[:5] == "cost:" {
				st.CostByModel[field[5:]] = atof(v)
			}
		}
		out.Days = append(out.Days, st)
		out.TotalCost += st.CostUSD
		out.Requests += st.Requests
	}
	sortDays(out.Days)
	now := time.Now()
	out.SpentToday = out.totalFor(DayKey(now))
	if month, err := r.SpentMonth(ctx, key, now); err == nil {
		out.SpentMonth = month
	}

	raw, err := r.client.LRange(ctx, r.logKey(key), 0, 19).Result()
	if err != nil && err != redis.Nil {
		return out, err
	}
	for _, item := range raw {
		var rec Record
		if json.Unmarshal([]byte(item), &rec) == nil {
			out.Recent = append(out.Recent, rec)
		}
	}
	return out, nil
}
