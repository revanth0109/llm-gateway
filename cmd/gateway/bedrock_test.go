package main

import (
	"context"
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
	var auth string
	bedrockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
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
	cfg.Providers = map[string]config.ProviderConfig{
		"bedrock": {Type: "bedrock", Region: "us-east-1", BaseURL: bedrockSrv.URL, Timeout: config.Duration{Duration: 10 * time.Second}},
	}
	cfg.Models = map[string]config.ModelConfig{
		"bedrock-nova": {Provider: "bedrock", Model: "amazon.nova-lite-v1:0", InputPrice: 0.06, OutputPrice: 0.24, ContextWindow: 300000},
	}
	cfg.Routes = []config.RouteConfig{{Name: "bedrock", Models: []string{"bedrock-nova"}}}
	cfg.Routing = config.RoutingConfig{Default: "bedrock", Strategy: "priority", MaxAttempts: 2}
	cfg.Keys = []config.KeyConfig{{Name: "dev", Value: "sk-gw-bedrock", AllowedRoutes: []string{"*"}}}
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

	post := func(path, body string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-gw-bedrock")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(raw)
	}

	// Chat completion through the gateway to the Bedrock Converse API.
	resp, raw := post("/v1/chat/completions", `{"model":"bedrock","messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("chat status = %d, body = %s", resp.StatusCode, raw)
	}
	if got := resp.Header.Get("X-Gateway-Provider"); got != "bedrock" {
		t.Fatalf("provider header = %q, want bedrock", got)
	}
	if !strings.Contains(raw, "Hello from Nova") {
		t.Fatalf("chat response = %s", raw)
	}

	// Responses API drop-in through Bedrock.
	resp, raw = post("/v1/responses", `{"model":"bedrock","input":"hi"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("responses status = %d, body = %s", resp.StatusCode, raw)
	}
	if !strings.Contains(raw, "Hello from Nova") || !strings.Contains(raw, `"object":"response"`) {
		t.Fatalf("responses body = %s", raw)
	}

	// Streaming chat through Bedrock ConverseStream.
	resp, raw = post("/v1/chat/completions", `{"model":"bedrock","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream status = %d, body = %s", resp.StatusCode, raw)
	}
	if !strings.Contains(raw, "Hello from Nova") || !strings.Contains(raw, "data: [DONE]") {
		t.Fatalf("stream body = %s", raw)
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
