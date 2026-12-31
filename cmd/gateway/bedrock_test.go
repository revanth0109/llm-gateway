package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"

	"github.com/revanth0109/llm-gateway/internal/api"
	"github.com/revanth0109/llm-gateway/internal/cache"
	"github.com/revanth0109/llm-gateway/internal/config"
	"github.com/revanth0109/llm-gateway/internal/gateway"
	"github.com/revanth0109/llm-gateway/internal/guardrails"
	"github.com/revanth0109/llm-gateway/internal/router"
	"github.com/revanth0109/llm-gateway/internal/telemetry"
	"github.com/revanth0109/llm-gateway/internal/usage"
)

func TestBedrockGateway(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDTEST")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "SECRETTEST")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")

	var mu sync.Mutex
	var paths []string
	var limits []int
	var auth string
	bedrockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sent struct {
			InferenceConfig *struct {
				MaxTokens *int `json:"maxTokens"`
			} `json:"inferenceConfig"`
		}
		_ = json.NewDecoder(r.Body).Decode(&sent)
		limit := 0
		if sent.InferenceConfig != nil && sent.InferenceConfig.MaxTokens != nil {
			limit = *sent.InferenceConfig.MaxTokens
		}
		mu.Lock()
		paths = append(paths, r.URL.Path)
		limits = append(limits, limit)
		auth = r.Header.Get("Authorization")
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/converse-stream") {
			w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
			enc := eventstream.NewEncoder()
			frame := func(eventType, payload string) {
				h := eventstream.Headers{}
				h.Set(":message-type", eventstream.StringValue("event"))
				h.Set(":content-type", eventstream.StringValue("application/json"))
				h.Set(":event-type", eventstream.StringValue(eventType))
				if err := enc.Encode(w, eventstream.Message{Headers: h, Payload: []byte(payload)}); err != nil {
					t.Errorf("encode %s: %v", eventType, err)
				}
			}
			frame("messageStart", `{"role":"assistant"}`)
			frame("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"Hello from Nova"}}`)
			frame("messageStop", `{"stopReason":"end_turn"}`)
			frame("metadata", `{"usage":{"inputTokens":3,"outputTokens":3,"totalTokens":6}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"output": {"message": {"role": "assistant", "content": [{"text": "Hello from Nova"}]}},
			"stopReason": "end_turn",
			"usage": {"inputTokens": 3, "outputTokens": 3, "totalTokens": 6}
		}`)
	}))
	defer bedrockSrv.Close()

	cfg := config.Default()
	cfg.Cache.Enabled = false
	cfg.Cache.SemanticEnabled = false
	cfg.Providers = map[string]config.ProviderConfig{
		"bedrock": {Type: "bedrock", Region: "us-east-1", BaseURL: bedrockSrv.URL, Timeout: config.Duration{Duration: 10 * time.Second}},
	}
	cfg.Models = map[string]config.ModelConfig{
		"bedrock-nova": {Provider: "bedrock", Model: "amazon.nova-lite-v1:0", InputPrice: 0.06, OutputPrice: 0.24, ContextWindow: 300000},
	}
	cfg.Routes = []config.RouteConfig{{Name: "bedrock", Models: []string{"bedrock-nova"}}}
	cfg.Routing = config.RoutingConfig{Default: "bedrock", Strategy: "priority", MaxAttempts: 2}
	cfg.Keys = []config.KeyConfig{
		{Name: "dev", Value: "sk-gw-bedrock", AllowedRoutes: []string{"*"}},
		{Name: "capped", Value: "sk-gw-bedrock-capped", BudgetUSD: 0.00001, AllowedRoutes: []string{"bedrock"}},
		{Name: "streamcap", Value: "sk-gw-bedrock-streamcap", BudgetUSD: 0.00001, AllowedRoutes: []string{"bedrock"}},
		{Name: "tiny", Value: "sk-gw-bedrock-tiny", BudgetUSD: 0.000001, AllowedRoutes: []string{"bedrock"}},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	tel, err := telemetry.Setup(ctx, telemetry.Config{ServiceName: "bedrock-test"})
	if err != nil {
		t.Fatal(err)
	}
	defer tel.Shutdown(ctx)
	providers, err := buildProviders(ctx, cfg, log)
	if err != nil {
		t.Fatalf("buildProviders: %v", err)
	}
	rt, err := router.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	guard, err := guardrails.New(cfg.Guardrails)
	if err != nil {
		t.Fatal(err)
	}
	gw := gateway.New(gateway.Deps{
		Config: cfg, Router: rt, Providers: providers,
		Cache: cache.NewMemory(20), Guard: guard,
		Usage: usage.NewMemory(), Telemetry: tel, Log: log,
	})
	srv := httptest.NewServer(api.New(gw, cfg, tel, log, api.Services{}))
	defer srv.Close()

	post := func(path, key, body string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(raw)
	}
	lastLimit := func() int {
		mu.Lock()
		defer mu.Unlock()
		if len(limits) == 0 {
			t.Fatal("no Bedrock request was recorded")
		}
		return limits[len(limits)-1]
	}
	callCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(paths)
	}

	// Chat completion through the gateway to the Bedrock Converse API.
	resp, raw := post("/v1/chat/completions", "sk-gw-bedrock", `{"model":"bedrock","messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("chat status = %d, body = %s", resp.StatusCode, raw)
	}
	if got := resp.Header.Get("X-Gateway-Provider"); got != "bedrock" {
		t.Fatalf("provider header = %q, want bedrock", got)
	}
	if !strings.Contains(raw, "Hello from Nova") {
		t.Fatalf("chat response = %s", raw)
	}
	if got := lastLimit(); got != 0 {
		t.Fatalf("unlimited key sent maxTokens = %d, want none", got)
	}

	// Responses API drop-in through Bedrock.
	resp, raw = post("/v1/responses", "sk-gw-bedrock", `{"model":"bedrock","input":"hi"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("responses status = %d, body = %s", resp.StatusCode, raw)
	}
	if !strings.Contains(raw, "Hello from Nova") || !strings.Contains(raw, `"object":"response"`) {
		t.Fatalf("responses body = %s", raw)
	}

	// Streaming chat through Bedrock ConverseStream.
	resp, raw = post("/v1/chat/completions", "sk-gw-bedrock", `{"model":"bedrock","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream status = %d, body = %s", resp.StatusCode, raw)
	}
	if !strings.Contains(raw, "Hello from Nova") || !strings.Contains(raw, "data: [DONE]") {
		t.Fatalf("stream body = %s", raw)
	}

	// A key with a 0.00001 USD daily budget gets the Bedrock call capped so
	// its worst-case cost fits the budget. Input "hi" is 3 estimated tokens,
	// guarded to 22 tokens: 22*0.06/1e6 = 0.00000132 USD for input. The rest
	// pays for floor(0.00000868/0.24*1e6) = 36 output tokens.
	resp, raw = post("/v1/chat/completions", "sk-gw-bedrock-capped",
		`{"model":"bedrock","max_tokens":100000,"messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("capped chat status = %d, body = %s", resp.StatusCode, raw)
	}
	if got := lastLimit(); got != 36 {
		t.Fatalf("capped Bedrock maxTokens = %d, want 36", got)
	}
	var cost float64
	if _, err := fmt.Sscanf(resp.Header.Get("X-Gateway-Cost-USD"), "%g", &cost); err != nil {
		t.Fatalf("cost header %q: %v", resp.Header.Get("X-Gateway-Cost-USD"), err)
	}
	if cost > 0.00001 {
		t.Fatalf("capped request cost %.8f USD, over the daily budget", cost)
	}

	// The same cap applies to ConverseStream.
	resp, raw = post("/v1/chat/completions", "sk-gw-bedrock-streamcap",
		`{"model":"bedrock","stream":true,"max_tokens":100000,"messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("capped stream status = %d, body = %s", resp.StatusCode, raw)
	}
	if got := lastLimit(); got != 36 {
		t.Fatalf("capped Bedrock stream maxTokens = %d, want 36", got)
	}

	// A budget that cannot pay for the estimated input is rejected before the
	// Bedrock endpoint is called.
	before := callCount()
	resp, raw = post("/v1/chat/completions", "sk-gw-bedrock-tiny",
		`{"model":"bedrock","messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusPaymentRequired || !strings.Contains(raw, "budget_exceeded") {
		t.Fatalf("tiny budget status = %d, body = %s", resp.StatusCode, raw)
	}
	if after := callCount(); after != before {
		t.Fatalf("Bedrock was called %d times for a budget-blocked request", after-before)
	}

	mu.Lock()
	defer mu.Unlock()
	joined := strings.Join(paths, "\n")
	for _, want := range []string{
		"/model/amazon.nova-lite-v1:0/converse",
		"/model/amazon.nova-lite-v1:0/converse-stream",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("Bedrock paths missing %q: %v", want, paths)
		}
	}
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIDTEST/") {
		t.Fatalf("request was not signed with AWS credentials: %q", auth)
	}
}
