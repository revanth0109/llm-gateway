package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/revanth0109/llm-gateway/internal/llm"
)

// GeminiConfig configures a provider that calls the Google Gemini API.
type GeminiConfig struct {
	Name    string
	BaseURL string
	APIKey  string
	Timeout time.Duration
	Headers map[string]string
}

type Gemini struct {
	cfg    GeminiConfig
	client *http.Client
}

func NewGemini(cfg GeminiConfig) *Gemini {
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://generativelanguage.googleapis.com/v1beta"
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 120 * time.Second
	}
	return &Gemini{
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

type geminiRequest struct {
	Contents          []geminiContent         `json:"contents"`
	SystemInstruction *geminiContent          `json:"systemInstruction,omitempty"`
	GenerationConfig  *geminiGenerationConfig `json:"generationConfig,omitempty"`
	Tools             []geminiToolDef         `json:"tools,omitempty"`
	ToolConfig        *geminiToolConfig       `json:"toolConfig,omitempty"`
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text             string                  `json:"text,omitempty"`
	InlineData       *geminiInlineData       `json:"inlineData,omitempty"`
	FileData         *geminiFileData         `json:"fileData,omitempty"`
	FunctionCall     *geminiFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse *geminiFunctionResponse `json:"functionResponse,omitempty"`
}

type geminiInlineData struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

type geminiFileData struct {
	MimeType string `json:"mimeType,omitempty"`
	FileURI  string `json:"fileUri"`
}

type geminiFunctionCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args,omitempty"`
}

type geminiFunctionResponse struct {
	Name     string          `json:"name"`
	Response json.RawMessage `json:"response"`
}

type geminiToolDef struct {
	FunctionDeclarations []geminiFunctionDecl `json:"functionDeclarations"`
}

type geminiFunctionDecl struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type geminiToolConfig struct {
	FunctionCallingConfig geminiCallingConfig `json:"functionCallingConfig"`
}

type geminiCallingConfig struct {
	Mode                 string   `json:"mode,omitempty"`
	AllowedFunctionNames []string `json:"allowedFunctionNames,omitempty"`
}

type geminiGenerationConfig struct {
	Temperature      *float64 `json:"temperature,omitempty"`
	TopP             *float64 `json:"topP,omitempty"`
	MaxOutputTokens  int      `json:"maxOutputTokens,omitempty"`
	StopSequences    []string `json:"stopSequences,omitempty"`
	ResponseMimeType string   `json:"responseMimeType,omitempty"`
}

