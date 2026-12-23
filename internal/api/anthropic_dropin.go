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

// anthropicMessages is the drop-in POST /anthropic/v1/messages endpoint. It
// converts an Anthropic Messages request to the OpenAI format the gateway
// speaks, runs the normal pipeline (auth, guardrails, cache, cost), and
// converts the response or SSE stream back to the Anthropic format.
func (a *API) anthropicMessages(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, a.cfg.Server.MaxBodyBytes+1))
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", "cannot read request body")
		return
	}
	if int64(len(body)) > a.cfg.Server.MaxBodyBytes {
		writeAnthropicError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body is too large")
		return
	}
	var in anthropicIn
	if err := json.Unmarshal(body, &in); err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", "request body is not valid JSON: "+err.Error())
		return
	}
	if len(in.Messages) == 0 {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", "messages must contain at least one message")
		return
	}
	oa, err := toOpenAIRequest(&in)
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	payload, err := json.Marshal(oa)
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", "cannot encode request")
		return
	}

	sub := r.Clone(r.Context())
	sub.Method = http.MethodPost
	sub.URL = &url.URL{Path: "/v1/chat/completions"}
	sub.Body = io.NopCloser(bytes.NewReader(payload))
	sub.ContentLength = int64(len(payload))
	sub.Header.Set("Content-Type", "application/json")

	tw := newAnthropicWriter(w, in.Model, in.Stream)
	a.gw.ChatCompletions(tw, sub)
	tw.finish()
}

type anthropicIn struct {
	Model         string          `json:"model"`
	MaxTokens     int             `json:"max_tokens"`
	System        json.RawMessage `json:"system"`
	Messages      []anthropicMsg  `json:"messages"`
	Temperature   *float64        `json:"temperature"`
	TopP          *float64        `json:"top_p"`
	StopSequences []string        `json:"stop_sequences"`
	Stream        bool            `json:"stream"`
	Tools         []anthropicTool `json:"tools"`
	ToolChoice    json.RawMessage `json:"tool_choice"`
}

