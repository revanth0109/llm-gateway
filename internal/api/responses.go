package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/revanth0109/llm-gateway/internal/llm"
)

// responses handles POST /v1/responses, the OpenAI Responses API drop-in. It
// converts the request to the chat format the gateway speaks, runs the normal
// pipeline, and converts the response or SSE stream back to Responses format.
func (a *API) responses(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, a.cfg.Server.MaxBodyBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_body", "invalid_request_error", "cannot read request body")
		return
	}
	if int64(len(body)) > a.cfg.Server.MaxBodyBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "invalid_request_error", "request body is too large")
		return
	}
	var in responsesIn
	if err := json.Unmarshal(body, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid_request_error", "request body is not valid JSON: "+err.Error())
		return
	}
	oa, err := responsesToChat(&in)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid_request_error", err.Error())
		return
	}
	payload, err := json.Marshal(oa)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid_request_error", "cannot encode request")
		return
	}
	sub := r.Clone(r.Context())
	sub.Method = http.MethodPost
	sub.URL = &url.URL{Path: "/v1/chat/completions"}
	sub.Body = io.NopCloser(bytes.NewReader(payload))
	sub.ContentLength = int64(len(payload))
	sub.Header.Set("Content-Type", "application/json")

	rw := newResponsesWriter(w, in.Model, in.Stream)
	a.gw.ChatCompletions(rw, sub)
	rw.finish()
}

type responsesIn struct {
	Model           string          `json:"model"`
	Input           json.RawMessage `json:"input"`
	Instructions    string          `json:"instructions"`
	MaxOutputTokens int             `json:"max_output_tokens"`
	Temperature     *float64        `json:"temperature"`
	TopP            *float64        `json:"top_p"`
	Stream          bool            `json:"stream"`
	Tools           json.RawMessage `json:"tools"`
	ToolChoice      json.RawMessage `json:"tool_choice"`
}

func responsesToChat(in *responsesIn) (map[string]any, error) {
	oa := map[string]any{"model": in.Model}
	if in.Stream {
		oa["stream"] = true
	}
	if in.MaxOutputTokens > 0 {
		oa["max_tokens"] = in.MaxOutputTokens
	}
	if in.Temperature != nil {
		oa["temperature"] = *in.Temperature
	}
	if in.TopP != nil {
		oa["top_p"] = *in.TopP
	}

	var msgs []map[string]any
	if strings.TrimSpace(in.Instructions) != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": in.Instructions})
	}
	input := bytes.TrimSpace(in.Input)
	if len(input) == 0 || string(input) == "null" {
		return nil, fmt.Errorf("input is required")
	}
	var text string
	if json.Unmarshal(input, &text) == nil {
		msgs = append(msgs, map[string]any{"role": "user", "content": text})
	} else {
		var items []json.RawMessage
		if err := json.Unmarshal(input, &items); err != nil {
			return nil, fmt.Errorf("input must be a string or a list of items")
		}
		for _, raw := range items {
			msg, err := responsesItemToMessage(raw)
			if err != nil {
				return nil, err
			}
			if msg != nil {
				msgs = append(msgs, msg)
			}
		}
	}
	if len(msgs) == 0 {
		return nil, fmt.Errorf("input must contain at least one message")
	}
	oa["messages"] = msgs

	if len(in.Tools) > 0 && string(in.Tools) != "null" {
		var tools []struct {
			Type        string          `json:"type"`
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
			Function    *struct {
				Name        string          `json:"name"`
				Description string          `json:"description"`
				Parameters  json.RawMessage `json:"parameters"`
			} `json:"function"`
		}
		if json.Unmarshal(in.Tools, &tools) == nil {
			var out []map[string]any
			for _, t := range tools {
				name, desc, params := t.Name, t.Description, t.Parameters
				if t.Function != nil {
					name, desc, params = t.Function.Name, t.Function.Description, t.Function.Parameters
				}
				if name == "" {
					continue
				}
				if len(params) == 0 || string(params) == "null" {
					params = json.RawMessage(`{"type":"object","properties":{}}`)
				}
				out = append(out, map[string]any{
					"type": "function",
					"function": map[string]any{
						"name": name, "description": desc, "parameters": params,
					},
				})
			}
			if len(out) > 0 {
				oa["tools"] = out
			}
		}
	}
	if len(in.ToolChoice) > 0 && string(in.ToolChoice) != "null" {
		var s string
		if json.Unmarshal(in.ToolChoice, &s) == nil {
			oa["tool_choice"] = s
		} else {
			var tc struct {
				Type     string `json:"type"`
				Name     string `json:"name"`
				Function *struct {
					Name string `json:"name"`
				} `json:"function"`
			}
			if json.Unmarshal(in.ToolChoice, &tc) == nil {
				name := tc.Name
				if tc.Function != nil && tc.Function.Name != "" {
					name = tc.Function.Name
				}
				if tc.Type == "function" && name != "" {
					oa["tool_choice"] = map[string]any{"type": "function", "function": map[string]any{"name": name}}
				}
			}
		}
	}
	return oa, nil
}

