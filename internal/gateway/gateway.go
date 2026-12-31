// Package gateway runs the request pipeline: authenticate, check budget and
// limits, guardrails, cache, route, call a provider, guard the output, then
// record tokens and cost.
package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/revanth0109/llm-gateway/internal/cache"
	"github.com/revanth0109/llm-gateway/internal/config"
	"github.com/revanth0109/llm-gateway/internal/cost"
	"github.com/revanth0109/llm-gateway/internal/guardrails"
	"github.com/revanth0109/llm-gateway/internal/keystore"
	"github.com/revanth0109/llm-gateway/internal/llm"
	"github.com/revanth0109/llm-gateway/internal/mcp"
	"github.com/revanth0109/llm-gateway/internal/plugin"
	"github.com/revanth0109/llm-gateway/internal/provider"
	"github.com/revanth0109/llm-gateway/internal/ratelimit"
	"github.com/revanth0109/llm-gateway/internal/router"
	"github.com/revanth0109/llm-gateway/internal/telemetry"
	"github.com/revanth0109/llm-gateway/internal/usage"
)

type Deps struct {
	Config    *config.Config
	Router    *router.Router
	Providers map[string]provider.Provider
	Cache     cache.Cache
	Semantic  cache.SemanticCache
	Keys      keystore.Store
	Plugins   *plugin.Runner
	MCP       *mcp.Manager
	Guard     *guardrails.Engine
	Usage     usage.Store
	Limiter   ratelimit.Limiter
	Telemetry *telemetry.Telemetry
	Log       *slog.Logger
}

type configKey struct {
	hash string
	cfg  config.KeyConfig
}

type Gateway struct {
	cfg       *config.Config
	keys      []configKey
	keysStore keystore.Store
	router    *router.Router
	providers map[string]provider.Provider
	cache     cache.Cache
	semantic  cache.SemanticCache
	plugins   *plugin.Runner
	mcp       *mcp.Manager
	guard     *guardrails.Engine
	costs     *cost.Calculator
	usage     usage.Store
	tel       *telemetry.Telemetry
	limiter   ratelimit.Limiter
	log       *slog.Logger
	now       func() time.Time

	// reserveMu guards reserved, the worst-case USD cost of requests that
	// passed the budget check and have not finished yet. Keys are key names
	// and "team:<name>" for teams.
	reserveMu sync.Mutex
	reserved  map[string]float64
}

func New(d Deps) *Gateway {
	if d.Log == nil {
		d.Log = slog.Default()
	}
	if d.Limiter == nil {
		d.Limiter = ratelimit.New()
	}
	if d.Keys == nil {
		d.Keys = keystore.NewMemory()
	}
	if d.Semantic == nil && d.Config.Cache.SemanticEnabled && d.Cache != nil {
		d.Semantic = cache.NewSemantic(d.Config.Cache.SemanticMaxEntries)
	}
	g := &Gateway{
		cfg:       d.Config,
		keys:      make([]configKey, 0, len(d.Config.Keys)),
		keysStore: d.Keys,
		router:    d.Router,
		providers: d.Providers,
		cache:     d.Cache,
		semantic:  d.Semantic,
		plugins:   d.Plugins,
		mcp:       d.MCP,
		guard:     d.Guard,
		costs:     cost.New(d.Config.Models),
		usage:     d.Usage,
		tel:       d.Telemetry,
		limiter:   d.Limiter,
		log:       d.Log,
		now:       time.Now,
		reserved:  map[string]float64{},
	}
	for _, k := range d.Config.Keys {
		g.keys = append(g.keys, configKey{hash: keystore.HashValue(k.Value), cfg: k})
	}
	return g
}

type principalKey struct{}

type requestIDKey struct{}

// WithRequestID stores the HTTP request id in the context so usage records and
// request logs can show it.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

// RequestIDFrom returns the request id stored in the context, or "".
func RequestIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// Principal is the authenticated gateway key of a request.
type Principal struct {
	Name                 string
	Team                 string
	BudgetUSD            float64
	MonthlyBudgetUSD     float64
	TeamBudgetUSD        float64
	TeamMonthlyBudgetUSD float64
	RateLimitRPM         int
	AllowedRoutes        []string
}

func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}

// Authenticate resolves a bearer token to a principal. Keys come from the
// config file and from the key store. An empty key set turns authentication
// off for local use.
func (g *Gateway) Authenticate(ctx context.Context, token string) (Principal, bool) {
	token = strings.TrimSpace(token)
	token = strings.TrimPrefix(token, "Bearer ")
	if token != "" {
		if k, ok := g.configKey(keystore.HashValue(token)); ok {
			return g.principal(ctx, k.cfg.Name, k.cfg.Team, k.cfg.BudgetUSD, k.cfg.MonthlyBudgetUSD, k.cfg.RateLimitRPM, k.cfg.AllowedRoutes), true
		}
		if g.keysStore != nil {
			if k, ok, err := g.keysStore.GetKey(ctx, token); err == nil && ok && !k.Disabled && !k.Expired(g.now()) {
				return g.principal(ctx, k.Name, k.Team, k.BudgetUSD, k.MonthlyBudgetUSD, k.RateLimitRPM, k.AllowedRoutes), true
			}
		}
	}
	if !g.AuthEnabled(ctx) {
		return Principal{Name: "anonymous"}, true
	}
	return Principal{}, false
}

// configKey finds a configured key by its hash. It checks every entry without
// an early exit so the compare time does not depend on which key matched.
func (g *Gateway) configKey(hash string) (configKey, bool) {
	var found configKey
	ok := false
	for _, k := range g.keys {
		if keystore.EqualHash(k.hash, hash) {
			found, ok = k, true
		}
	}
	return found, ok
}