type anthropicMsg struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type anthropicTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type anthropicBlock struct {
	Type   string `json:"type"`
	Text   string `json:"text"`
	Source *struct {
		Type      string `json:"type"`
		MediaType string `json:"media_type"`
		Data      string `json:"data"`
		URL       string `json:"url"`
	} `json:"source"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
}

func (m anthropicMsg) blocks() ([]anthropicBlock, error) {
	if len(m.Content) == 0 || string(m.Content) == "null" {
		return nil, nil
	}
	var s string
	if err := json.Unmarshal(m.Content, &s); err == nil {
		return []anthropicBlock{{Type: "text", Text: s}}, nil
	}
	var blocks []anthropicBlock
	if err := json.Unmarshal(m.Content, &blocks); err != nil {
		return nil, fmt.Errorf("message content must be a string or a list of blocks")
	}
	return blocks, nil
}

func antRawText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var blocks []anthropicBlock
	if err := json.Unmarshal(raw, &blocks); err == nil {
		var b strings.Builder
		for _, blk := range blocks {
			if blk.Type == "text" {
				b.WriteString(blk.Text)
			}
		}
		return b.String()
	}
	return string(raw)
}

func toOpenAIRequest(in *anthropicIn) (map[string]any, error) {
	oa := map[string]any{"model": in.Model}
	if in.Stream {
		oa["stream"] = true
	}
	if in.MaxTokens > 0 {
		oa["max_tokens"] = in.MaxTokens
	}
	if in.Temperature != nil {
		oa["temperature"] = *in.Temperature
	}
	if in.TopP != nil {
		oa["top_p"] = *in.TopP
	}
	if len(in.StopSequences) > 0 {
		oa["stop"] = in.StopSequences
	}

	var msgs []map[string]any
	if sys := antRawText(in.System); sys != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": sys})
	}

	for _, m := range in.Messages {
		blocks, err := m.blocks()
		if err != nil {
			return nil, err
		}
		switch m.Role {
		case "assistant":
			var textParts []string
			var parts []map[string]any
			var toolCalls []map[string]any
			onlyText := true
			for _, b := range blocks {
				switch b.Type {
				case "text":
					if b.Text != "" {
						textParts = append(textParts, b.Text)
						parts = append(parts, map[string]any{"type": "text", "text": b.Text})
					}
				case "tool_use":
					args := strings.TrimSpace(string(b.Input))
					if args == "" {
						args = "{}"
					}
					toolCalls = append(toolCalls, map[string]any{
						"id":   b.ID,
						"type": "function",
						"function": map[string]any{
							"name":      b.Name,
							"arguments": args,
						},
					})
				default:
					onlyText = false
					parts = append(parts, map[string]any{"type": b.Type})
				}
			}
			msg := map[string]any{"role": "assistant"}
			if len(toolCalls) > 0 {
				msg["tool_calls"] = toolCalls
			}
			if len(parts) > 0 {
				if onlyText {
					msg["content"] = strings.Join(textParts, "\n")
				} else {
					msg["content"] = parts
				}
			} else if len(toolCalls) == 0 {
				msg["content"] = ""
			}
			msgs = append(msgs, msg)
		default: // user
			var toolMsgs []map[string]any
			var textParts []string
			var parts []map[string]any
			onlyText := true
			for _, b := range blocks {
				switch b.Type {
				case "text":
					if b.Text != "" {
						textParts = append(textParts, b.Text)
						parts = append(parts, map[string]any{"type": "text", "text": b.Text})
					}
				case "image":
					if b.Source == nil {
						continue
					}
					onlyText = false
					var imgURL string
					if b.Source.Type == "base64" {
						imgURL = "data:" + b.Source.MediaType + ";base64," + b.Source.Data
					} else {
						imgURL = b.Source.URL
					}
					parts = append(parts, map[string]any{
						"type":      "image_url",
						"image_url": map[string]any{"url": imgURL},
					})
				case "tool_result":
					toolMsgs = append(toolMsgs, map[string]any{
						"role":         "tool",
						"tool_call_id": b.ToolUseID,
						"content":      antRawText(b.Content),
					})
				}
			}
			msgs = append(msgs, toolMsgs...)
			if len(parts) > 0 {
				content := any(nil)
				if onlyText {
					content = strings.Join(textParts, "\n")
				} else {
					content = parts
				}
				msgs = append(msgs, map[string]any{"role": "user", "content": content})
			}
		}
	}
	oa["messages"] = msgs

	if len(in.Tools) > 0 {
		var tools []map[string]any
		for _, t := range in.Tools {
			schema := t.InputSchema
			if len(schema) == 0 || string(schema) == "null" {
				schema = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			tools = append(tools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        t.Name,
					"description": t.Description,
					"parameters":  schema,
				},
			})
		}
		oa["tools"] = tools
	}
	if len(in.ToolChoice) > 0 {
		var tc struct {
			Type string `json:"type"`
			Name string `json:"name"`
		}
		if json.Unmarshal(in.ToolChoice, &tc) == nil {
			switch tc.Type {
			case "auto":
				oa["tool_choice"] = "auto"
			case "any":
				oa["tool_choice"] = "required"
			case "none":
				oa["tool_choice"] = "none"
			case "tool":
				if tc.Name != "" {
					oa["tool_choice"] = map[string]any{
						"type":     "function",
						"function": map[string]any{"name": tc.Name},
					}
				}
			}
		}
	}
	return oa, nil
}

// anthropicWriter collects or translates the gateway response and writes it in
// the Anthropic Messages format.
type anthropicWriter struct {
	w          http.ResponseWriter
	reqModel   string
	wantStream bool
	status     int

	buf bytes.Buffer // non-stream body or error body

	// streaming state
	started      bool
	streaming    bool
	id           string
	model        string
	lineBuf      bytes.Buffer
	nextBlock    int
	textBlock    int
	openBlocks   map[int]bool
	toolBlocks   map[int]int
	finishReason string
	usage        llm.Usage
	sawUsage     bool
	finalSent    bool
}

func newAnthropicWriter(w http.ResponseWriter, reqModel string, stream bool) *anthropicWriter {
	return &anthropicWriter{
		w:          w,
		reqModel:   reqModel,
		wantStream: stream,
		textBlock:  -1,
		openBlocks: map[int]bool{},
		toolBlocks: map[int]int{},
	}
}

func (a *anthropicWriter) Header() http.Header { return a.w.Header() }

func (a *anthropicWriter) WriteHeader(code int) { a.status = code }

func (a *anthropicWriter) Flush() {
	if f, ok := a.w.(http.Flusher); ok {
		f.Flush()
	}
}

func (a *anthropicWriter) Write(p []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	if a.status >= 400 {
		return a.buf.Write(p)
	}
	if !a.wantStream {
		return a.buf.Write(p)
	}
	if !a.started {
		a.startStream()
	}
	a.lineBuf.Write(p)
	for {
		line, err := a.lineBuf.ReadString('\n')
		if err != nil {
			// Keep the partial line in the buffer.
			a.lineBuf.Reset()
			a.lineBuf.WriteString(line)
			break
		}
		a.handleSSELine(strings.TrimSpace(line))
	}
	return len(p), nil
}

func (a *anthropicWriter) startStream() {
	a.started = true
	a.streaming = true
	if a.id == "" {
		a.id = fmt.Sprintf("msg_%d", time.Now().UnixNano())
	}
	a.model = a.Header().Get("X-Gateway-Model")
	if a.model == "" {
		a.model = a.reqModel
	}
	h := a.w.Header()
	h.Del("Content-Length")
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	a.w.WriteHeader(http.StatusOK)
	a.writeEvent("message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id":            a.id,
			"type":          "message",
			"role":          "assistant",
			"model":         a.model,
			"content":       []any{},
			"stop_reason":   nil,
			"stop_sequence": nil,
			"usage":         map[string]any{"input_tokens": 0, "output_tokens": 0},
		},
	})
}

func (a *anthropicWriter) handleSSELine(line string) {
	data, ok := strings.CutPrefix(line, "data:")
	if !ok {
		return
	}
	data = strings.TrimSpace(data)
	if data == "" {
		return
	}
	if data == "[DONE]" {
		a.finishStream()
		return
	}
	var chunk struct {
		Choices []struct {
			Delta struct {
				Content   string `json:"content"`
				ToolCalls []struct {
					Index    int    `json:"index"`
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"delta"`
			FinishReason *string `json:"finish_reason"`
		} `json:"choices"`
		Usage *llm.Usage `json:"usage"`
	}
	if err := json.Unmarshal([]byte(data), &chunk); err != nil {
		return
	}
	if chunk.Usage != nil {
		a.usage = *chunk.Usage
		a.sawUsage = true
	}
	if len(chunk.Choices) == 0 {
		return
	}
	c := chunk.Choices[0]
	if c.Delta.Content != "" {
		a.ensureTextBlock()
		a.writeEvent("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": a.textBlock,
			"delta": map[string]any{"type": "text_delta", "text": c.Delta.Content},
		})
	}
	for _, tc := range c.Delta.ToolCalls {
		blockIdx, ok := a.toolBlocks[tc.Index]
		if !ok {
			a.closeTextBlock()
			blockIdx = a.nextBlock
			a.nextBlock++
			a.toolBlocks[tc.Index] = blockIdx
			a.openBlocks[blockIdx] = true
			a.writeEvent("content_block_start", map[string]any{
				"type":  "content_block_start",
				"index": blockIdx,
				"content_block": map[string]any{
					"type":  "tool_use",
					"id":    tc.ID,
					"name":  tc.Function.Name,
					"input": map[string]any{},
				},
			})
		}
		if tc.Function.Arguments != "" {
			a.writeEvent("content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": blockIdx,
				"delta": map[string]any{"type": "input_json_delta", "partial_json": tc.Function.Arguments},
			})
		}
	}
	if c.FinishReason != nil && *c.FinishReason != "" {
		a.finishReason = *c.FinishReason
	}
}