func responsesItemToMessage(raw json.RawMessage) (map[string]any, error) {
	var item struct {
		Type      string          `json:"type"`
		Role      string          `json:"role"`
		Content   json.RawMessage `json:"content"`
		CallID    string          `json:"call_id"`
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Output    json.RawMessage `json:"output"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		return nil, fmt.Errorf("invalid input item")
	}
	switch item.Type {
	case "function_call_output":
		return map[string]any{"role": "tool", "tool_call_id": item.CallID, "content": responsesRawText(item.Output)}, nil
	case "function_call":
		args := strings.TrimSpace(string(item.Arguments))
		var s string
		if json.Unmarshal(item.Arguments, &s) == nil {
			args = s
		}
		if args == "" || args == "null" {
			args = "{}"
		}
		callID := item.CallID
		if callID == "" {
			callID = "call_" + randomToken(8)
		}
		return map[string]any{
			"role": "assistant",
			"tool_calls": []any{map[string]any{
				"id": callID, "type": "function",
				"function": map[string]any{"name": item.Name, "arguments": args},
			}},
		}, nil
	case "", "message":
		role := item.Role
		if role == "" {
			role = "user"
		}
		if role == "developer" {
			role = "system"
		}
		return map[string]any{"role": role, "content": responsesContent(item.Content)}, nil
	default:
		return nil, nil
	}
}

// responsesContent converts a Responses content field (string or part list) to
// a chat message content value.
func responsesContent(raw json.RawMessage) any {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || string(t) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(t, &s) == nil {
		return s
	}
	var parts []struct {
		Type     string          `json:"type"`
		Text     string          `json:"text"`
		ImageURL json.RawMessage `json:"image_url"`
	}
	if json.Unmarshal(t, &parts) != nil {
		return ""
	}
	var texts []string
	var rich []map[string]any
	onlyText := true
	for _, p := range parts {
		switch p.Type {
		case "input_text", "output_text", "text", "":
			texts = append(texts, p.Text)
			rich = append(rich, map[string]any{"type": "text", "text": p.Text})
		case "input_image":
			onlyText = false
			urlStr := ""
			var str string
			if json.Unmarshal(p.ImageURL, &str) == nil {
				urlStr = str
			} else {
				var obj struct {
					URL string `json:"url"`
				}
				if json.Unmarshal(p.ImageURL, &obj) == nil {
					urlStr = obj.URL
				}
			}
			rich = append(rich, map[string]any{"type": "image_url", "image_url": map[string]any{"url": urlStr}})
		}
	}
	if onlyText {
		return strings.Join(texts, "\n")
	}
	return rich
}

func responsesRawText(raw json.RawMessage) string {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || string(t) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(t, &s) == nil {
		return s
	}
	if content := responsesContent(t); content != nil {
		if s, ok := content.(string); ok {
			return s
		}
		b, _ := json.Marshal(content)
		return string(b)
	}
	return string(t)
}

type chatToolCall struct {
	id   string
	name string
	args string
}

func parseChatToolCalls(raw json.RawMessage) []chatToolCall {
	if len(raw) == 0 {
		return nil
	}
	var list []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	}
	if json.Unmarshal(raw, &list) != nil {
		return nil
	}
	out := make([]chatToolCall, 0, len(list))
	for _, c := range list {
		out = append(out, chatToolCall{id: c.ID, name: c.Function.Name, args: c.Function.Arguments})
	}
	return out
}

// responsesWriter collects or translates the gateway response into the OpenAI
// Responses format.
type responsesWriter struct {
	w          http.ResponseWriter
	reqModel   string
	wantStream bool
	status     int

	buf bytes.Buffer

	started   bool
	lineBuf   bytes.Buffer
	respID    string
	model     string
	created   int64
	seq       int
	itemOpen  bool
	itemID    string
	outputIdx int
	text      strings.Builder
	tools     map[int]*respToolAcc
	toolOrder []int
	usage     *llm.Usage
	streamErr string
	errCode   string
	finalSent bool
}

type respToolAcc struct {
	id, name string
	args     strings.Builder
}

func newResponsesWriter(w http.ResponseWriter, reqModel string, stream bool) *responsesWriter {
	return &responsesWriter{w: w, reqModel: reqModel, wantStream: stream, tools: map[int]*respToolAcc{}}
}

func (rw *responsesWriter) Header() http.Header  { return rw.w.Header() }
func (rw *responsesWriter) WriteHeader(code int) { rw.status = code }
func (rw *responsesWriter) Flush() {
	if f, ok := rw.w.(http.Flusher); ok {
		f.Flush()
	}
}

func (rw *responsesWriter) Write(p []byte) (int, error) {
	if rw.status == 0 {
		rw.status = http.StatusOK
	}
	if rw.status >= 400 || !rw.wantStream {
		return rw.buf.Write(p)
	}
	if !rw.started {
		rw.startStream()
	}
	rw.lineBuf.Write(p)
	for {
		line, err := rw.lineBuf.ReadString('\n')
		if err != nil {
			rw.lineBuf.Reset()
			rw.lineBuf.WriteString(line)
			break
		}
		rw.handleLine(strings.TrimSpace(line))
	}
	return len(p), nil
}

func (rw *responsesWriter) startStream() {
	rw.started = true
	rw.model = rw.Header().Get("X-Gateway-Model")
	if rw.model == "" {
		rw.model = rw.reqModel
	}
	rw.respID = "resp_" + randomToken(12)
	rw.created = time.Now().Unix()
	h := rw.w.Header()
	h.Del("Content-Length")
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	rw.w.WriteHeader(http.StatusOK)
	rw.emit("response.created", map[string]any{
		"response": rw.responseObject("in_progress", []any{}, rw.usageMap()),
	})
}

func (rw *responsesWriter) handleLine(line string) {
	data, ok := strings.CutPrefix(line, "data:")
	if !ok {
		return
	}
	data = strings.TrimSpace(data)
	if data == "" {
		return
	}
	if data == "[DONE]" {
		rw.finalizeStream()
		return
	}
	var chunk struct {
		Choices []llm.Choice `json:"choices"`
		Usage   *llm.Usage   `json:"usage"`
		Error   *struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(data), &chunk) != nil {
		return
	}
	if chunk.Error != nil && chunk.Error.Message != "" {
		// A gateway error event (for example output_blocked) fails the response.
		rw.streamErr = chunk.Error.Message
		rw.errCode = chunk.Error.Code
		return
	}
	if chunk.Usage != nil && chunk.Usage.TotalTokens > 0 {
		rw.usage = chunk.Usage
	}
	if len(chunk.Choices) == 0 {
		return
	}
	c := chunk.Choices[0]
	if c.Delta == nil {
		return
	}
	if text := c.Delta.Text(); text != "" {
		rw.ensureItem()
		rw.text.WriteString(text)
		rw.emit("response.output_text.delta", map[string]any{
			"item_id": rw.itemID, "output_index": rw.outputIdx, "content_index": 0, "delta": text,
		})
	}
	if len(c.Delta.ToolCalls) > 0 {
		var calls []struct {
			Index    int    `json:"index"`
			ID       string `json:"id"`
			Function struct {
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"function"`
		}
		if json.Unmarshal(c.Delta.ToolCalls, &calls) == nil {
			for _, tc := range calls {
				acc := rw.tools[tc.Index]
				if acc == nil {
					acc = &respToolAcc{}
					rw.tools[tc.Index] = acc
					rw.toolOrder = append(rw.toolOrder, tc.Index)
				}
				if tc.ID != "" {
					acc.id = tc.ID
				}
				if tc.Function.Name != "" {
					acc.name = tc.Function.Name
				}
				acc.args.WriteString(tc.Function.Arguments)
			}
		}
	}
}