func (g *Gateway) principal(ctx context.Context, name, team string, budget, monthly float64, rpm int, routes []string) Principal {
	p := Principal{Name: name, Team: team, BudgetUSD: budget, MonthlyBudgetUSD: monthly, RateLimitRPM: rpm, AllowedRoutes: routes}
	if team != "" && g.keysStore != nil {
		if t, ok, err := g.keysStore.GetTeam(ctx, team); err == nil && ok {
			p.TeamBudgetUSD = t.BudgetUSD
			p.TeamMonthlyBudgetUSD = t.MonthlyBudgetUSD
			if p.RateLimitRPM == 0 {
				p.RateLimitRPM = t.RateLimitRPM
			}
		}
	}
	return p
}

// KeyStore returns the store for virtual keys and teams.
func (g *Gateway) KeyStore() keystore.Store { return g.keysStore }

// AuthEnabled reports whether the gateway requires a key.
func (g *Gateway) AuthEnabled(ctx context.Context) bool {
	if len(g.keys) > 0 {
		return true
	}
	if g.keysStore == nil {
		return false
	}
	keys, err := g.keysStore.ListKeys(ctx)
	return err == nil && len(keys) > 0
}

type ModelInfo struct {
	ID          string `json:"id"`
	Object      string `json:"object"`
	OwnedBy     string `json:"owned_by"`
	Description string `json:"description,omitempty"`
}

func (g *Gateway) Models() []ModelInfo {
	out := []ModelInfo{}
	for _, rt := range g.router.Routes() {
		out = append(out, ModelInfo{ID: rt.Name, Object: "model", OwnedBy: "gateway", Description: rt.Description})
	}
	return out
}

// Logs returns the newest request records for a key.
func (g *Gateway) Logs(ctx context.Context, key string, limit int) ([]usage.Record, error) {
	return g.usage.Logs(ctx, key, limit)
}

// Summary returns usage for a key.
func (g *Gateway) Summary(ctx context.Context, key string, days int) (usage.Summary, error) {
	s, err := g.usage.Summary(ctx, key, days)
	if err != nil {
		return s, err
	}
	for _, k := range g.cfg.Keys {
		if k.Name == key {
			s.BudgetUSD = k.BudgetUSD
			s.MonthlyBudgetUSD = k.MonthlyBudgetUSD
		}
	}
	if g.keysStore != nil {
		if keys, err := g.keysStore.ListKeys(ctx); err == nil {
			for _, k := range keys {
				if k.Name == key {
					s.BudgetUSD = k.BudgetUSD
					s.MonthlyBudgetUSD = k.MonthlyBudgetUSD
				}
			}
		}
	}
	return s, nil
}

func (g *Gateway) Health(ctx context.Context) (string, bool) {
	if err := g.cache.Ping(ctx); err != nil {
		return "cache unavailable: " + err.Error(), false
	}
	return "ok", true
}

func (g *Gateway) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (g *Gateway) writeError(w http.ResponseWriter, status int, code, kind, msg string) {
	g.writeJSON(w, status, llm.ErrorResponse{Error: llm.APIError{Message: msg, Type: kind, Code: code}})
}

