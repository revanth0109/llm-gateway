package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/revanth0109/llm-gateway/internal/llm"
)

// AnthropicConfig configures a provider that calls the Anthropic Messages API.
type AnthropicConfig struct {
	Name    string
	BaseURL string
	APIKey  string
	Timeout time.Duration
	Headers map[string]string
	Version string
}

type Anthropic struct {
	cfg    AnthropicConfig
	client *http.Client
}

func NewAnthropic(cfg AnthropicConfig) *Anthropic {
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://api.anthropic.com"
	}
	if cfg.Version == "" {
		cfg.Version = "2023-06-01"
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 120 * time.Second
	}
	return &Anthropic{
		cfg: cfg,
		client: &http.Client{
			Timeout: cfg.Timeout,
			Transport: &http.Transport{
				MaxIdleConns:        100,
				MaxIdleConnsPerHost: 20,
				IdleConnTimeout:     90 * time.Second,
			},
		},
	}
}

type anthropicRequest struct {
	Model         string             `json:"model"`
	MaxTokens     int                `json:"max_tokens"`
	System        string             `json:"system,omitempty"`
	Messages      []anthropicMessage `json:"messages"`
	Temperature   *float64           `json:"temperature,omitempty"`
	TopP          *float64           `json:"top_p,omitempty"`
	StopSequences []string           `json:"stop_sequences,omitempty"`
	Stream        bool               `json:"stream,omitempty"`
	Tools         []anthropicTool    `json:"tools,omitempty"`
	ToolChoice    any                `json:"tool_choice,omitempty"`
}

type anthropicMessage struct {
	Role    string           `json:"role"`
	Content []anthropicBlock `json:"content"`
}

type anthropicBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
	// image
	Source *anthropicSource `json:"source,omitempty"`
	// tool_use
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`
	// tool_result
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"`
}

type anthropicSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
}

type anthropicTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

