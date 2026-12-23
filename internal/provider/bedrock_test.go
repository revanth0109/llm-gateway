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

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"
	"github.com/aws/aws-sdk-go-v2/credentials"

	"github.com/revanth0109/llm-gateway/internal/llm"
)

type recordedRequest struct {
	path   string
	auth   string
	body   map[string]any
	header http.Header
}

func newBedrockTestProvider(t *testing.T, srv *httptest.Server) *Bedrock {
	t.Helper()
	p, err := NewBedrock(context.Background(), BedrockConfig{
		Name:         "bedrock",
		Region:       "us-east-1",
		Timeout:      10 * time.Second,
		BaseEndpoint: srv.URL,
		Credentials:  credentials.NewStaticCredentialsProvider("AKIDTEST", "SECRETTEST", ""),
	})
	if err != nil {
		t.Fatalf("NewBedrock: %v", err)
	}
	return p
}

func sseChunks(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(raw, "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok || data == "[DONE]" {
			continue
		}
		var chunk map[string]any
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			t.Fatalf("bad chunk %q: %v", data, err)
		}
		out = append(out, chunk)
	}
	return out
}

func TestBedrockConverse(t *testing.T) {
	var got recordedRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.path = r.URL.Path
		got.auth = r.Header.Get("Authorization")
		got.header = r.Header.Clone()
		_ = json.NewDecoder(r.Body).Decode(&got.body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"output": {"message": {"role": "assistant", "content": [
				{"text": "Hello from Nova"},
				{"toolUse": {"toolUseId": "toolu_1", "name": "get_weather", "input": {"city": "Paris"}}}
			]}},
			"stopReason": "tool_use",
			"usage": {"inputTokens": 12, "outputTokens": 7, "totalTokens": 19}
		}`)
	}))
	defer srv.Close()

	p := newBedrockTestProvider(t, srv)
	temp, maxTokens := 0.2, 100
	req := &llm.ChatRequest{
		Model: "bedrock",
		Messages: []llm.Message{
			llm.NewTextMessage("system", "be brief"),
			llm.NewTextMessage("user", "weather in Paris?"),
			{Role: "assistant", ToolCalls: json.RawMessage(`[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Paris\"}"}}]`)},
			{Role: "tool", ToolCallID: "call_1", Content: json.RawMessage(`"sunny"`)},
		},
		Temperature: &temp,
		MaxTokens:   &maxTokens,
		Tools:       json.RawMessage(`[{"type":"function","function":{"name":"get_weather","description":"Get weather","parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}}]`),
		ToolChoice:  json.RawMessage(`"auto"`),
	}

	res, err := p.Do(context.Background(), req, "amazon.nova-lite-v1:0")
	if err != nil {
		t.Fatalf("Do: %v", err)
	}

	if got.path != "/model/amazon.nova-lite-v1:0/converse" {
		t.Fatalf("path = %q", got.path)
	}
	if !strings.HasPrefix(got.auth, "AWS4-HMAC-SHA256 Credential=AKIDTEST/") {
		t.Fatalf("request was not signed with the AWS credentials: %q", got.auth)
	}
	system, _ := got.body["system"].([]any)
	if len(system) != 1 || system[0].(map[string]any)["text"] != "be brief" {
		t.Fatalf("system = %+v", got.body["system"])
	}
	messages, _ := got.body["messages"].([]any)
	if len(messages) != 3 {
		t.Fatalf("want 3 messages (user, assistant, user tool result), got %+v", got.body["messages"])
	}
	roles := []string{}
	for _, m := range messages {
		roles = append(roles, m.(map[string]any)["role"].(string))
	}
	if strings.Join(roles, ",") != "user,assistant,user" {
		t.Fatalf("roles = %v", roles)
	}
	assistantBlocks, _ := messages[1].(map[string]any)["content"].([]any)
	toolUse, _ := assistantBlocks[0].(map[string]any)["toolUse"].(map[string]any)
	if toolUse == nil || toolUse["toolUseId"] != "call_1" || toolUse["name"] != "get_weather" {
		t.Fatalf("assistant toolUse = %+v", assistantBlocks)
	}
	if input, _ := toolUse["input"].(map[string]any); input["city"] != "Paris" {
		t.Fatalf("toolUse input = %+v", toolUse["input"])
	}
	toolBlocks, _ := messages[2].(map[string]any)["content"].([]any)
	toolResult, _ := toolBlocks[0].(map[string]any)["toolResult"].(map[string]any)
	if toolResult == nil || toolResult["toolUseId"] != "call_1" {
		t.Fatalf("tool result = %+v", toolBlocks)
	}

	inference, _ := got.body["inferenceConfig"].(map[string]any)
	if inference["maxTokens"] != float64(100) || inference["temperature"] != 0.2 {
		t.Fatalf("inferenceConfig = %+v", inference)
	}
	toolConfig, _ := got.body["toolConfig"].(map[string]any)
	tools, _ := toolConfig["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("toolConfig = %+v", toolConfig)
	}
	spec := tools[0].(map[string]any)["toolSpec"].(map[string]any)
	if spec["name"] != "get_weather" || spec["description"] != "Get weather" {
		t.Fatalf("toolSpec = %+v", spec)
	}
	if choice, _ := toolConfig["toolChoice"].(map[string]any); choice["auto"] == nil {
		t.Fatalf("toolChoice = %+v", toolConfig["toolChoice"])
	}

	if res.Provider != "bedrock" || res.Model != "amazon.nova-lite-v1:0" || res.Response == nil {
		t.Fatalf("unexpected result: %+v", res)
	}
	if text := res.Response.Text(); text != "Hello from Nova" {
		t.Fatalf("text = %q", text)
	}
	choice := res.Response.Choices[0]
	if choice.FinishReason == nil || *choice.FinishReason != "tool_calls" {
		t.Fatalf("finish reason = %v", choice.FinishReason)
	}
	var calls []openAIToolCall
	if err := json.Unmarshal(choice.Message.ToolCalls, &calls); err != nil {
		t.Fatalf("tool calls: %v (%s)", err, choice.Message.ToolCalls)
	}
	if len(calls) != 1 || calls[0].ID != "toolu_1" || calls[0].Type != "function" ||
		calls[0].Function.Name != "get_weather" || calls[0].Function.Arguments != `{"city":"Paris"}` {
		t.Fatalf("tool calls = %+v", calls)
	}
	if res.Usage == nil || res.Usage.PromptTokens != 12 || res.Usage.CompletionTokens != 7 || res.Usage.TotalTokens != 19 {
		t.Fatalf("usage = %+v", res.Usage)
	}
}

func TestBedrockStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/converse-stream") {
			http.NotFound(w, r)
			return
		}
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
		frame("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"Hello "}}`)
		frame("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"stream"}}`)
		frame("contentBlockStop", `{"contentBlockIndex":0}`)
		frame("messageStop", `{"stopReason":"end_turn"}`)
		frame("metadata", `{"usage":{"inputTokens":5,"outputTokens":2,"totalTokens":7},"metrics":{"latencyMs":10}}`)
	}))
	defer srv.Close()

	p := newBedrockTestProvider(t, srv)
	req := &llm.ChatRequest{
		Model:    "bedrock",
		Stream:   true,
		Messages: []llm.Message{llm.NewTextMessage("user", "hi")},
	}
	res, err := p.Do(context.Background(), req, "amazon.nova-lite-v1:0")
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if res.Stream == nil {
		t.Fatal("stream is nil")
	}
	raw, err := io.ReadAll(res.Stream)
	if err != nil {
		t.Fatalf("read stream: %v", err)
	}
	if err := res.Stream.Close(); err != nil {
		t.Fatalf("close stream: %v", err)
	}
	out := string(raw)
	if !strings.Contains(out, "data: [DONE]") {
		t.Fatalf("stream missing terminator: %q", out)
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
		t.Fatalf("streamed text = %q", text.String())
	}
	if finish != "stop" {
		t.Fatalf("finish_reason = %q", finish)
	}
	if usage == nil || usage.PromptTokens != 5 || usage.CompletionTokens != 2 || usage.TotalTokens != 7 {
		t.Fatalf("stream usage = %+v", usage)
	}
}

func TestBedrockErrorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"message":"Too many requests"}`)
	}))
	defer srv.Close()

	p := newBedrockTestProvider(t, srv)
	_, err := p.Do(context.Background(), &llm.ChatRequest{
		Model:    "bedrock",
		Messages: []llm.Message{llm.NewTextMessage("user", "hi")},
	}, "amazon.nova-lite-v1:0")
	var pe *Error
	if !errors.As(err, &pe) {
		t.Fatalf("want *provider.Error, got %T: %v", err, err)
	}
	if pe.Status != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429 (%v)", pe.Status, err)
	}
	if !pe.Retryable() || pe.Fatal() {
		t.Fatalf("429 must be retryable and not fatal: %+v", pe)
	}
	if pe.Message != "Too many requests" {
		t.Fatalf("message = %q", pe.Message)
	}
}

func TestBedrockRejectsImageParts(t *testing.T) {
	p := &Bedrock{name: "bedrock"}
	_, err := p.Do(context.Background(), &llm.ChatRequest{
		Model: "bedrock",
		Messages: []llm.Message{
			{Role: "user", Content: json.RawMessage(`[{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]`)},
		},
	}, "amazon.nova-lite-v1:0")
	var pe *Error
	if !errors.As(err, &pe) || pe.Status != http.StatusBadRequest || !strings.Contains(pe.Message, "text content only") {
		t.Fatalf("want 400 text-only error, got %v", err)
	}
	_ = aws.String("")
}