// ChatCompletions handles POST /v1/chat/completions.
func (g *Gateway) ChatCompletions(w http.ResponseWriter, r *http.Request) {
	started := g.now()
	ctx := r.Context()
	principal, ok := PrincipalFrom(ctx)
	if !ok {
		principal, ok = g.Authenticate(ctx, r.Header.Get("Authorization"))
	}
	if !ok {
		g.writeError(w, http.StatusUnauthorized, "unauthenticated", "authentication_error", "missing or invalid gateway key")
		g.requests(ctx, "unknown", "unknown", "unknown", "401")
		return
	}

	ctx, span := g.tel.Tracer.Start(ctx, "gen_ai.chat",
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(
			telemetry.AttrOperation("chat"),
			attribute.String("gateway.key", principal.Name),
			attribute.String("http.request.method", r.Method),
			attribute.String("url.path", r.URL.Path),
		))
	defer span.End()

	routeName := "unknown"
	finish := func(status int, cacheState string, rec *usage.Record) {
		elapsed := g.now().Sub(started)
		attrs := []attribute.KeyValue{
			attribute.String("gateway.route", routeName),
			attribute.String("gateway.key", principal.Name),
			attribute.String("gateway.cache", cacheState),
			attribute.String("http.response.status_code", fmt.Sprint(status)),
		}
		g.tel.Requests.Add(ctx, 1, metricOpts(attrs))
		g.tel.Latency.Record(ctx, elapsed.Seconds(), metricOpts(attrs))
		if rec != nil {
			rec.Status = status
			rec.LatencyMS = elapsed.Milliseconds()
			rec.At = g.now()
			rec.RequestID = RequestIDFrom(ctx)
			rec.Key = principal.Name
			rec.Route = routeName
			recordCtx := context.WithoutCancel(ctx)
			if err := g.usage.Add(recordCtx, *rec); err != nil {
				g.log.Warn("record usage", "err", err)
			}
			if principal.Team != "" {
				teamRec := *rec
				teamRec.Key = "team:" + principal.Team
				teamRec.RequestID = ""
				_ = g.usage.Add(recordCtx, teamRec)
			}
			if g.plugins != nil {
				_, _ = g.plugins.Run(recordCtx, plugin.Event{
					Event: "response", RequestID: rec.RequestID, Key: principal.Name, Route: routeName,
					Model: rec.Model, Status: status, PromptTokens: rec.PromptTokens,
					CompletionTokens: rec.CompletionTokens, CostUSD: rec.CostUSD,
				})
			}
			g.tel.Tokens.Add(ctx, int64(rec.PromptTokens), metricOpts([]attribute.KeyValue{
				attribute.String("gen_ai.token.type", "input"),
			}))
			g.tel.Tokens.Add(ctx, int64(rec.CompletionTokens), metricOpts([]attribute.KeyValue{
				attribute.String("gen_ai.token.type", "output"),
			}))
			g.tel.Cost.Add(ctx, rec.CostUSD, metricOpts([]attribute.KeyValue{
				attribute.String("gateway.route", routeName),
				attribute.String("gen_ai.request.model", rec.Model),
			}))
		}
	}

	if !g.limiter.Allow(ctx, principal.Name, principal.RateLimitRPM) {
		span.SetStatus(codes.Error, "rate limited")
		w.Header().Set("Retry-After", "60")
		g.writeError(w, http.StatusTooManyRequests, "rate_limit_exceeded", "rate_limit_error", "too many requests for this gateway key")
		finish(http.StatusTooManyRequests, "bypass", nil)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, g.cfg.Server.MaxBodyBytes+1))
	if err != nil {
		g.writeError(w, http.StatusBadRequest, "invalid_body", "invalid_request_error", "cannot read request body")
		finish(http.StatusBadRequest, "bypass", nil)
		return
	}
	if int64(len(body)) > g.cfg.Server.MaxBodyBytes {
		g.writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "invalid_request_error", "request body is too large")
		finish(http.StatusRequestEntityTooLarge, "bypass", nil)
		return
	}

	var req llm.ChatRequest
	if err := json.Unmarshal(body, &req); err != nil {
		g.writeError(w, http.StatusBadRequest, "invalid_json", "invalid_request_error", "request body is not valid JSON: "+err.Error())
		finish(http.StatusBadRequest, "bypass", nil)
		return
	}
	if len(req.Messages) == 0 {
		g.writeError(w, http.StatusBadRequest, "no_messages", "invalid_request_error", "messages must contain at least one message")
		finish(http.StatusBadRequest, "bypass", nil)
		return
	}

	blocked, findings := g.checkInput(&req)
	g.recordFindings(ctx, "input", findings)
	if blocked != "" {
		span.SetStatus(codes.Error, "guardrail blocked input")
		g.writeError(w, http.StatusBadRequest, "guardrail_violation", "invalid_request_error", blocked)
		finish(http.StatusBadRequest, "bypass", nil)
		return
	}
	promptText := req.PromptText()
	if g.plugins != nil {
		if blocked, msg := g.plugins.Run(ctx, plugin.Event{
			Event: "request", RequestID: RequestIDFrom(ctx), Key: principal.Name, Model: req.Model, Prompt: promptText,
		}); blocked {
			g.writeError(w, http.StatusForbidden, "plugin_blocked", "policy_error", msg)
			finish(http.StatusForbidden, "bypass", nil)
			return
		}
	}
	var mcpAllowed map[string]bool
	if g.mcp != nil && !req.Stream {
		req.Tools, mcpAllowed = mergeMCPTools(req.Tools, g.mcp.Tools(ctx))
	}
	promptTokens := cost.EstimateTokens(promptText)
	span.SetAttributes(attribute.Int("gen_ai.usage.input_tokens", promptTokens))

	route, targets, err := g.router.Resolve(req.Model, promptTokens, promptText)
	if err != nil {
		g.writeError(w, http.StatusBadRequest, "unknown_model", "invalid_request_error", err.Error())
		finish(http.StatusBadRequest, "bypass", nil)
		return
	}
	routeName = route.Name
	span.SetAttributes(attribute.String("gateway.route", route.Name))

	if !allowed(principal, route) {
		g.writeError(w, http.StatusForbidden, "route_not_allowed", "permission_error",
			fmt.Sprintf("this key may not use route %q", route.Name))
		finish(http.StatusForbidden, "bypass", nil)
		return
	}

	// Budget check before any paid work. With a daily budget, max_tokens is
	// capped so the worst-case cost of this request fits the budget, and the
	// amount is reserved until the request ends.
	reservation, budgetMsg := g.planBudget(ctx, principal, targets, promptTokens, &req)
	if budgetMsg != "" {
		span.SetStatus(codes.Error, "budget exceeded")
		g.writeError(w, http.StatusPaymentRequired, "budget_exceeded", "insufficient_quota", budgetMsg)
		finish(http.StatusPaymentRequired, "bypass", nil)
		return
	}
	defer reservation.release()

	cacheable := g.cacheable(&req)
	cacheState := "bypass"
	var cacheKey string
	var semanticVec []float32
	if cacheable {
		cacheKey, err = cache.Key(struct {
			Version   int             `json:"v"`
			Model     string          `json:"model"`
			Messages  []llm.Message   `json:"messages"`
			Temp      *float64        `json:"temperature,omitempty"`
			TopP      *float64        `json:"top_p,omitempty"`
			MaxTokens *int            `json:"max_tokens,omitempty"`
			MaxComp   *int            `json:"max_completion_tokens,omitempty"`
			Stop      json.RawMessage `json:"stop,omitempty"`
			Tools     json.RawMessage `json:"tools,omitempty"`
			Seed      *int64          `json:"seed,omitempty"`
			N         *int            `json:"n,omitempty"`
			Format    json.RawMessage `json:"response_format,omitempty"`
		}{1, req.Model, req.Messages, req.Temperature, req.TopP, req.MaxTokens, req.MaxCompletionTokens,
			req.Stop, req.Tools, req.Seed, req.N, req.ResponseFormat})
		if err != nil {
			g.log.Warn("build cache key", "err", err)
			cacheable = false
		}
	}

	if cacheable {
		serveCached := func(kind string, raw []byte) bool {
			var cached llm.ChatResponse
			if json.Unmarshal(raw, &cached) != nil {
				return false
			}
			cacheState = kind
			g.tel.CacheHits.Add(ctx, 1, metricOpts([]attribute.KeyValue{attribute.String("gateway.cache.result", kind)}))
			attrs := []attribute.KeyValue{attribute.Bool("gateway.cache.hit", true)}
			if kind == "semantic" {
				attrs = append(attrs, attribute.Bool("gateway.cache.semantic", true))
			}
			span.SetAttributes(attrs...)
			g.setResponseHeaders(w, route.Name, "cache", cached.Model, kind, 0, 0)
			g.writeJSON(w, http.StatusOK, &cached)
			in, out := 0, 0
			if cached.Usage != nil {
				in, out = cached.Usage.PromptTokens, cached.Usage.CompletionTokens
			}
			rec := &usage.Record{Cache: kind, Model: cached.Model, Provider: "cache", PromptTokens: in, CompletionTokens: out}
			finish(http.StatusOK, kind, rec)
			return true
		}
		if raw, hit, err := g.cache.Get(ctx, cacheKey); err == nil && hit && serveCached("hit", raw) {
			return
		}
		g.tel.CacheHits.Add(ctx, 1, metricOpts([]attribute.KeyValue{attribute.String("gateway.cache.result", "miss")}))
		// Semantic cache: find a stored answer for a close prompt on the same model.
		// With cache.semantic_model set, compare embedding vectors and fall back
		// to text similarity when the embedding call fails. The vector is reused
		// when the answer is stored, so each request embeds its prompt once.
		if g.semantic != nil {
			useVector := false
			if g.cfg.Cache.SemanticModel != "" {
				if vec, ok := g.promptVector(ctx, promptText); ok {
					semanticVec = vec
					useVector = true
					if vc, ok := g.semantic.(cache.VectorCache); ok {
						if raw, hit := vc.LookupVector(req.Model, vec, g.cfg.Cache.SemanticThreshold); hit && serveCached("semantic", raw) {
							return
						}
					}
				}
			}
			if !useVector {
				if raw, hit := g.semantic.Lookup(req.Model, promptText, g.cfg.Cache.SemanticThreshold); hit && serveCached("semantic", raw) {
					return
				}
			}
		}
		cacheState = "miss"
	}

	attempts := g.cfg.Routing.MaxAttempts
	if attempts > len(targets) {
		attempts = len(targets)
	}
	extraIn, extraOut := 0, 0
	for round := 0; ; {
		var lastErr error
		used := 0
		nextRound := false
		for i := 0; i < attempts; i++ {
			target := targets[i]
			if i > 0 && g.cfg.Routing.RetryBackoff.Duration > 0 {
				select {
				case <-time.After(g.cfg.Routing.RetryBackoff.Duration):
				case <-ctx.Done():
				}
			}
			used++
			prov, ok := g.providers[target.Provider]
			if !ok {
				lastErr = &provider.Error{Provider: target.Provider, Message: "provider not configured"}
				continue
			}

			pctx, pspan := g.tel.Tracer.Start(ctx, "gen_ai.provider.request",
				trace.WithAttributes(
					telemetry.AttrProvider(target.Provider),
					telemetry.AttrModel(target.Model),
					attribute.String("gateway.target", target.Key),
					attribute.Int("gateway.attempt", i+1),
				))
			res, err := prov.Do(pctx, &req, target.Model)
			if err != nil {
				pspan.RecordError(err)
				pspan.SetStatus(codes.Error, err.Error())
				pspan.End()
				lastErr = err
				var pe *provider.Error
				if errors.As(err, &pe) && pe.Fatal() {
					break
				}
				g.log.Warn("provider failed, trying next", "provider", target.Provider, "model", target.Model, "err", err)
				continue
			}

			if res.Stream != nil {
				pspan.SetAttributes(telemetry.AttrUsage(promptTokens, 0)...)
				pspan.End()
				g.stream(w, ctx, &req, res, route.Name, target, promptTokens, finish, span)
				return
			}

			pspan.End()
			if calls := mcpCalls(res, mcpAllowed); len(calls) > 0 {
				if round >= g.mcp.MaxIterations() {
					g.writeError(w, http.StatusBadGateway, "mcp_tool_limit", "upstream_error",
						fmt.Sprintf("MCP tool loop reached the limit of %d rounds", g.mcp.MaxIterations()))
					finish(http.StatusBadGateway, cacheState, &usage.Record{
						Model: target.Key, Provider: target.Provider, PromptTokens: promptTokens + extraIn,
					})
					return
				}
				in, out := g.runMCPRound(ctx, &req, res, calls)
				extraIn += in
				extraOut += out
				nextRound = true
				break
			}
			if extraIn > 0 || extraOut > 0 {
				if res.Usage == nil {
					res.Usage = &llm.Usage{}
				}
				res.Usage.PromptTokens += extraIn
				res.Usage.CompletionTokens += extraOut
				res.Usage.TotalTokens = res.Usage.PromptTokens + res.Usage.CompletionTokens
			}
			g.complete(w, ctx, &req, res, route.Name, target, promptTokens, cacheable, cacheKey, cacheState, semanticVec, used, finish, span)
			return
		}
		if nextRound {
			round++
			continue
		}

		// Every attempt failed.
		span.RecordError(lastErr)
		span.SetStatus(codes.Error, "all providers failed")
		status := http.StatusBadGateway
		code := "upstream_error"
		msg := "all upstream providers failed"
		var pe *provider.Error
		if errors.As(lastErr, &pe) {
			if pe.Fatal() {
				status = pe.Status
				code = "upstream_rejected"
				msg = pe.Message
			} else if pe.Status > 0 {
				msg = fmt.Sprintf("all upstream providers failed (last: status %d)", pe.Status)
			}
		}
		if lastErr != nil && !errors.As(lastErr, &pe) {
			msg = "all upstream providers failed: " + lastErr.Error()
		}
		g.writeError(w, status, code, "upstream_error", msg)
		finish(status, cacheState, &usage.Record{Model: targets[0].Key, Provider: targets[0].Provider})
		return
	}
}