func (p *Anthropic) buildRequest(req *llm.ChatRequest, model string) (*anthropicRequest, error) {
	out := &anthropicRequest{
		Model:         model,
		MaxTokens:     req.MaxOutputTokens(),
		Temperature:   req.Temperature,
		TopP:          req.TopP,
		StopSequences: parseStopSequences(req.Stop),
		Stream:        req.Stream,
	}
	if out.MaxTokens <= 0 {
		out.MaxTokens = 1024
	}

	var system []string
	addMessage := func(role string, blocks []anthropicBlock) {
		if len(blocks) == 0 {
			return
		}
		if n := len(out.Messages); n > 0 && out.Messages[n-1].Role == role {
			out.Messages[n-1].Content = append(out.Messages[n-1].Content, blocks...)
			return
		}
		out.Messages = append(out.Messages, anthropicMessage{Role: role, Content: blocks})
	}

	for _, m := range req.Messages {
		switch m.Role {
		case "system", "developer":
			if t := m.Text(); t != "" {
				system = append(system, t)
			}
			continue
		case "tool":
			addMessage("user", []anthropicBlock{{
				Type:      "tool_result",
				ToolUseID: m.ToolCallID,
				Content:   mustRawText(m.Text()),
			}})
			continue
		}

		parts, err := parseContentParts(m)
		if err != nil {
			return nil, &Error{Provider: p.cfg.Name, Status: http.StatusBadRequest, Message: err.Error()}
		}
		var blocks []anthropicBlock
		for _, part := range parts {
			switch part.Type {
			case "text":
				if part.Text != "" {
					blocks = append(blocks, anthropicBlock{Type: "text", Text: part.Text})
				}
			case "image_url":
				if part.ImageURL == nil || part.ImageURL.URL == "" {
					return nil, &Error{Provider: p.cfg.Name, Status: http.StatusBadRequest, Message: "image_url part has no url"}
				}
				if mime, data, ok := parseDataURL(part.ImageURL.URL); ok {
					blocks = append(blocks, anthropicBlock{Type: "image", Source: &anthropicSource{
						Type: "base64", MediaType: mime, Data: data,
					}})
				} else {
					blocks = append(blocks, anthropicBlock{Type: "image", Source: &anthropicSource{
						Type: "url", URL: part.ImageURL.URL,
					}})
				}
			default:
				return nil, &Error{Provider: p.cfg.Name, Status: http.StatusBadRequest,
					Message: fmt.Sprintf("unsupported content part type %q", part.Type)}
			}
		}
		if len(m.ToolCalls) > 0 {
			var calls []openAIToolCall
			if err := json.Unmarshal(m.ToolCalls, &calls); err != nil {
				return nil, &Error{Provider: p.cfg.Name, Status: http.StatusBadRequest, Message: "tool_calls: " + err.Error()}
			}
			for _, call := range calls {
				args := strings.TrimSpace(call.Function.Arguments)
				if args == "" {
					args = "{}"
				}
				if !json.Valid([]byte(args)) {
					return nil, &Error{Provider: p.cfg.Name, Status: http.StatusBadRequest,
						Message: fmt.Sprintf("tool call %q has invalid JSON arguments", call.Function.Name)}
				}
				blocks = append(blocks, anthropicBlock{
					Type: "tool_use", ID: call.ID, Name: call.Function.Name, Input: json.RawMessage(args),
				})
			}
		}
		addMessage(m.Role, blocks)
	}
	out.System = strings.Join(system, "\n\n")

	tools, err := parseToolDefs(req.Tools)
	if err != nil {
		return nil, &Error{Provider: p.cfg.Name, Status: http.StatusBadRequest, Message: err.Error()}
	}
	for _, t := range tools {
		schema := t.Function.Parameters
		if len(schema) == 0 || string(schema) == "null" {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		out.Tools = append(out.Tools, anthropicTool{
			Name: t.Function.Name, Description: t.Function.Description, InputSchema: schema,
		})
	}
	if mode, name, ok := parseOpenAIToolChoice(req.ToolChoice); ok {
		switch mode {
		case "auto":
			out.ToolChoice = map[string]any{"type": "auto"}
		case "none":
			out.ToolChoice = map[string]any{"type": "none"}
		case "required":
			out.ToolChoice = map[string]any{"type": "any"}
		case "tool":
			out.ToolChoice = map[string]any{"type": "tool", "name": name}
		}
	}
	return out, nil
}

func mustRawText(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

func (p *Anthropic) Do(ctx context.Context, req *llm.ChatRequest, model string) (*Result, error) {
	body, err := p.buildRequest(req, model)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, &Error{Provider: p.cfg.Name, Message: "encode request", Err: err}
	}

	base := strings.TrimRight(p.cfg.BaseURL, "/")
	if !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/messages", bytes.NewReader(payload))
	if err != nil {
		return nil, &Error{Provider: p.cfg.Name, Err: err}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("anthropic-version", p.cfg.Version)
	if p.cfg.APIKey != "" {
		httpReq.Header.Set("x-api-key", p.cfg.APIKey)
	}
	for k, v := range p.cfg.Headers {
		httpReq.Header.Set(k, v)
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, &Error{Provider: p.cfg.Name, Message: "request failed", Err: err}
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		return nil, &Error{Provider: p.cfg.Name, Status: resp.StatusCode, Message: errorMessage(raw)}
	}

	if body.Stream {
		pr, pw := io.Pipe()
		go func() {
			defer resp.Body.Close()
			defer pw.Close()
			if err := p.translateStream(resp.Body, pw, model); err != nil {
				_ = pw.CloseWithError(err)
			}
		}()
		return &Result{Stream: pr, Model: model, Provider: p.cfg.Name}, nil
	}
	defer resp.Body.Close()

	var out anthropicResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&out); err != nil {
		return nil, &Error{Provider: p.cfg.Name, Message: "decode response", Err: err}
	}
	chat := out.toChat(model)
	return &Result{Response: chat, Usage: chat.Usage, Model: model, Provider: p.cfg.Name}, nil
}

type anthropicResponse struct {
	ID         string           `json:"id"`
	Type       string           `json:"type"`
	Role       string           `json:"role"`
	Model      string           `json:"model"`
	Content    []anthropicBlock `json:"content"`
	StopReason string           `json:"stop_reason"`
	Usage      struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

func (r *anthropicResponse) toChat(model string) *llm.ChatResponse {
	var text strings.Builder
	var calls []openAIToolCall
	for _, blk := range r.Content {
		switch blk.Type {
		case "text":
			text.WriteString(blk.Text)
		case "tool_use":
			calls = append(calls, newOpenAIToolCall(blk.ID, blk.Name, compactJSON(blk.Input)))
		}
	}
	msg := llm.NewTextMessage("assistant", text.String())
	if len(calls) > 0 {
		msg.ToolCalls, _ = json.Marshal(calls)
	}
	finish := mapStopReason(r.StopReason)
	if finish == "stop" && len(calls) > 0 {
		finish = "tool_calls"
	}
	id := r.ID
	if id == "" {
		id = fmt.Sprintf("chatcmpl-anthropic-%d", time.Now().UnixNano())
	}
	usage := &llm.Usage{
		PromptTokens:     r.Usage.InputTokens,
		CompletionTokens: r.Usage.OutputTokens,
		TotalTokens:      r.Usage.InputTokens + r.Usage.OutputTokens,
	}
	return &llm.ChatResponse{
		ID:      id,
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   model,
		Choices: []llm.Choice{{
			Index:        0,
			Message:      &msg,
			FinishReason: &finish,
		}},
		Usage: usage,
	}
}

// translateStream turns Anthropic SSE events into OpenAI-compatible chunks.
func (p *Anthropic) translateStream(r io.Reader, w io.Writer, model string) error {
	id := fmt.Sprintf("chatcmpl-anthropic-%d", time.Now().UnixNano())
	out := sseChunkWriter{w: w, id: id, model: model, created: time.Now().Unix()}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4<<20)

	inputTokens, outputTokens := 0, 0
	stopReason := ""
	toolByBlock := map[int]int{}
	nextTool := 0
	finalized := false

	finalize := func() error {
		if finalized {
			return nil
		}
		finalized = true
		finish := mapStopReason(stopReason)
		if finish == "stop" && nextTool > 0 {
			finish = "tool_calls"
		}
		if err := out.delta(map[string]any{}, finish); err != nil {
			return err
		}
		if err := out.usage(&llm.Usage{
			PromptTokens:     inputTokens,
			CompletionTokens: outputTokens,
			TotalTokens:      inputTokens + outputTokens,
		}); err != nil {
			return err
		}
		return out.done()
	}

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "" {
			continue
		}
		var ev struct {
			Type    string `json:"type"`
			Index   int    `json:"index"`
			Message *struct {
				ID    string `json:"id"`
				Usage struct {
					InputTokens int `json:"input_tokens"`
				} `json:"usage"`
			} `json:"message"`
			ContentBlock *struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"content_block"`
			Delta *struct {
				Type         string  `json:"type"`
				Text         string  `json:"text"`
				PartialJSON  string  `json:"partial_json"`
				StopReason   string  `json:"stop_reason"`
				StopSequence *string `json:"stop_sequence"`
			} `json:"delta"`
			Usage *struct {
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			continue
		}
		switch ev.Type {
		case "message_start":
			if ev.Message != nil {
				inputTokens = ev.Message.Usage.InputTokens
			}
			if err := out.delta(map[string]any{"role": "assistant", "content": ""}, nil); err != nil {
				return err
			}
		case "content_block_start":
			if ev.ContentBlock != nil && ev.ContentBlock.Type == "tool_use" {
				ti := nextTool
				nextTool++
				toolByBlock[ev.Index] = ti
				if err := out.delta(map[string]any{
					"tool_calls": []map[string]any{{
						"index": ti,
						"id":    ev.ContentBlock.ID,
						"type":  "function",
						"function": map[string]any{
							"name":      ev.ContentBlock.Name,
							"arguments": "",
						},
					}},
				}, nil); err != nil {
					return err
				}
			}
		case "content_block_delta":
			if ev.Delta == nil {
				continue
			}
			switch ev.Delta.Type {
			case "text_delta":
				if ev.Delta.Text != "" {
					if err := out.delta(map[string]any{"content": ev.Delta.Text}, nil); err != nil {
						return err
					}
				}
			case "input_json_delta":
				ti, ok := toolByBlock[ev.Index]
				if !ok {
					continue
				}
				if err := out.delta(map[string]any{
					"tool_calls": []map[string]any{{
						"index":    ti,
						"function": map[string]any{"arguments": ev.Delta.PartialJSON},
					}},
				}, nil); err != nil {
					return err
				}
			}
		case "message_delta":
			if ev.Delta != nil && ev.Delta.StopReason != "" {
				stopReason = ev.Delta.StopReason
			}
			if ev.Usage != nil {
				outputTokens = ev.Usage.OutputTokens
			}
		case "message_stop":
			if err := finalize(); err != nil {
				return err
			}
		}
	}
	if err := scanner.Err(); err != nil && !finalized {
		return err
	}
	return finalize()
}

// errorMessage extracts a readable message from an Anthropic or Gemini error
// body, or returns the trimmed body text.
func errorMessage(raw []byte) string {
	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &body) == nil {
		if body.Error.Message != "" {
			return body.Error.Message
		}
		if body.Message != "" {
			return body.Message
		}
	}
	return strings.TrimSpace(string(raw))
}
