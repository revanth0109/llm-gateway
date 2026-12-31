package gateway_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/revanth0109/llm-gateway/internal/api"
	"github.com/revanth0109/llm-gateway/internal/config"
	"github.com/revanth0109/llm-gateway/internal/gateway"
	"github.com/revanth0109/llm-gateway/internal/llm"
	"github.com/revanth0109/llm-gateway/internal/provider"
	"github.com/revanth0109/llm-gateway/internal/router"
	"github.com/revanth0109/llm-gateway/internal/telemetry"
	"github.com/revanth0109/llm-gateway/internal/usage"
)

// limitProvider records the output token limit of each request. If gate is
// set, Do waits for it to close after it signals entered.
type limitProvider struct {
	mu      sync.Mutex
	limits  []int
	gate    chan struct{}
	entered chan struct{}
}

func (p *limitProvider) Do(ctx context.Context, req *llm.ChatRequest, model string) (*provider.Result, error) {
	p.mu.Lock()
	p.limits = append(p.limits, req.MaxOutputTokens())
	p.mu.Unlock()
	if p.gate != nil {
		select {
		case p.entered <- struct{}{}:
		default:
		}
		select {
		case <-p.gate:
		case <-ctx.Done():
			return nil, &provider.Error{Provider: "rec", Err: ctx.Err()}
		}
	}
	text, _ := json.Marshal("pong from budget test")
	finish := "stop"
	u := &llm.Usage{PromptTokens: 10, CompletionTokens: 10, TotalTokens: 20}
	return &provider.Result{
		Response: &llm.ChatResponse{
			ID:      "chatcmpl-budget",
			Object:  "chat.completion",
			Model:   model,
			Choices: []llm.Choice{{Index: 0, Message: &llm.Message{Role: "assistant", Content: text}, FinishReason: &finish}},
			Usage:   u,
		},
		Usage:    u,
		Model:    model,
		Provider: "rec",
	}, nil
}

func (p *limitProvider) lastLimit(t *testing.T) int {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.limits) == 0 {
		t.Fatal("provider was not called")
	}
	return p.limits[len(p.limits)-1]
}

func (p *limitProvider) calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.limits)
}

type budgetHarness struct {
	srv   *httptest.Server
	prov  *limitProvider
	store usage.Store
}

func newBudgetHarness(t *testing.T, mutate func(*config.Config)) *budgetHarness {
	t.Helper()
	cfg := config.Default()
	cfg.Cache.Enabled = false
	cfg.Cache.SemanticEnabled = false
	cfg.Providers = map[string]config.ProviderConfig{"rec": {Type: "mock"}}
	cfg.Models = map[string]config.ModelConfig{
		"rec-model": {Provider: "rec", Model: "rec-model", InputPrice: 0.10, OutputPrice: 0.40, ContextWindow: 32000},
	}
	cfg.Routes = []config.RouteConfig{{Name: "fast", Models: []string{"rec-model"}}}
	cfg.Routing = config.RoutingConfig{Default: "fast", Strategy: "priority", MaxAttempts: 1}
	cfg.Keys = []config.KeyConfig{{Name: "test", Value: testKey, AllowedRoutes: []string{"*"}}}
	if mutate != nil {
		mutate(cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("config: %v", err)
	}
	rt, err := router.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	tel, err := telemetry.Setup(context.Background(), telemetry.Config{ServiceName: "budget-test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tel.Shutdown(context.Background()) })
	prov := &limitProvider{}
	store := usage.NewMemory()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	gw := gateway.New(gateway.Deps{
		Config: cfg, Router: rt, Providers: map[string]provider.Provider{"rec": prov},
		Usage: store, Telemetry: tel, Log: log,
	})
	srv := httptest.NewServer(api.New(gw, cfg, tel, log, api.Services{}))
	t.Cleanup(srv.Close)
	return &budgetHarness{srv: srv, prov: prov, store: store}
}

func (h *budgetHarness) post(t *testing.T, body map[string]any) (*http.Response, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, h.srv.URL+"/v1/chat/completions", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp, decode(t, resp)
}

func budgetBody(extra map[string]any) map[string]any {
	body := simpleBody("fast")
	for k, v := range extra {
		body[k] = v
	}
	return body
}

// With input price 0.10 and output price 0.40 per million tokens, "hello
// gateway" has 5 estimated prompt tokens, so the guarded input is 26 tokens
// and costs 0.0000026 USD. A daily budget of 0.001 leaves 0.0009974 USD for
// output, which pays for 2493 output tokens.
func TestBudgetCapsMaxTokens(t *testing.T) {
	h := newBudgetHarness(t, func(c *config.Config) {
		c.Keys[0].BudgetUSD = 0.001
	})
	resp, out := h.post(t, budgetBody(map[string]any{"max_tokens": 100000}))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %v", resp.StatusCode, out)
	}
	if got := h.prov.lastLimit(t); got != 2493 {
		t.Fatalf("max_tokens sent to provider = %d, want 2493", got)
	}
	if cost := resp.Header.Get("X-Gateway-Cost-USD"); cost == "" {
		t.Fatal("cost header is missing")
	}
}

func TestBudgetDefaultMaxOutputTokens(t *testing.T) {
	h := newBudgetHarness(t, func(c *config.Config) {
		c.Keys[0].BudgetUSD = 5.0
	})
	resp, out := h.post(t, budgetBody(nil))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %v", resp.StatusCode, out)
	}
	if got := h.prov.lastLimit(t); got != 4096 {
		t.Fatalf("default output limit = %d, want 4096", got)
	}

	// A client limit below the cap is kept.
	h2 := newBudgetHarness(t, func(c *config.Config) {
		c.Keys[0].BudgetUSD = 5.0
	})
	resp, out = h2.post(t, budgetBody(map[string]any{"max_tokens": 64}))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %v", resp.StatusCode, out)
	}
	if got := h2.prov.lastLimit(t); got != 64 {
		t.Fatalf("client output limit = %d, want 64", got)
	}
}