func (rw *responsesWriter) ensureItem() {
	if rw.itemOpen {
		return
	}
	rw.itemOpen = true
	rw.itemID = "msg_" + randomToken(8)
	rw.emit("response.output_item.added", map[string]any{
		"output_index": rw.outputIdx,
		"item": map[string]any{
			"id": rw.itemID, "type": "message", "status": "in_progress", "role": "assistant", "content": []any{},
		},
	})
	rw.emit("response.content_part.added", map[string]any{
		"item_id": rw.itemID, "output_index": rw.outputIdx, "content_index": 0,
		"part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}},
	})
}

func (rw *responsesWriter) finalizeStream() {
	if rw.finalSent {
		return
	}
	rw.finalSent = true
	var output []any
	if rw.itemOpen {
		full := rw.text.String()
		part := map[string]any{"type": "output_text", "text": full, "annotations": []any{}}
		rw.emit("response.output_text.done", map[string]any{
			"item_id": rw.itemID, "output_index": rw.outputIdx, "content_index": 0, "text": full,
		})
		rw.emit("response.content_part.done", map[string]any{
			"item_id": rw.itemID, "output_index": rw.outputIdx, "content_index": 0, "part": part,
		})
		item := map[string]any{
			"id": rw.itemID, "type": "message", "status": "completed", "role": "assistant", "content": []any{part},
		}
		rw.emit("response.output_item.done", map[string]any{"output_index": rw.outputIdx, "item": item})
		output = append(output, item)
		rw.outputIdx++
	}
	for _, idx := range rw.toolOrder {
		acc := rw.tools[idx]
		if acc == nil {
			continue
		}
		callID := acc.id
		if callID == "" {
			callID = "call_" + randomToken(8)
		}
		itemID := "fc_" + randomToken(8)
		args := acc.args.String()
		rw.emit("response.output_item.added", map[string]any{
			"output_index": rw.outputIdx,
			"item": map[string]any{
				"id": itemID, "type": "function_call", "status": "in_progress",
				"call_id": callID, "name": acc.name, "arguments": "",
			},
		})
		rw.emit("response.function_call_arguments.done", map[string]any{
			"item_id": itemID, "output_index": rw.outputIdx, "name": acc.name, "arguments": args,
		})
		item := map[string]any{
			"id": itemID, "type": "function_call", "status": "completed",
			"call_id": callID, "name": acc.name, "arguments": args,
		}
		rw.emit("response.output_item.done", map[string]any{"output_index": rw.outputIdx, "item": item})
		output = append(output, item)
		rw.outputIdx++
	}
	if rw.streamErr != "" {
		failed := rw.responseObject("failed", output, rw.usageMap())
		failed["error"] = map[string]any{"code": rw.errCode, "message": rw.streamErr}
		rw.emit("response.failed", map[string]any{"response": failed})
		return
	}
	rw.emit("response.completed", map[string]any{
		"response": rw.responseObject("completed", output, rw.usageMap()),
	})
}