// mergeMCPTools adds the MCP tools that do not clash with client tools. It
// returns the new tools field and the names of the tools that were added.
func mergeMCPTools(existing json.RawMessage, tools []mcp.Tool) (json.RawMessage, map[string]bool) {
	var list []any
	if len(existing) > 0 && string(existing) != "null" {
		_ = json.Unmarshal(existing, &list)
	}
	taken := map[string]bool{}
	for _, item := range list {
		obj, _ := item.(map[string]any)
		fn, _ := obj["function"].(map[string]any)
		if name, _ := fn["name"].(string); name != "" {
			taken[name] = true
		}
	}
	added := map[string]bool{}
	for _, t := range tools {
		if taken[t.Name] {
			continue
		}
		taken[t.Name] = true
		added[t.Name] = true
		schema := t.InputSchema
		if len(schema) == 0 || string(schema) == "null" {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		list = append(list, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name": t.Name, "description": t.Description, "parameters": schema,
			},
		})
	}
	if len(added) == 0 {
		return existing, nil
	}
	b, _ := json.Marshal(list)
	return b, added
}

type mcpToolCall struct {
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// mcpCalls returns the tool calls of a response when every call is an added
// MCP tool. Client tool calls return nil, so that response goes to the client.
func mcpCalls(res *provider.Result, allowed map[string]bool) []mcpToolCall {
	if len(allowed) == 0 || res == nil || res.Response == nil || len(res.Response.Choices) == 0 {
		return nil
	}
	msg := res.Response.Choices[0].Message
	if msg == nil || len(msg.ToolCalls) == 0 {
		return nil
	}
	var calls []mcpToolCall
	if json.Unmarshal(msg.ToolCalls, &calls) != nil || len(calls) == 0 {
		return nil
	}
	for _, c := range calls {
		if !allowed[c.Function.Name] {
			return nil
		}
	}
	return calls
}

// runMCPRound runs the tool calls and adds the tool messages to the request.
func (g *Gateway) runMCPRound(ctx context.Context, req *llm.ChatRequest, res *provider.Result, calls []mcpToolCall) (int, int) {
	msg := res.Response.Choices[0].Message
	assistant := *msg
	if len(assistant.Content) == 0 {
		assistant.Content = json.RawMessage("null")
	}
	req.Messages = append(req.Messages, assistant)
	for _, c := range calls {
		out, err := g.mcp.Call(ctx, c.Function.Name, json.RawMessage(c.Function.Arguments))
		if err != nil {
			out = "tool error: " + err.Error()
		}
		content, _ := json.Marshal(out)
		req.Messages = append(req.Messages, llm.Message{Role: "tool", ToolCallID: c.ID, Name: c.Function.Name, Content: content})
	}
	in, out := 0, 0
	if res.Usage != nil {
		in, out = res.Usage.PromptTokens, res.Usage.CompletionTokens
	}
	return in, out
}

// budgetBlocked reports why a principal cannot spend more today or this month.
// Non-chat calls use it; chat calls use planBudget for the same limits.
func (g *Gateway) budgetBlocked(ctx context.Context, p Principal) (string, bool) {
	today := g.now()
	check := func(key, label string, limit float64, monthly bool) (string, bool) {
		if limit <= 0 {
			return "", false
		}
		var spent float64
		var err error
		if monthly {
			spent, err = g.usage.SpentMonth(ctx, key, today)
		} else {
			spent, err = g.usage.SpentOn(ctx, key, today)
		}
		if err != nil {
			g.log.Warn("read spend", "key", key, "monthly", monthly, "err", err)
			return "", false
		}
		if spent >= limit {
			when := "today"
			if monthly {
				when = "this month"
			}
			return fmt.Sprintf("%s of %.2f USD is used up (spent %.4f USD %s)", label, limit, spent, when), true
		}
		return "", false
	}
	if msg, over := check(p.Name, "daily budget", p.BudgetUSD, false); over {
		return msg, true
	}
	if msg, over := check(p.Name, "monthly budget", p.MonthlyBudgetUSD, true); over {
		return msg, true
	}
	if p.Team != "" {
		if msg, over := check("team:"+p.Team, "daily team budget", p.TeamBudgetUSD, false); over {
			return msg, true
		}
		if msg, over := check("team:"+p.Team, "monthly team budget", p.TeamMonthlyBudgetUSD, true); over {
			return msg, true
		}
	}
	return "", false
}

// budgetReservation is the worst-case cost of a request in flight. release
// frees the amount after usage is recorded, so spend and reservation never
// both count or both disappear.
type budgetReservation struct {
	g      *Gateway
	key    string
	team   string
	amount float64
	once   sync.Once
}

func (r *budgetReservation) release() {
	if r == nil || r.g == nil {
		return
	}
	r.once.Do(func() {
		g := r.g
		g.reserveMu.Lock()
		defer g.reserveMu.Unlock()
		g.releaseLocked(r.key, r.amount)
		if r.team != "" {
			g.releaseLocked("team:"+r.team, r.amount)
		}
	})
}

func (g *Gateway) releaseLocked(name string, amount float64) {
	left := g.reserved[name] - amount
	if left <= 1e-12 {
		delete(g.reserved, name)
		return
	}
	g.reserved[name] = left
}

// planBudget enforces the daily and monthly USD budgets before a paid chat
// call. It reads spend and in-flight reservations, caps max_tokens so the
// worst-case cost of the request fits in the remaining budget, and reserves
// that cost until the request ends. A nil reservation means no budget applies.
func (g *Gateway) planBudget(ctx context.Context, p Principal, targets []router.Target, promptTokens int, req *llm.ChatRequest) (*budgetReservation, string) {
	teamLimited := p.Team != "" && (p.TeamBudgetUSD > 0 || p.TeamMonthlyBudgetUSD > 0)
	if p.BudgetUSD <= 0 && p.MonthlyBudgetUSD <= 0 && !teamLimited {
		return nil, ""
	}
	// The prompt token estimate is rough, so use a safety margin of 2x + 16
	// tokens for the input cost of the request.
	inTokens := promptTokens*2 + 16
	inPrice, outPrice := 0.0, 0.0
	for _, t := range targets {
		if t.InputPrice > inPrice {
			inPrice = t.InputPrice
		}
		if t.OutputPrice > outPrice {
			outPrice = t.OutputPrice
		}
	}
	inputCost := float64(inTokens) / 1e6 * inPrice
	today := g.now()

	g.reserveMu.Lock()
	defer g.reserveMu.Unlock()
	type limitCheck struct {
		key     string
		label   string
		limit   float64
		monthly bool
	}
	checks := []limitCheck{
		{p.Name, "daily budget", p.BudgetUSD, false},
		{p.Name, "monthly budget", p.MonthlyBudgetUSD, true},
	}
	if p.Team != "" {
		checks = append(checks,
			limitCheck{"team:" + p.Team, "daily team budget", p.TeamBudgetUSD, false},
			limitCheck{"team:" + p.Team, "monthly team budget", p.TeamMonthlyBudgetUSD, true},
		)
	}
	remaining, limitName, limited := 0.0, "", false
	for _, c := range checks {
		if c.limit <= 0 {
			continue
		}
		var spent float64
		var err error
		if c.monthly {
			spent, err = g.usage.SpentMonth(ctx, c.key, today)
		} else {
			spent, err = g.usage.SpentOn(ctx, c.key, today)
		}
		if err != nil {
			g.log.Warn("read spend", "key", c.key, "monthly", c.monthly, "err", err)
		}
		when := "today"
		if c.monthly {
			when = "this month"
		}
		if spent >= c.limit {
			return nil, fmt.Sprintf("%s of %.2f USD is used up (spent %.4f USD %s)", c.label, c.limit, spent, when)
		}
		reserved := g.reserved[c.key]
		left := c.limit - spent - reserved
		if left <= 0 {
			return nil, fmt.Sprintf("%s of %.2f USD is in use by requests in progress (spent %.4f USD %s, %.4f USD reserved)", c.label, c.limit, spent, when, reserved)
		}
		if !limited || left < remaining {
			remaining, limitName, limited = left, c.label, true
		}
	}
	if !limited {
		return nil, ""
	}

	if inputCost >= remaining {
		return nil, fmt.Sprintf("request would exceed the %s: estimated input cost is %.6f USD, remaining budget is %.6f USD", limitName, inputCost, remaining)
	}
	desired := req.MaxOutputTokens()
	implicit := desired <= 0
	if implicit {
		desired = g.cfg.Budget.DefaultMaxOutputTokens
		if desired <= 0 {
			desired = 4096
		}
	}
	limit := desired
	if outPrice > 0 {
		affordable := int(math.Floor((remaining - inputCost) / outPrice * 1e6))
		if affordable < 1 {
			return nil, fmt.Sprintf("request would exceed the %s: %.6f USD is left, not enough for one output token", limitName, remaining)
		}
		if limit > affordable {
			limit = affordable
		}
	}
	setOutputLimit(req, limit, implicit)
	amount := inputCost + float64(limit)/1e6*outPrice
	g.reserved[p.Name] += amount
	r := &budgetReservation{g: g, key: p.Name, amount: amount}
	if p.Team != "" && teamLimited {
		r.team = p.Team
		g.reserved["team:"+p.Team] += amount
	}
	return r, ""
}

// setOutputLimit writes the capped output token limit on the request. An
// explicit client limit is only lowered; a missing limit becomes max_tokens.
func setOutputLimit(req *llm.ChatRequest, limit int, implicit bool) {
	if !implicit && req.MaxOutputTokens() <= limit {
		return
	}
	if req.MaxCompletionTokens != nil {
		req.MaxCompletionTokens = &limit
		return
	}
	req.MaxTokens = &limit
}

// checkInput applies guardrails to every message. Returned findings are for
// metrics; blocked is non-empty when the request must stop.
func (g *Gateway) checkInput(req *llm.ChatRequest) (string, []guardrails.Finding) {
	if g.guard == nil {
		return "", nil
	}
	var findings []guardrails.Finding
	blocked := ""
	for i := range req.Messages {
		m := &req.Messages[i]
		text := m.Text()
		if text == "" {
			continue
		}
		res := g.guard.InspectInput(text)
		findings = append(findings, res.Findings...)
		if res.Blocked {
			blocked = res.Reason
			break
		}
		if res.Text != text && m.IsPlainText() {
			m.Content, _ = json.Marshal(res.Text)
		}
	}
	return blocked, findings
}

func (g *Gateway) complete(w http.ResponseWriter, ctx context.Context, req *llm.ChatRequest,
	res *provider.Result, routeName string, target router.Target, promptTokens int,
	cacheable bool, cacheKey, cacheState string, semanticVec []float32, attempts int,
	finish func(int, string, *usage.Record), span trace.Span) {

	resp := res.Response
	if resp == nil {
		g.writeError(w, http.StatusBadGateway, "empty_response", "upstream_error", "provider returned an empty response")
		finish(http.StatusBadGateway, cacheState, nil)
		return
	}

	if g.guard != nil {
		text := resp.Text()
		out := g.guard.InspectOutput(text)
		g.recordFindings(ctx, "output", out.Findings)
		if out.Blocked {
			span.SetStatus(codes.Error, "guardrail blocked output")
			g.writeError(w, http.StatusBadGateway, "output_blocked", "guardrail_error", "the model response was blocked by an output policy")
			finish(http.StatusBadGateway, cacheState, &usage.Record{Model: target.Key, Provider: target.Provider,
				PromptTokens: promptTokens, CompletionTokens: cost.EstimateTokens(text)})
			return
		}
		if out.Text != text && text != "" {
			resp.SetText(out.Text)
		}
	}

	in, out := promptTokens, 0
	if res.Usage != nil {
		in, out = res.Usage.PromptTokens, res.Usage.CompletionTokens
	} else {
		out = cost.EstimateTokens(resp.Text())
	}
	if resp.Usage == nil {
		resp.Usage = &llm.Usage{PromptTokens: in, CompletionTokens: out, TotalTokens: in + out}
	} else {
		resp.Usage.TotalTokens = in + out
	}
	spend := g.costs.Cost(target.Key, in, out)

	span.SetAttributes(telemetry.AttrUsage(in, out)...)
	span.SetAttributes(attribute.Float64("gateway.cost.usd", spend))

	g.setResponseHeaders(w, routeName, target.Provider, target.Model, cacheState, spend, attempts)
	g.writeJSON(w, http.StatusOK, resp)

	if cacheable && cacheKey != "" {
		if raw, err := json.Marshal(resp); err == nil {
			if err := g.cache.Set(ctx, cacheKey, raw, g.cfg.Cache.TTL.Duration); err != nil {
				g.log.Warn("cache write", "err", err)
			}
			if g.semantic != nil {
				if len(semanticVec) > 0 {
					if vc, ok := g.semantic.(cache.VectorCache); ok {
						vc.StoreVector(cacheKey, req.Model, semanticVec, raw, g.cfg.Cache.TTL.Duration)
					}
				} else {
					g.semantic.Store(cacheKey, req.Model, req.PromptText(), raw, g.cfg.Cache.TTL.Duration)
				}
			}
		}
	}
	finish(http.StatusOK, cacheState, &usage.Record{
		Model: target.Key, Provider: target.Provider, Cache: cacheState,
		PromptTokens: in, CompletionTokens: out, CostUSD: spend,
	})
}

func (g *Gateway) stream(w http.ResponseWriter, ctx context.Context, req *llm.ChatRequest,
	res *provider.Result, routeName string, target router.Target, promptTokens int,
	finish func(int, string, *usage.Record), span trace.Span) {

	defer res.Stream.Close()
	// Cost is only known after the stream ends, so the header is left out and
	// the amount is recorded in usage and logs instead.
	g.setResponseHeaders(w, routeName, target.Provider, target.Model, "bypass", -1, 1)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	scanner := bufio.NewScanner(res.Stream)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	var usageOut *llm.Usage
	var text strings.Builder
	clientGone := false
	outputBlocked := false

	for scanner.Scan() {
		line := scanner.Bytes()
		if data, ok := bytes.CutPrefix(line, []byte("data: ")); ok && !bytes.Equal(data, []byte("[DONE]")) {
			var chunk struct {
				Usage   *llm.Usage   `json:"usage"`
				Choices []llm.Choice `json:"choices"`
			}
			if json.Unmarshal(data, &chunk) == nil {
				if chunk.Usage != nil && chunk.Usage.TotalTokens > 0 {
					usageOut = chunk.Usage
				}
				delta := ""
				for _, c := range chunk.Choices {
					if c.Delta != nil {
						delta += c.Delta.Text()
					}
				}
				if delta != "" && g.guard != nil {
					safe := delta
					out := g.guard.InspectOutput(delta)
					g.recordFindings(ctx, "output", out.Findings)
					safe = out.Text
					text.WriteString(safe)
					if g.guard.InspectOutput(text.String()).Blocked {
						g.tel.Guardrail.Add(ctx, 1, metricOpts([]attribute.KeyValue{
							attribute.String("gateway.guardrail.stage", "output"),
							attribute.String("gateway.guardrail.type", "output_policy"),
						}))
						span.SetStatus(codes.Error, "guardrail blocked output")
						g.writeStreamLine(w, flusher, []byte("data: {\"error\":{\"message\":\"the model response was blocked by an output policy\",\"type\":\"guardrail_error\",\"code\":\"output_blocked\"}}"))
						g.writeStreamLine(w, flusher, []byte("data: [DONE]"))
						outputBlocked = true
						break
					}
					if safe != delta {
						line = rewriteStreamText(data, safe)
					}
				} else if delta != "" {
					text.WriteString(delta)
				}
			}
		}
		if _, err := w.Write(append(line, '\n')); err != nil {
			clientGone = true
			break
		}
		if flusher != nil {
			flusher.Flush()
		}
	}

	in, out := promptTokens, cost.EstimateTokens(text.String())
	if usageOut != nil {
		in, out = usageOut.PromptTokens, usageOut.CompletionTokens
	}
	spend := g.costs.Cost(target.Key, in, out)
	span.SetAttributes(telemetry.AttrUsage(in, out)...)
	span.SetAttributes(attribute.Bool("gateway.stream.client_disconnected", clientGone))
	span.SetAttributes(attribute.Bool("gateway.stream.output_blocked", outputBlocked))

	status := http.StatusOK
	if clientGone {
		status = 499
	} else if err := scanner.Err(); err != nil {
		g.log.Warn("stream read", "err", err)
		status = http.StatusBadGateway
	}
	finish(status, "bypass", &usage.Record{
		Model: target.Key, Provider: target.Provider, Cache: "bypass",
		PromptTokens: in, CompletionTokens: out, CostUSD: spend,
	})
}

// writeStreamLine writes a complete SSE line and flushes it.
func (g *Gateway) writeStreamLine(w http.ResponseWriter, flusher http.Flusher, line []byte) {
	if _, err := w.Write(append(line, '\n', '\n')); err != nil {
		return
	}
	if flusher != nil {
		flusher.Flush()
	}
}

// rewriteStreamText replaces the delta text of a single-choice stream chunk
// with the redacted text and returns the new data line.
func rewriteStreamText(data []byte, text string) []byte {
	var chunk map[string]any
	if json.Unmarshal(data, &chunk) != nil {
		return append([]byte("data: "), data...)
	}
	choices, _ := chunk["choices"].([]any)
	if len(choices) != 1 {
		return append([]byte("data: "), data...)
	}
	c, _ := choices[0].(map[string]any)
	delta, _ := c["delta"].(map[string]any)
	if delta == nil {
		return append([]byte("data: "), data...)
	}
	if _, ok := delta["content"].(string); !ok {
		return append([]byte("data: "), data...)
	}
	delta["content"] = text
	raw, err := json.Marshal(chunk)
	if err != nil {
		return append([]byte("data: "), data...)
	}
	return append([]byte("data: "), raw...)
}

// recordFindings adds guardrail finding counts to the metrics.
func (g *Gateway) recordFindings(ctx context.Context, stage string, findings []guardrails.Finding) {
	for _, f := range findings {
		g.tel.Guardrail.Add(ctx, int64(f.Count), metricOpts([]attribute.KeyValue{
			attribute.String("gateway.guardrail.stage", stage),
			attribute.String("gateway.guardrail.type", f.Type),
		}))
	}
}

// promptVector embeds text with the configured cache.semantic_model.
func (g *Gateway) promptVector(ctx context.Context, text string) ([]float32, bool) {
	name := g.cfg.Cache.SemanticModel
	if name == "" {
		return nil, false
	}
	target, prov, err := g.capabilityTarget(name, "embedding")
	if err != nil {
		g.log.Warn("semantic cache embedding model", "model", name, "err", err)
		return nil, false
	}
	emb, ok := prov.(provider.Embedder)
	if !ok {
		g.log.Warn("semantic cache model provider does not support embeddings", "model", name)
		return nil, false
	}
	input, _ := json.Marshal(text)
	resp, err := emb.Embed(ctx, &provider.EmbeddingRequest{Model: target.Model, Input: input}, target.Model)
	if err != nil || resp == nil || len(resp.Data) == 0 || len(resp.Data[0].Embedding) == 0 {
		g.log.Warn("semantic cache embedding failed", "model", name, "err", err)
		return nil, false
	}
	vec := make([]float32, len(resp.Data[0].Embedding))
	for i, v := range resp.Data[0].Embedding {
		vec[i] = float32(v)
	}
	return vec, true
}

func (g *Gateway) setResponseHeaders(w http.ResponseWriter, route, prov, model, cacheState string, spend float64, attempts int) {
	h := w.Header()
	h.Set("X-Gateway-Route", route)
	h.Set("X-Gateway-Provider", prov)
	h.Set("X-Gateway-Model", model)
	h.Set("X-Gateway-Cache", cacheState)
	if spend >= 0 {
		h.Set("X-Gateway-Cost-USD", fmt.Sprintf("%.8f", spend))
	}
	h.Set("X-Gateway-Attempts", fmt.Sprint(attempts))
}

func (g *Gateway) cacheable(req *llm.ChatRequest) bool {
	if !g.cfg.Cache.Enabled || req.Stream || g.cache == nil {
		return false
	}
	if len(req.Tools) > 0 {
		return false
	}
	if req.TemperatureOr(0) > g.cfg.Cache.MaxTemperature {
		return false
	}
	return true
}

func allowed(p Principal, route router.Route) bool {
	if len(p.AllowedRoutes) == 0 {
		return true
	}
	for _, want := range p.AllowedRoutes {
		if want == "*" || want == route.Name {
			return true
		}
		for _, t := range route.Targets {
			if t.Key == want {
				return true
			}
		}
	}
	return false
}

func (g *Gateway) requests(ctx context.Context, route, model, prov, status string) {
	g.tel.Requests.Add(ctx, 1, metricOpts([]attribute.KeyValue{
		attribute.String("gateway.route", route),
		attribute.String("gen_ai.request.model", model),
		attribute.String("gen_ai.system", prov),
		attribute.String("http.response.status_code", status),
	}))
}

// metricOpts turns span attributes into a metric option.
func metricOpts(kvs []attribute.KeyValue) metric.MeasurementOption {
	return metric.WithAttributes(kvs...)
}
