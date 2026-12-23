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

	"github.com/revanth0109/llm-gateway/internal/api"
	"github.com/revanth0109/llm-gateway/internal/cache"
	"github.com/revanth0109/llm-gateway/internal/config"
	"github.com/revanth0109/llm-gateway/internal/gateway"
	"github.com/revanth0109/llm-gateway/internal/guardrails"
	"github.com/revanth0109/llm-gateway/internal/llm"
	"github.com/revanth0109/llm-gateway/internal/mcp"
	"github.com/revanth0109/llm-gateway/internal/provider"
	"github.com/revanth0109/llm-gateway/internal/router"
	"github.com/revanth0109/llm-gateway/internal/telemetry"
	"github.com/revanth0109/llm-gateway/internal/usage"
)

type loopProvider struct {
	alwaysTools bool

	mu    sync.Mutex
	calls int
	last  *llm.ChatRequest
}

func (p *loopProvider) Do(_ context.Context, req *llm.ChatRequest, model string) (*provider.Result, error) {
	p.mu.Lock()
	p.calls++
	n := p.calls
	cp := *req
	cp.Messages = append([]llm.Message(nil), req.Messages...)
	p.last = &cp
	p.mu.Unlock()

	finish := "stop"
	msg := llm.NewTextMessage("assistant", "the answer is 5")
	if p.alwaysTools || n == 1 {
		finish = "tool_calls"
		msg = llm.NewTextMessage("assistant", "")
		msg.ToolCalls = json.RawMessage(`[{"id":"call_1","type":"function","function":{"name":"add","arguments":"{\"a\":2,\"b\":3}"}}]`)
	}
	u := &llm.Usage{PromptTokens: 5, CompletionTokens: 2, TotalTokens: 7}
	return &provider.Result{
		Response: &llm.ChatResponse{
			ID: "chatcmpl-test", Object: "chat.completion", Model: model,
			Choices: []llm.Choice{{Index: 0, Message: &msg, FinishReason: &finish}},
			Usage:   u,
		},
		Usage: u, Model: model, Provider: "script",
	}, nil
}

func newMCPLoopHarness(t *testing.T, maxIter int, alwaysTools bool) (*httptest.Server, *loopProvider, *int) {
	t.Helper()
	toolCalls := 0
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
		case "tools/list":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"add","description":"add numbers","inputSchema":{"type":"object"}}]}}`)
		case "tools/call":
			toolCalls++
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"5"}]}}`)
		default:
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"no such method"}}`)
		}
	}))
	t.Cleanup(mcpSrv.Close)

	cfg := config.Default()
	cfg.Providers = map[string]config.ProviderConfig{"script": {Type: "mock"}}
	cfg.Models = map[string]config.ModelConfig{
		"m": {Provider: "script", Model: "m", ContextWindow: 32000},
	}
	cfg.Routes = []config.RouteConfig{{Name: "loop", Models: []string{"m"}}}
	cfg.Routing = config.RoutingConfig{Default: "loop", Strategy: "priority", MaxAttempts: 1}
	cfg.Keys = []config.KeyConfig{{Name: "k", Value: testKey, AllowedRoutes: []string{"*"}}}
	cfg.Cache.Enabled = false
	cfg.MCP = config.MCPConfig{
		Enabled: true, MaxIterations: maxIter,
		Servers: []config.MCPServerConfig{{Name: "calc", URL: mcpSrv.URL}},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("config: %v", err)
	}
	rt, err := router.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	guard, err := guardrails.New(cfg.Guardrails)
	if err != nil {
		t.Fatal(err)
	}
	tel, err := telemetry.Setup(context.Background(), telemetry.Config{ServiceName: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tel.Shutdown(context.Background()) })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	prov := &loopProvider{alwaysTools: alwaysTools}
	gw := gateway.New(gateway.Deps{
		Config:    cfg,
		Router:    rt,
		Providers: map[string]provider.Provider{"script": prov},
		Cache:     cache.NewMemory(10),
		MCP:       mcp.NewManager(cfg.MCP),
		Guard:     guard,
		Usage:     usage.NewMemory(),
		Telemetry: tel,
		Log:       log,
	})
	srv := httptest.NewServer(api.New(gw, cfg, tel, log, api.Services{}))
	t.Cleanup(srv.Close)
	return srv, prov, &toolCalls
}

func postChat(t *testing.T, url string, body map[string]any) *http.Response {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, url+"/v1/chat/completions", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestMCPToolLoopRunsToolsAndReturnsAnswer(t *testing.T) {
	srv, prov, toolCalls := newMCPLoopHarness(t, 3, false)
	resp := postChat(t, srv.URL, simpleBody("loop"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	out := decode(t, resp)
	choices, _ := out["choices"].([]any)
	choice, _ := choices[0].(map[string]any)
	msg, _ := choice["message"].(map[string]any)
	if msg["content"] != "the answer is 5" {
		t.Fatalf("content = %v", msg["content"])
	}
	if *toolCalls != 1 {
		t.Fatalf("mcp tool calls = %d, want 1", *toolCalls)
	}
	if prov.calls != 2 {
		t.Fatalf("provider calls = %d, want 2", prov.calls)
	}
	if got := len(prov.last.Messages); got != 3 {
		t.Fatalf("second request has %d messages, want 3", got)
	}
	last := prov.last.Messages[2]
	if last.Role != "tool" || !strings.Contains(string(last.Content), `"5"`) {
		t.Fatalf("tool message = %+v %s", last, last.Content)
	}
}

func TestMCPToolLoopStopsAtLimit(t *testing.T) {
	srv, prov, toolCalls := newMCPLoopHarness(t, 1, true)
	resp := postChat(t, srv.URL, simpleBody("loop"))
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp.StatusCode)
	}
	out := decode(t, resp)
	errObj, _ := out["error"].(map[string]any)
	if errObj["code"] != "mcp_tool_limit" {
		t.Fatalf("error = %v", errObj)
	}
	if *toolCalls != 1 {
		t.Fatalf("mcp tool calls = %d, want 1", *toolCalls)
	}
	if prov.calls != 2 {
		t.Fatalf("provider calls = %d, want 2", prov.calls)
	}
}

func TestMCPToolNameClashWithClientTool(t *testing.T) {
	srv, _, toolCalls := newMCPLoopHarness(t, 3, false)
	body := simpleBody("loop")
	body["tools"] = []map[string]any{{
		"type": "function",
		"function": map[string]any{
			"name":       "add",
			"parameters": map[string]any{"type": "object"},
		},
	}}
	resp := postChat(t, srv.URL, body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	out := decode(t, resp)
	if *toolCalls != 0 {
		t.Fatalf("gateway ran %d MCP calls for a client tool name", *toolCalls)
	}
	choices, _ := out["choices"].([]any)
	choice, _ := choices[0].(map[string]any)
	msg, _ := choice["message"].(map[string]any)
	if msg["tool_calls"] == nil {
		t.Fatalf("client tool call was not returned: %v", msg)
	}
}