func (p *Gemini) buildRequest(req *llm.ChatRequest) (*geminiRequest, error) {
	out := &geminiRequest{}
	gc := &geminiGenerationConfig{
		Temperature:     req.Temperature,
		TopP:            req.TopP,
		MaxOutputTokens: req.MaxOutputTokens(),
		StopSequences:   parseStopSequences(req.Stop),
	}
	if len(req.ResponseFormat) > 0 {
		var rf struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(req.ResponseFormat, &rf) == nil && rf.Type == "json_object" {
			gc.ResponseMimeType = "application/json"
		}
	}
	if gc.Temperature != nil || gc.TopP != nil || gc.MaxOutputTokens > 0 ||
		len(gc.StopSequences) > 0 || gc.ResponseMimeType != "" {
		out.GenerationConfig = gc
	}

	var system []geminiPart
	toolNames := map[string]string{} // tool call id -> function name
	addContent := func(role string, parts []geminiPart) {
		if len(parts) == 0 {
			return
		}
		if n := len(out.Contents); n > 0 && out.Contents[n-1].Role == role {
			out.Contents[n-1].Parts = append(out.Contents[n-1].Parts, parts...)
			return
		}
		out.Contents = append(out.Contents, geminiContent{Role: role, Parts: parts})
	}

	for _, m := range req.Messages {
		switch m.Role {
		case "system", "developer":
			if t := m.Text(); t != "" {
				system = append(system, geminiPart{Text: t})
			}
			continue
		case "tool":
			name := m.Name
			if name == "" {
				name = toolNames[m.ToolCallID]
			}
			if name == "" {
				name = "tool"
			}
			resp := json.RawMessage(`{"result":""}`)
			text := m.Text()
			var parsed any
			if json.Unmarshal([]byte(text), &parsed) == nil {
				if _, isObj := parsed.(map[string]any); isObj {
					resp = json.RawMessage(text)
				} else {
					b, _ := json.Marshal(map[string]any{"result": parsed})
					resp = b
				}
			} else {
				b, _ := json.Marshal(map[string]any{"result": text})
				resp = b
			}
			addContent("user", []geminiPart{{FunctionResponse: &geminiFunctionResponse{Name: name, Response: resp}}})
			continue
		}

		parts, err := parseContentParts(m)
		if err != nil {
			return nil, &Error{Provider: p.cfg.Name, Status: http.StatusBadRequest, Message: err.Error()}
		}
		var outParts []geminiPart
		for _, part := range parts {
			switch part.Type {
			case "text":
				if part.Text != "" {
					outParts = append(outParts, geminiPart{Text: part.Text})
				}
			case "image_url":
				if part.ImageURL == nil || part.ImageURL.URL == "" {
					return nil, &Error{Provider: p.cfg.Name, Status: http.StatusBadRequest, Message: "image_url part has no url"}
				}
				if mime, data, ok := parseDataURL(part.ImageURL.URL); ok {
					outParts = append(outParts, geminiPart{InlineData: &geminiInlineData{MimeType: mime, Data: data}})
				} else {
					outParts = append(outParts, geminiPart{FileData: &geminiFileData{
						MimeType: guessMime(part.ImageURL.URL), FileURI: part.ImageURL.URL,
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
				toolNames[call.ID] = call.Function.Name
				args := strings.TrimSpace(call.Function.Arguments)
				if args == "" || !json.Valid([]byte(args)) {
					args = "{}"
				}
				outParts = append(outParts, geminiPart{FunctionCall: &geminiFunctionCall{
					Name: call.Function.Name, Args: json.RawMessage(args),
				}})
			}
		}
		role := m.Role
		if role == "assistant" {
			role = "model"
		}
		addContent(role, outParts)
	}
	if len(system) > 0 {
		out.SystemInstruction = &geminiContent{Parts: system}
	}

	tools, err := parseToolDefs(req.Tools)
	if err != nil {
		return nil, &Error{Provider: p.cfg.Name, Status: http.StatusBadRequest, Message: err.Error()}
	}
	if len(tools) > 0 {
		decls := make([]geminiFunctionDecl, 0, len(tools))
		for _, t := range tools {
			d := geminiFunctionDecl{Name: t.Function.Name, Description: t.Function.Description}
			if len(t.Function.Parameters) > 0 && string(t.Function.Parameters) != "null" {
				d.Parameters = t.Function.Parameters
			}
			decls = append(decls, d)
		}
		out.Tools = []geminiToolDef{{FunctionDeclarations: decls}}
	}
	if mode, name, ok := parseOpenAIToolChoice(req.ToolChoice); ok {
		tc := &geminiToolConfig{}
		switch mode {
		case "auto":
			tc.FunctionCallingConfig.Mode = "AUTO"
		case "none":
			tc.FunctionCallingConfig.Mode = "NONE"
		case "required":
			tc.FunctionCallingConfig.Mode = "ANY"
		case "tool":
			tc.FunctionCallingConfig.Mode = "ANY"
			tc.FunctionCallingConfig.AllowedFunctionNames = []string{name}
		}
		out.ToolConfig = tc
	}
	return out, nil
}

func (p *Gemini) Do(ctx context.Context, req *llm.ChatRequest, model string) (*Result, error) {
	body, err := p.buildRequest(req)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, &Error{Provider: p.cfg.Name, Message: "encode request", Err: err}
	}

	method := "generateContent"
	if req.Stream {
		method = "streamGenerateContent?alt=sse"
	}
	endpoint := strings.TrimRight(p.cfg.BaseURL, "/") + "/models/" + url.PathEscape(model) + ":" + method
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, &Error{Provider: p.cfg.Name, Err: err}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if p.cfg.APIKey != "" {
		httpReq.Header.Set("x-goog-api-key", p.cfg.APIKey)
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

	if req.Stream {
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

	var out geminiResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&out); err != nil {
		return nil, &Error{Provider: p.cfg.Name, Message: "decode response", Err: err}
	}
	chat := out.toChat(model)
	return &Result{Response: chat, Usage: chat.Usage, Model: model, Provider: p.cfg.Name}, nil
}

type geminiResponse struct {
	Candidates []struct {
		Content      geminiContent `json:"content"`
		FinishReason string        `json:"finishReason"`
	} `json:"candidates"`
	UsageMetadata *struct {
		PromptTokenCount     int `json:"promptTokenCount"`
		CandidatesTokenCount int `json:"candidatesTokenCount"`
		TotalTokenCount      int `json:"totalTokenCount"`
	} `json:"usageMetadata"`
}

func (r *geminiResponse) usage() *llm.Usage {
	if r.UsageMetadata == nil {
		return nil
	}
	u := &llm.Usage{
		PromptTokens:     r.UsageMetadata.PromptTokenCount,
		CompletionTokens: r.UsageMetadata.CandidatesTokenCount,
		TotalTokens:      r.UsageMetadata.TotalTokenCount,
	}
	if u.TotalTokens == 0 {
		u.TotalTokens = u.PromptTokens + u.CompletionTokens
	}
	return u
}

func (r *geminiResponse) toChat(model string) *llm.ChatResponse {
	var text strings.Builder
	var calls []openAIToolCall
	finishReason := ""
	if len(r.Candidates) > 0 {
		finishReason = r.Candidates[0].FinishReason
		for _, part := range r.Candidates[0].Content.Parts {
			if part.Text != "" {
				text.WriteString(part.Text)
			}
			if part.FunctionCall != nil {
				calls = append(calls, newOpenAIToolCall(
					fmt.Sprintf("call_%d", len(calls)),
					part.FunctionCall.Name,
					compactJSON(part.FunctionCall.Args),
				))
			}
		}
	}
	msg := llm.NewTextMessage("assistant", text.String())
	if len(calls) > 0 {
		msg.ToolCalls, _ = json.Marshal(calls)
	}
	finish := mapStopReason(finishReason)
	if len(calls) > 0 && (finish == "stop" || finishReason == "") {
		finish = "tool_calls"
	}
	usage := r.usage()
	if usage == nil {
		usage = &llm.Usage{}
	}
	return &llm.ChatResponse{
		ID:      fmt.Sprintf("chatcmpl-gemini-%d", time.Now().UnixNano()),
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

// translateStream turns Gemini SSE chunks into OpenAI-compatible chunks.
func (p *Gemini) translateStream(r io.Reader, w io.Writer, model string) error {
	id := fmt.Sprintf("chatcmpl-gemini-%d", time.Now().UnixNano())
	out := sseChunkWriter{w: w, id: id, model: model, created: time.Now().Unix()}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4<<20)

	if err := out.delta(map[string]any{"role": "assistant", "content": ""}, nil); err != nil {
		return err
	}
	var lastUsage *llm.Usage
	finishReason := ""
	toolIndex := 0

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "" || data == "[DONE]" {
			continue
		}
		var chunk geminiResponse
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if u := chunk.usage(); u != nil {
			lastUsage = u
		}
		if len(chunk.Candidates) == 0 {
			continue
		}
		cand := chunk.Candidates[0]
		if cand.FinishReason != "" {
			finishReason = cand.FinishReason
		}
		for _, part := range cand.Content.Parts {
			if part.Text != "" {
				if err := out.delta(map[string]any{"content": part.Text}, nil); err != nil {
					return err
				}
			}
			if part.FunctionCall != nil {
				ti := toolIndex
				toolIndex++
				if err := out.delta(map[string]any{
					"tool_calls": []map[string]any{{
						"index": ti,
						"id":    fmt.Sprintf("call_%d", ti),
						"type":  "function",
						"function": map[string]any{
							"name":      part.FunctionCall.Name,
							"arguments": compactJSON(part.FunctionCall.Args),
						},
					}},
				}, nil); err != nil {
					return err
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	finish := mapStopReason(finishReason)
	if toolIndex > 0 && (finish == "stop" || finishReason == "") {
		finish = "tool_calls"
	}
	if err := out.delta(map[string]any{}, finish); err != nil {
		return err
	}
	if lastUsage == nil {
		lastUsage = &llm.Usage{}
	}
	if err := out.usage(lastUsage); err != nil {
		return err
	}
	return out.done()
}