func (a *anthropicWriter) ensureTextBlock() {
	if a.textBlock >= 0 {
		return
	}
	a.textBlock = a.nextBlock
	a.nextBlock++
	a.openBlocks[a.textBlock] = true
	a.writeEvent("content_block_start", map[string]any{
		"type":          "content_block_start",
		"index":         a.textBlock,
		"content_block": map[string]any{"type": "text", "text": ""},
	})
}

func (a *anthropicWriter) closeTextBlock() {
	if a.textBlock < 0 {
		return
	}
	a.writeEvent("content_block_stop", map[string]any{"type": "content_block_stop", "index": a.textBlock})
	delete(a.openBlocks, a.textBlock)
	a.textBlock = -1
}

func (a *anthropicWriter) finishStream() {
	if a.finalSent {
		return
	}
	a.finalSent = true
	a.closeTextBlock()
	for idx := 0; idx < a.nextBlock; idx++ {
		if a.openBlocks[idx] {
			a.writeEvent("content_block_stop", map[string]any{"type": "content_block_stop", "index": idx})
			delete(a.openBlocks, idx)
		}
	}
	stop := mapOpenAIToAnthropicStop(a.finishReason)
	if stop == "end_turn" && len(a.toolBlocks) > 0 && a.finishReason == "" {
		stop = "tool_use"
	}
	a.writeEvent("message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": a.usage.CompletionTokens},
	})
	a.writeEvent("message_stop", map[string]any{"type": "message_stop"})
}