func TestBudgetUnlimitedKeyIsNotCapped(t *testing.T) {
	h := newBudgetHarness(t, nil)
	resp, out := h.post(t, budgetBody(nil))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %v", resp.StatusCode, out)
	}
	if got := h.prov.lastLimit(t); got != 0 {
		t.Fatalf("unlimited key got output limit %d, want none", got)
	}
}

func TestBudgetBlocksRequestThatCannotFit(t *testing.T) {
	h := newBudgetHarness(t, func(c *config.Config) {
		c.Keys[0].BudgetUSD = 0.000001
	})
	resp, out := h.post(t, budgetBody(nil))
	if resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("status = %d, want 402", resp.StatusCode)
	}
	errObj, _ := out["error"].(map[string]any)
	if errObj == nil || errObj["code"] != "budget_exceeded" {
		t.Fatalf("unexpected error: %v", out)
	}
	if calls := h.prov.calls(); calls != 0 {
		t.Fatalf("provider was called %d times, want 0", calls)
	}
}

func TestBudgetMonthlyLimit(t *testing.T) {
	h := newBudgetHarness(t, func(c *config.Config) {
		c.Keys[0].BudgetUSD = 0
		c.Keys[0].MonthlyBudgetUSD = 1.0
	})
	now := time.Now().UTC()
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 1, 0, time.UTC)
	if err := h.store.Add(context.Background(), usage.Record{Key: "test", CostUSD: 1.5, At: monthStart}); err != nil {
		t.Fatal(err)
	}
	resp, out := h.post(t, budgetBody(nil))
	if resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("status = %d, want 402 (body %v)", resp.StatusCode, out)
	}
	errObj, _ := out["error"].(map[string]any)
	msg, _ := errObj["message"].(string)
	if !strings.Contains(msg, "monthly budget") {
		t.Fatalf("message = %q, want a monthly budget message", msg)
	}
	if calls := h.prov.calls(); calls != 0 {
		t.Fatalf("provider was called %d times, want 0", calls)
	}
}

func TestBudgetMonthlyCapsMaxTokens(t *testing.T) {
	h := newBudgetHarness(t, func(c *config.Config) {
		c.Keys[0].BudgetUSD = 0
		c.Keys[0].MonthlyBudgetUSD = 0.001
	})
	resp, out := h.post(t, budgetBody(map[string]any{"max_tokens": 100000}))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %v", resp.StatusCode, out)
	}
	if got := h.prov.lastLimit(t); got != 2493 {
		t.Fatalf("max_tokens sent to provider = %d, want 2493", got)
	}
}

func TestBudgetReservationBlocksParallelRequests(t *testing.T) {
	h := newBudgetHarness(t, func(c *config.Config) {
		c.Keys[0].BudgetUSD = 0.000405
	})
	prov := h.prov
	prov.gate = make(chan struct{})
	prov.entered = make(chan struct{}, 1)
	// With max_tokens 1000, the first request reserves about 0.0004026 USD.
	// The remaining 0.0000024 USD cannot pay for the estimated input of a
	// second parallel request, so that request is blocked.
	firstDone := make(chan int, 1)
	go func() {
		raw, _ := json.Marshal(budgetBody(map[string]any{"max_tokens": 1000}))
		req, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/v1/chat/completions", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+testKey)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			firstDone <- 0
			return
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		firstDone <- resp.StatusCode
	}()

	select {
	case <-prov.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("first request did not reach the provider")
	}

	resp, out := h.post(t, budgetBody(map[string]any{"max_tokens": 1000}))
	if resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("parallel request status = %d, want 402 (body %v)", resp.StatusCode, out)
	}
	if calls := prov.calls(); calls != 1 {
		t.Fatalf("provider calls while first request is in flight = %d, want 1", calls)
	}

	close(prov.gate)
	select {
	case status := <-firstDone:
		if status != http.StatusOK {
			t.Fatalf("first request status = %d, want 200", status)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("first request did not finish")
	}

	// After the first request is recorded and released, a new request fits.
	// The handler releases its reservation just after the response is sent,
	// so retry briefly.
	prov.gate = nil
	deadline := time.Now().Add(2 * time.Second)
	for {
		resp, out = h.post(t, budgetBody(map[string]any{"max_tokens": 1000}))
		if resp.StatusCode == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("request after release status = %d, body = %v", resp.StatusCode, out)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