func (rw *responsesWriter) usageMap() map[string]any {
	in, out := 0, 0
	if rw.usage != nil {
		in, out = rw.usage.PromptTokens, rw.usage.CompletionTokens
	}
	return map[string]any{
		"input_tokens":          in,
		"output_tokens":         out,
		"total_tokens":          in + out,
		"input_tokens_details":  map[string]any{"cached_tokens": 0},
		"output_tokens_details": map[string]any{"reasoning_tokens": 0},
	}
}

func (rw *responsesWriter) responseObject(status string, output []any, usage map[string]any) map[string]any {
	if output == nil {
		output = []any{}
	}
	return map[string]any{
		"id": rw.respID, "object": "response", "created_at": rw.created,
		"status": status, "model": rw.model, "output": output, "usage": usage,
	}
}

func (rw *responsesWriter) emit(name string, payload map[string]any) {
	payload["type"] = name
	payload["sequence_number"] = rw.seq
	rw.seq++
	b, _ := json.Marshal(payload)
	_, _ = fmt.Fprintf(rw.w, "event: %s\ndata: %s\n\n", name, b)
	rw.Flush()
}

// finish runs after the gateway pipeline returns and writes the response.
func (rw *responsesWriter) finish() {
	if rw.status == 0 {
		rw.status = http.StatusOK
	}
	if rw.status >= 400 {
		msg := "upstream request failed"
		code := ""
		var env llm.ErrorResponse
		if json.Unmarshal(rw.buf.Bytes(), &env) == nil && env.Error.Message != "" {
			msg = env.Error.Message
			code = env.Error.Code
		}
		rw.w.Header().Set("Content-Type", "application/json")
		rw.w.WriteHeader(rw.status)
		_ = json.NewEncoder(rw.w).Encode(map[string]any{
			"error": map[string]any{"message": msg, "type": errorTypeForStatus(rw.status), "code": code},
		})
		return
	}
	if rw.wantStream {
		if !rw.started {
			rw.startStream()
		}
		rw.finalizeStream()
		return
	}

	var resp llm.ChatResponse
	if err := json.Unmarshal(rw.buf.Bytes(), &resp); err != nil {
		writeError(rw.w, http.StatusBadGateway, "bad_gateway", "server_error", "cannot decode gateway response")
		return
	}
	rw.respID = "resp_" + randomToken(12)
	rw.created = time.Now().Unix()
	if resp.Created > 0 {
		rw.created = resp.Created
	}
	rw.model = rw.Header().Get("X-Gateway-Model")
	if rw.model == "" {
		rw.model = resp.Model
	}
	if rw.model == "" {
		rw.model = rw.reqModel
	}
	var output []any
	for i := range resp.Choices {
		msg := resp.Choices[i].Message
		if msg == nil {
			continue
		}
		text := msg.Text()
		calls := parseChatToolCalls(msg.ToolCalls)
		if text != "" || len(calls) == 0 {
			output = append(output, map[string]any{
				"id": "msg_" + randomToken(8), "type": "message", "status": "completed", "role": "assistant",
				"content": []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}},
			})
		}
		for _, tc := range calls {
			callID := tc.id
			if callID == "" {
				callID = "call_" + randomToken(8)
			}
			output = append(output, map[string]any{
				"id": "fc_" + randomToken(8), "type": "function_call", "status": "completed",
				"call_id": callID, "name": tc.name, "arguments": tc.args,
			})
		}
	}
	rw.usage = resp.Usage
	rw.w.Header().Set("Content-Type", "application/json")
	rw.w.WriteHeader(rw.status)
	_ = json.NewEncoder(rw.w).Encode(rw.responseObject("completed", output, rw.usageMap()))
}