func (a *anthropicWriter) writeEvent(name string, payload any) {
	b, _ := json.Marshal(payload)
	_, _ = fmt.Fprintf(a.w, "event: %s\ndata: %s\n\n", name, b)
	a.Flush()
}

// finish runs after the gateway pipeline returns and writes the response.
func (a *anthropicWriter) finish() {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	if a.status >= 400 {
		msg := "upstream request failed"
		var env llm.ErrorResponse
		if json.Unmarshal(a.buf.Bytes(), &env) == nil && env.Error.Message != "" {
			msg = env.Error.Message
		}
		a.w.Header().Set("Content-Type", "application/json")
		a.w.WriteHeader(a.status)
		_ = json.NewEncoder(a.w).Encode(map[string]any{
			"type":  "error",
			"error": map[string]any{"type": errorTypeForStatus(a.status), "message": msg},
		})
		return
	}
	if a.wantStream {
		if !a.started {
			a.startStream()
		}
		a.finishStream()
		return
	}

	var resp llm.ChatResponse
	if err := json.Unmarshal(a.buf.Bytes(), &resp); err != nil {
		http.Error(a.w, "cannot decode gateway response", http.StatusBadGateway)
		return
	}
	model := resp.Model
	if h := a.Header().Get("X-Gateway-Model"); h != "" {
		model = h
	}
	if model == "" {
		model = a.reqModel
	}
	id := resp.ID
	if id == "" {
		id = fmt.Sprintf("msg_%d", time.Now().UnixNano())
	}
	var content []map[string]any
	stopReason := "end_turn"
	for i := range resp.Choices {
		ch := resp.Choices[i]
		if ch.Message != nil {
			if text := ch.Message.Text(); text != "" {
				content = append(content, map[string]any{"type": "text", "text": text})
			}
			if len(ch.Message.ToolCalls) > 0 {
				var calls []struct {
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				}
				if json.Unmarshal(ch.Message.ToolCalls, &calls) == nil {
					for _, call := range calls {
						input := json.RawMessage(call.Function.Arguments)
						if len(input) == 0 || !json.Valid(input) {
							input = json.RawMessage(`{}`)
						}
						content = append(content, map[string]any{
							"type":  "tool_use",
							"id":    call.ID,
							"name":  call.Function.Name,
							"input": input,
						})
					}
				}
			}
		}
		if ch.FinishReason != nil && *ch.FinishReason != "" {
			stopReason = mapOpenAIToAnthropicStop(*ch.FinishReason)
		}
	}
	if content == nil {
		content = []map[string]any{}
	}
	inTok, outTok := 0, 0
	if resp.Usage != nil {
		inTok, outTok = resp.Usage.PromptTokens, resp.Usage.CompletionTokens
	}
	a.w.Header().Set("Content-Type", "application/json")
	a.w.WriteHeader(a.status)
	_ = json.NewEncoder(a.w).Encode(map[string]any{
		"id":            id,
		"type":          "message",
		"role":          "assistant",
		"model":         model,
		"content":       content,
		"stop_reason":   stopReason,
		"stop_sequence": nil,
		"usage":         map[string]any{"input_tokens": inTok, "output_tokens": outTok},
	})
}

func mapOpenAIToAnthropicStop(reason string) string {
	switch reason {
	case "length":
		return "max_tokens"
	case "tool_calls", "function_call":
		return "tool_use"
	default:
		return "end_turn"
	}
}

func errorTypeForStatus(status int) string {
	switch {
	case status == http.StatusUnauthorized:
		return "authentication_error"
	case status == http.StatusForbidden:
		return "permission_error"
	case status == http.StatusTooManyRequests:
		return "rate_limit_error"
	case status == http.StatusPaymentRequired:
		return "billing_error"
	case status >= 500:
		return "api_error"
	default:
		return "invalid_request_error"
	}
}

func writeAnthropicError(w http.ResponseWriter, status int, kind, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type":  "error",
		"error": map[string]any{"type": kind, "message": msg},
	})
}
