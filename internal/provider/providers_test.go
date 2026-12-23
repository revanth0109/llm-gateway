package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/revanth0109/llm-gateway/internal/llm"
)

func TestAnthropicMessages(t *testing.T) {
	var gotPath, gotKey, gotVersion string
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotKey = r.Header.Get("x-api-key")
		gotVersion = r.Header.Get("anthropic-version")
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-sonnet-4-5-20250929",
			"content": [
				{"type": "text", "text": "Hello from Claude"},
				{"type": "tool_use", "id": "toolu_1", "name": "get_weather", "input": {"city": "Paris"}}
			],
			"stop_reason": "tool_use",
			"usage": {"input_tokens": 11, "output_tokens": 6}
		}`)
	}))
	defer srv.Close()

	p := NewAnthropic(AnthropicConfig{Name: "anthropic", BaseURL: srv.URL, APIKey: "ant-key", Timeout: 5 * time.Second})
	temp := 0.3
	maxTokens := 200
	req := &llm.ChatRequest{
		Model: "claude-sonnet",
		Messages: []llm.Message{
			llm.NewTextMessage("system", "be brief"),
			{Role: "user", Content: json.RawMessage(`[
				{"type":"text","text":"what is this?"},
				{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}
			]`)},
			{Role: "assistant", ToolCalls: json.RawMessage(`[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Rome\"}"}}]`)},
			{Role: "tool", ToolCallID: "call_1", Content: json.RawMessage(`"sunny"`)},
		},
		Temperature: &temp,
		MaxTokens:   &maxTokens,
		Stop:        json.RawMessage(`["END"]`),
		Tools:       json.RawMessage(`[{"type":"function","function":{"name":"get_weather","description":"Get weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]`),
		ToolChoice:  json.RawMessage(`{"type":"function","function":{"name":"get_weather"}}`),
	}

	res, err := p.Do(context.Background(), req, "claude-sonnet-4-5-20250929")
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if gotPath != "/v1/messages" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotKey != "ant-key" || gotVersion != "2023-06-01" {
		t.Fatalf("headers: key=%q version=%q", gotKey, gotVersion)
	}
	if got["model"] != "claude-sonnet-4-5-20250929" || got["max_tokens"] != float64(200) || got["system"] != "be brief" {
		t.Fatalf("request = %+v", got)
	}
	if got["temperature"] != 0.3 {
		t.Fatalf("temperature = %v", got["temperature"])
	}
	stops, _ := got["stop_sequences"].([]any)
	if len(stops) != 1 || stops[0] != "END" {
		t.Fatalf("stop_sequences = %+v", got["stop_sequences"])
	}
	msgs, _ := got["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("want 3 messages (user, assistant, user tool_result), got %+v", msgs)
	}
	userBlocks, _ := msgs[0].(map[string]any)["content"].([]any)
	if len(userBlocks) != 2 {
		t.Fatalf("user blocks = %+v", userBlocks)
	}
	img, _ := userBlocks[1].(map[string]any)
	src, _ := img["source"].(map[string]any)
	if img["type"] != "image" || src["type"] != "base64" || src["media_type"] != "image/png" || src["data"] != "AAAA" {
		t.Fatalf("image block = %+v", img)
	}
	asstBlocks, _ := msgs[1].(map[string]any)["content"].([]any)
	toolUse, _ := asstBlocks[0].(map[string]any)
	if toolUse["type"] != "tool_use" || toolUse["id"] != "call_1" || toolUse["name"] != "get_weather" {
		t.Fatalf("tool_use block = %+v", toolUse)
	}
	if input, _ := toolUse["input"].(map[string]any); input["city"] != "Rome" {
		t.Fatalf("tool input = %+v", toolUse["input"])
	}
	toolBlocks, _ := msgs[2].(map[string]any)["content"].([]any)
	toolResult, _ := toolBlocks[0].(map[string]any)
	if toolResult["type"] != "tool_result" || toolResult["tool_use_id"] != "call_1" || toolResult["content"] != "sunny" {
		t.Fatalf("tool_result block = %+v", toolResult)
	}
	tools, _ := got["tools"].([]any)
	toolDef, _ := tools[0].(map[string]any)
	if toolDef["name"] != "get_weather" || toolDef["input_schema"] == nil {
		t.Fatalf("tools = %+v", tools)
	}
	choice, _ := got["tool_choice"].(map[string]any)
	if choice["type"] != "tool" || choice["name"] != "get_weather" {
		t.Fatalf("tool_choice = %+v", choice)
	}

	if res.Response == nil || res.Response.Text() != "Hello from Claude" {
		t.Fatalf("response text = %+v", res.Response)
	}
	ch := res.Response.Choices[0]
	if ch.FinishReason == nil || *ch.FinishReason != "tool_calls" {
		t.Fatalf("finish = %v", ch.FinishReason)
	}
	var calls []openAIToolCall
	if err := json.Unmarshal(ch.Message.ToolCalls, &calls); err != nil {
		t.Fatalf("tool_calls: %v", err)
	}
	if len(calls) != 1 || calls[0].ID != "toolu_1" || calls[0].Function.Name != "get_weather" ||
		calls[0].Function.Arguments != `{"city":"Paris"}` {
		t.Fatalf("tool_calls = %+v", calls)
	}
	if res.Usage == nil || res.Usage.PromptTokens != 11 || res.Usage.CompletionTokens != 6 || res.Usage.TotalTokens != 17 {
		t.Fatalf("usage = %+v", res.Usage)
	}
}

func TestAnthropicStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"usage\":{\"input_tokens\":5}}}\n\n",
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello \"}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"stream\"}}\n\n",
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n",
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		}
		for _, e := range events {
			_, _ = io.WriteString(w, e)
		}
	}))
	defer srv.Close()

	p := NewAnthropic(AnthropicConfig{Name: "anthropic", BaseURL: srv.URL, APIKey: "k"})
	res, err := p.Do(context.Background(), &llm.ChatRequest{
		Model: "claude-sonnet", Stream: true,
		Messages: []llm.Message{llm.NewTextMessage("user", "hi")},
	}, "claude")
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	raw, _ := io.ReadAll(res.Stream)
	_ = res.Stream.Close()
	out := string(raw)
	if !strings.Contains(out, "data: [DONE]") {
		t.Fatalf("missing DONE: %q", out)
	}
	var text strings.Builder
	var finish string
	var usage *llm.Usage
	for _, chunk := range sseChunks(t, out) {
		if u, ok := chunk["usage"].(map[string]any); ok {
			usage = &llm.Usage{
				PromptTokens:     int(u["prompt_tokens"].(float64)),
				CompletionTokens: int(u["completion_tokens"].(float64)),
				TotalTokens:      int(u["total_tokens"].(float64)),
			}
			continue
		}
		choices, _ := chunk["choices"].([]any)
		if len(choices) == 0 {
			continue
		}
		c := choices[0].(map[string]any)
		if f, ok := c["finish_reason"].(string); ok {
			finish = f
		}
		if delta, ok := c["delta"].(map[string]any); ok {
			if s, ok := delta["content"].(string); ok {
				text.WriteString(s)
			}
		}
	}
	if text.String() != "Hello stream" {
		t.Fatalf("text = %q", text.String())
	}
	if finish != "stop" {
		t.Fatalf("finish = %q", finish)
	}
	if usage == nil || usage.PromptTokens != 5 || usage.CompletionTokens != 2 || usage.TotalTokens != 7 {
		t.Fatalf("usage = %+v", usage)
	}
}

func TestAnthropicErrorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)
	}))
	defer srv.Close()
	p := NewAnthropic(AnthropicConfig{Name: "anthropic", BaseURL: srv.URL})
	_, err := p.Do(context.Background(), &llm.ChatRequest{
		Model: "claude", Messages: []llm.Message{llm.NewTextMessage("user", "hi")},
	}, "claude")
	var pe *Error
	if !errors.As(err, &pe) || pe.Status != http.StatusTooManyRequests || pe.Message != "slow down" || !pe.Retryable() {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestGeminiGenerate(t *testing.T) {
	var gotPath, gotKey string
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotKey = r.Header.Get("x-goog-api-key")
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"candidates": [{
				"content": {"role": "model", "parts": [
					{"text": "Hello from Gemini"},
					{"functionCall": {"name": "get_weather", "args": {"city": "Paris"}}}
				]},
				"finishReason": "STOP"
			}],
			"usageMetadata": {"promptTokenCount": 9, "candidatesTokenCount": 4, "totalTokenCount": 13}
		}`)
	}))
	defer srv.Close()

	p := NewGemini(GeminiConfig{Name: "gemini", BaseURL: srv.URL + "/v1beta", APIKey: "gem-key"})
	temp := 0.2
	maxTokens := 120
	req := &llm.ChatRequest{
		Model: "gemini-flash",
		Messages: []llm.Message{
			llm.NewTextMessage("system", "be brief"),
			{Role: "user", Content: json.RawMessage(`[
				{"type":"text","text":"look"},
				{"type":"image_url","image_url":{"url":"data:image/jpeg;base64,BBBB"}}
			]`)},
			{Role: "assistant", ToolCalls: json.RawMessage(`[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Rome\"}"}}]`)},
			{Role: "tool", ToolCallID: "call_1", Content: json.RawMessage(`"sunny"`)},
		},
		Temperature: &temp,
		MaxTokens:   &maxTokens,
		Tools:       json.RawMessage(`[{"type":"function","function":{"name":"get_weather","description":"Get weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]`),
		ToolChoice:  json.RawMessage(`"auto"`),
	}
	res, err := p.Do(context.Background(), req, "gemini-2.5-flash")
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if gotPath != "/v1beta/models/gemini-2.5-flash:generateContent" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotKey != "gem-key" {
		t.Fatalf("key header = %q", gotKey)
	}
	sys, _ := got["systemInstruction"].(map[string]any)
	parts, _ := sys["parts"].([]any)
	if len(parts) != 1 || parts[0].(map[string]any)["text"] != "be brief" {
		t.Fatalf("systemInstruction = %+v", got["systemInstruction"])
	}
	contents, _ := got["contents"].([]any)
	if len(contents) != 3 {
		t.Fatalf("want 3 contents, got %+v", contents)
	}
	if contents[0].(map[string]any)["role"] != "user" || contents[1].(map[string]any)["role"] != "model" ||
		contents[2].(map[string]any)["role"] != "user" {
		t.Fatalf("roles = %+v", contents)
	}
	userParts, _ := contents[0].(map[string]any)["parts"].([]any)
	if len(userParts) != 2 {
		t.Fatalf("user parts = %+v", userParts)
	}
	inline, _ := userParts[1].(map[string]any)["inlineData"].(map[string]any)
	if inline == nil || inline["mimeType"] != "image/jpeg" || inline["data"] != "BBBB" {
		t.Fatalf("inlineData = %+v", userParts[1])
	}
	modelParts, _ := contents[1].(map[string]any)["parts"].([]any)
	fc, _ := modelParts[0].(map[string]any)["functionCall"].(map[string]any)
	if fc == nil || fc["name"] != "get_weather" {
		t.Fatalf("functionCall = %+v", modelParts)
	}
	if args, _ := fc["args"].(map[string]any); args["city"] != "Rome" {
		t.Fatalf("functionCall args = %+v", fc["args"])
	}
	toolParts, _ := contents[2].(map[string]any)["parts"].([]any)
	fr, _ := toolParts[0].(map[string]any)["functionResponse"].(map[string]any)
	if fr == nil || fr["name"] != "get_weather" {
		t.Fatalf("functionResponse = %+v", toolParts)
	}
	if resp, _ := fr["response"].(map[string]any); resp["result"] != "sunny" {
		t.Fatalf("functionResponse response = %+v", fr["response"])
	}
	gen, _ := got["generationConfig"].(map[string]any)
	if gen["maxOutputTokens"] != float64(120) || gen["temperature"] != 0.2 {
		t.Fatalf("generationConfig = %+v", gen)
	}
	tools, _ := got["tools"].([]any)
	decls, _ := tools[0].(map[string]any)["functionDeclarations"].([]any)
	if len(decls) != 1 || decls[0].(map[string]any)["name"] != "get_weather" {
		t.Fatalf("tools = %+v", tools)
	}
	toolCfg, _ := got["toolConfig"].(map[string]any)
	fcc, _ := toolCfg["functionCallingConfig"].(map[string]any)
	if fcc["mode"] != "AUTO" {
		t.Fatalf("toolConfig = %+v", toolCfg)
	}

	if res.Response == nil || res.Response.Text() != "Hello from Gemini" {
		t.Fatalf("response = %+v", res.Response)
	}
	ch := res.Response.Choices[0]
	if ch.FinishReason == nil || *ch.FinishReason != "tool_calls" {
		t.Fatalf("finish = %v", ch.FinishReason)
	}
	var calls []openAIToolCall
	if err := json.Unmarshal(ch.Message.ToolCalls, &calls); err != nil {
		t.Fatalf("tool_calls: %v", err)
	}
	if len(calls) != 1 || calls[0].Function.Name != "get_weather" || calls[0].Function.Arguments != `{"city":"Paris"}` {
		t.Fatalf("tool_calls = %+v", calls)
	}
	if res.Usage == nil || res.Usage.PromptTokens != 9 || res.Usage.CompletionTokens != 4 || res.Usage.TotalTokens != 13 {
		t.Fatalf("usage = %+v", res.Usage)
	}
}

func TestGeminiStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, ":streamGenerateContent") || r.URL.Query().Get("alt") != "sse" {
			t.Errorf("unexpected stream url: %s", r.URL.String())
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Hello \"}]}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"stream\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":5,\"candidatesTokenCount\":2,\"totalTokenCount\":7}}\n\n")
	}))
	defer srv.Close()

	p := NewGemini(GeminiConfig{Name: "gemini", BaseURL: srv.URL + "/v1beta", APIKey: "k"})
	res, err := p.Do(context.Background(), &llm.ChatRequest{
		Model: "gemini-flash", Stream: true,
		Messages: []llm.Message{llm.NewTextMessage("user", "hi")},
	}, "gemini-2.5-flash")
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	raw, _ := io.ReadAll(res.Stream)
	_ = res.Stream.Close()
	out := string(raw)
	if !strings.Contains(out, "data: [DONE]") {
		t.Fatalf("missing DONE: %q", out)
	}
	var text strings.Builder
	var finish string
	var usage *llm.Usage
	for _, chunk := range sseChunks(t, out) {
		if u, ok := chunk["usage"].(map[string]any); ok {
			usage = &llm.Usage{
				PromptTokens:     int(u["prompt_tokens"].(float64)),
				CompletionTokens: int(u["completion_tokens"].(float64)),
				TotalTokens:      int(u["total_tokens"].(float64)),
			}
			continue
		}
		choices, _ := chunk["choices"].([]any)
		if len(choices) == 0 {
			continue
		}
		c := choices[0].(map[string]any)
		if f, ok := c["finish_reason"].(string); ok {
			finish = f
		}
		if delta, ok := c["delta"].(map[string]any); ok {
			if s, ok := delta["content"].(string); ok {
				text.WriteString(s)
			}
		}
	}
	if text.String() != "Hello stream" {
		t.Fatalf("text = %q", text.String())
	}
	if finish != "stop" {
		t.Fatalf("finish = %q", finish)
	}
	if usage == nil || usage.PromptTokens != 5 || usage.CompletionTokens != 2 || usage.TotalTokens != 7 {
		t.Fatalf("usage = %+v", usage)
	}
}

func TestGeminiErrorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"code":503,"message":"backend busy"}}`)
	}))
	defer srv.Close()
	p := NewGemini(GeminiConfig{Name: "gemini", BaseURL: srv.URL + "/v1beta", APIKey: "k"})
	_, err := p.Do(context.Background(), &llm.ChatRequest{
		Model: "gemini-flash", Messages: []llm.Message{llm.NewTextMessage("user", "hi")},
	}, "gemini-2.5-flash")
	var pe *Error
	if !errors.As(err, &pe) || pe.Status != http.StatusServiceUnavailable || pe.Message != "backend busy" || !pe.Retryable() {
		t.Fatalf("unexpected error: %v", err)
	}
}

type stubProvider struct {
	name  string
	calls int
	do    func(call int) (*Result, error)
}

func (s *stubProvider) Do(_ context.Context, _ *llm.ChatRequest, model string) (*Result, error) {
	s.calls++
	return s.do(s.calls)
}

func TestPoolRoundRobinAndFailover(t *testing.T) {
	first := &stubProvider{name: "a", do: func(call int) (*Result, error) {
		return &Result{Provider: "a", Model: "m"}, nil
	}}
	second := &stubProvider{name: "b", do: func(call int) (*Result, error) {
		return &Result{Provider: "b", Model: "m"}, nil
	}}
	pool := NewPool("pool", first, second)
	var order []string
	req := &llm.ChatRequest{Messages: []llm.Message{llm.NewTextMessage("user", "hi")}}
	for i := 0; i < 4; i++ {
		res, err := pool.Do(context.Background(), req, "m")
		if err != nil {
			t.Fatal(err)
		}
		order = append(order, res.Provider)
	}
	if strings.Join(order, ",") != "a,b,a,b" {
		t.Fatalf("round robin order = %v", order)
	}

	flaky := &stubProvider{name: "flaky", do: func(call int) (*Result, error) {
		return nil, &Error{Provider: "flaky", Status: http.StatusTooManyRequests, Message: "limit"}
	}}
	healthy := &stubProvider{name: "healthy", do: func(call int) (*Result, error) {
		return &Result{Provider: "healthy", Model: "m"}, nil
	}}
	pool2 := NewPool("pool2", flaky, healthy)
	res, err := pool2.Do(context.Background(), req, "m")
	if err != nil || res.Provider != "healthy" {
		t.Fatalf("want failover to healthy, got %+v err=%v", res, err)
	}

	fatal := &stubProvider{name: "fatal", do: func(call int) (*Result, error) {
		return nil, &Error{Provider: "fatal", Status: http.StatusBadRequest, Message: "bad request"}
	}}
	unused := &stubProvider{name: "unused", do: func(call int) (*Result, error) {
		return &Result{Provider: "unused", Model: "m"}, nil
	}}
	pool3 := NewPool("pool3", fatal, unused)
	_, err = pool3.Do(context.Background(), req, "m")
	var pe *Error
	if !errors.As(err, &pe) || pe.Status != http.StatusBadRequest {
		t.Fatalf("want fatal error, got %v", err)
	}
	if unused.calls != 0 {
		t.Fatalf("fatal error must not try the next key, calls=%d", unused.calls)
	}
}
