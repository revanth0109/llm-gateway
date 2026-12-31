package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestResponsesToChatTranslation(t *testing.T) {
	body := `{
		"model":"fast",
		"instructions":"be brief",
		"max_output_tokens":64,
		"input":[
			{"role":"user","content":[{"type":"input_text","text":"hello"},{"type":"input_image","image_url":"https://x/y.png"},{"type":"unknown","text":"skip"}]},
			{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"q\":\"x\"}"},
			{"type":"function_call_output","call_id":"call_1","output":"result text"}
		],
		"tools":[{"type":"function","name":"lookup","description":"find","parameters":{"type":"object","properties":{}}}],
		"tool_choice":{"type":"function","name":"lookup"}
	}`
	var in responsesIn
	if err := json.Unmarshal([]byte(body), &in); err != nil {
		t.Fatal(err)
	}
	oa, err := responsesToChat(&in)
	if err != nil {
		t.Fatal(err)
	}
	if oa["max_tokens"] != 64 {
		t.Fatalf("max_tokens = %v", oa["max_tokens"])
	}
	msgs, _ := oa["messages"].([]map[string]any)
	if len(msgs) != 4 {
		t.Fatalf("messages = %v", msgs)
	}
	if msgs[0]["role"] != "system" || msgs[0]["content"] != "be brief" {
		t.Fatalf("instructions message = %v", msgs[0])
	}
	parts, _ := msgs[1]["content"].([]map[string]any)
	if len(parts) != 2 || parts[0]["type"] != "text" || parts[1]["type"] != "image_url" {
		t.Fatalf("user content = %v", msgs[1]["content"])
	}
	calls, _ := msgs[2]["tool_calls"].([]any)
	if msgs[2]["role"] != "assistant" || len(calls) != 1 {
		t.Fatalf("assistant tool call message = %v", msgs[2])
	}
	call, _ := calls[0].(map[string]any)
	fn, _ := call["function"].(map[string]any)
	if call["id"] != "call_1" || fn["name"] != "lookup" || fn["arguments"] != `{"q":"x"}` {
		t.Fatalf("tool call = %v", call)
	}
	if msgs[3]["role"] != "tool" || msgs[3]["tool_call_id"] != "call_1" || msgs[3]["content"] != "result text" {
		t.Fatalf("tool output message = %v", msgs[3])
	}
	tools, _ := oa["tools"].([]map[string]any)
	def, _ := tools[0]["function"].(map[string]any)
	if def["name"] != "lookup" || def["description"] != "find" {
		t.Fatalf("tools = %v", oa["tools"])
	}
	tc, _ := oa["tool_choice"].(map[string]any)
	tcf, _ := tc["function"].(map[string]any)
	if tc["type"] != "function" || tcf["name"] != "lookup" {
		t.Fatalf("tool_choice = %v", oa["tool_choice"])
	}
}

func TestResponsesStreamMapsErrorToFailed(t *testing.T) {
	rec := httptest.NewRecorder()
	rw := newResponsesWriter(rec, "fast", true)
	rw.Header().Set("X-Gateway-Model", "mock-small")
	rw.WriteHeader(200)
	stream := "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
		"data: {\"error\":{\"message\":\"the model response was blocked by an output policy\",\"type\":\"guardrail_error\",\"code\":\"output_blocked\"}}\n\n" +
		"data: [DONE]\n\n"
	if _, err := rw.Write([]byte(stream)); err != nil {
		t.Fatal(err)
	}
	rw.finish()
	body := rec.Body.String()
	for _, want := range []string{"event: response.failed", `"status":"failed"`, `"code":"output_blocked"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in stream: %q", want, body)
		}
	}
	if strings.Contains(body, "event: response.completed") {
		t.Fatalf("failed stream must not complete: %q", body)
	}
}
