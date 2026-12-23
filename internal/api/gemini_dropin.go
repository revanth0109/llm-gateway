package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/revanth0109/llm-gateway/internal/llm"
)

// geminiModels handles GET /genai/v1beta/models.
func (a *API) geminiModels(w http.ResponseWriter, r *http.Request) {
	var models []map[string]any
	for _, m := range a.gw.Models() {
		models = append(models, map[string]any{
			"name":                       "models/" + m.ID,
			"displayName":                m.ID,
			"description":                m.Description,
			"supportedGenerationMethods": []string{"generateContent", "streamGenerateContent"},
		})
	}
	writeJSON(w, map[string]any{"models": models})
}

type geminiIn struct {
	Contents []struct {
		Role  string `json:"role"`
		Parts []struct {
			Text             string          `json:"text"`
			InlineData       *geminiBlob     `json:"inlineData"`
			FileData         *geminiFileData `json:"fileData"`
			FunctionCall     *geminiCall     `json:"functionCall"`
			FunctionResponse *geminiCallResp `json:"functionResponse"`
		} `json:"parts"`
	} `json:"contents"`
	SystemInstruction *struct {
		Parts []struct {
			Text string `json:"text"`
		} `json:"parts"`
	} `json:"systemInstruction"`
	GenerationConfig *struct {
		Temperature     *float64 `json:"temperature"`
		TopP            *float64 `json:"topP"`
		MaxOutputTokens int      `json:"maxOutputTokens"`
		StopSequences   []string `json:"stopSequences"`
	} `json:"generationConfig"`
	Tools []struct {
		FunctionDeclarations []struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
		} `json:"functionDeclarations"`
	} `json:"tools"`
	ToolConfig *struct {
		FunctionCallingConfig struct {
			Mode                 string   `json:"mode"`
			AllowedFunctionNames []string `json:"allowedFunctionNames"`
		} `json:"functionCallingConfig"`
	} `json:"toolConfig"`
}

type geminiBlob struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

type geminiFileData struct {
	MimeType string `json:"mimeType"`
	FileURI  string `json:"fileUri"`
}

type geminiCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type geminiCallResp struct {
	Name     string          `json:"name"`
	Response json.RawMessage `json:"response"`
}

func (a *API) geminiGenerate(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	model, method, ok := strings.Cut(action, ":")
	if !ok || model == "" {
		writeGeminiError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "path must be models/{model}:generateContent or :streamGenerateContent")
		return
	}
	stream := false
	switch method {
	case "generateContent":
	case "streamGenerateContent":
		stream = true
	default:
		writeGeminiError(w, http.StatusNotFound, "NOT_FOUND", "unsupported method: "+method)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, a.cfg.Server.MaxBodyBytes+1))
	if err != nil {
		writeGeminiError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "cannot read request body")
		return
	}
	if int64(len(body)) > a.cfg.Server.MaxBodyBytes {
		writeGeminiError(w, http.StatusRequestEntityTooLarge, "RESOURCE_EXHAUSTED", "request body is too large")
		return
	}
	var in geminiIn
	if err := json.Unmarshal(body, &in); err != nil {
		writeGeminiError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "request body is not valid JSON: "+err.Error())
		return
	}
	oa, err := geminiToOpenAI(&in, model, stream)
	if err != nil {
		writeGeminiError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
		return
	}
	payload, _ := json.Marshal(oa)
	sub := r.Clone(r.Context())
	sub.Method = http.MethodPost
	sub.URL = &url.URL{Path: "/v1/chat/completions"}
	sub.Body = io.NopCloser(bytes.NewReader(payload))
	sub.ContentLength = int64(len(payload))
	sub.Header.Set("Content-Type", "application/json")

	gw := newGeminiWriter(w, model, stream)
	a.gw.ChatCompletions(gw, sub)
	gw.finish()
}

func geminiToOpenAI(in *geminiIn, model string, stream bool) (map[string]any, error) {
	oa := map[string]any{"model": model}
	if stream {
		oa["stream"] = true
	}
	if in.GenerationConfig != nil {
		gc := in.GenerationConfig
		if gc.Temperature != nil {
			oa["temperature"] = *gc.Temperature
		}
		if gc.TopP != nil {
			oa["top_p"] = *gc.TopP
		}
		if gc.MaxOutputTokens > 0 {
			oa["max_tokens"] = gc.MaxOutputTokens
		}
		if len(gc.StopSequences) > 0 {
			oa["stop"] = gc.StopSequences
		}
	}
	var msgs []map[string]any
	if in.SystemInstruction != nil {
		var sb strings.Builder
		for _, p := range in.SystemInstruction.Parts {
			sb.WriteString(p.Text)
		}
		if sb.Len() > 0 {
			msgs = append(msgs, map[string]any{"role": "system", "content": sb.String()})
		}
	}
	callNum := 0
	callIDs := map[string]string{}
	for _, c := range in.Contents {
		role := c.Role
		if role == "model" {
			role = "assistant"
		}
		if role == "" {
			role = "user"
		}
		var texts []string
		var parts []map[string]any
		var toolCalls []map[string]any
		var toolMsgs []map[string]any
		onlyText := true
		for _, p := range c.Parts {
			switch {
			case p.Text != "":
				texts = append(texts, p.Text)
				parts = append(parts, map[string]any{"type": "text", "text": p.Text})
			case p.InlineData != nil:
				onlyText = false
				parts = append(parts, map[string]any{
					"type":      "image_url",
					"image_url": map[string]any{"url": "data:" + p.InlineData.MimeType + ";base64," + p.InlineData.Data},
				})
			case p.FileData != nil:
				onlyText = false
				parts = append(parts, map[string]any{
					"type":      "image_url",
					"image_url": map[string]any{"url": p.FileData.FileURI},
				})
			case p.FunctionCall != nil:
				args := strings.TrimSpace(string(p.FunctionCall.Args))
				if args == "" {
					args = "{}"
				}
				callNum++
				id := fmt.Sprintf("call_%d", callNum)
				callIDs[p.FunctionCall.Name] = id
				toolCalls = append(toolCalls, map[string]any{
					"id":   id,
					"type": "function",
					"function": map[string]any{
						"name":      p.FunctionCall.Name,
						"arguments": args,
					},
				})
			case p.FunctionResponse != nil:
				resp := string(p.FunctionResponse.Response)
				if resp == "" {
					resp = "{}"
				}
				id := callIDs[p.FunctionResponse.Name]
				if id == "" {
					id = "call_" + p.FunctionResponse.Name
				}
				toolMsgs = append(toolMsgs, map[string]any{
					"role": "tool", "name": p.FunctionResponse.Name, "tool_call_id": id, "content": resp,
				})
			}
		}
		msgs = append(msgs, toolMsgs...)
		if len(toolCalls) > 0 {
			msg := map[string]any{"role": "assistant", "tool_calls": toolCalls}
			if len(texts) > 0 {
				msg["content"] = strings.Join(texts, "\n")
			}
			msgs = append(msgs, msg)
		} else if len(parts) > 0 {
			if onlyText {
				msgs = append(msgs, map[string]any{"role": role, "content": strings.Join(texts, "\n")})
			} else {
				msgs = append(msgs, map[string]any{"role": role, "content": parts})
			}
		}
	}
	oa["messages"] = msgs

	var tools []map[string]any
	for _, t := range in.Tools {
		for _, f := range t.FunctionDeclarations {
			schema := f.Parameters
			if len(schema) == 0 || string(schema) == "null" {
				schema = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			tools = append(tools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name": f.Name, "description": f.Description, "parameters": schema,
				},
			})
		}
	}
	if len(tools) > 0 {
		oa["tools"] = tools
	}
	if in.ToolConfig != nil {
		mode := in.ToolConfig.FunctionCallingConfig.Mode
		switch mode {
		case "NONE":
			oa["tool_choice"] = "none"
		case "ANY":
			names := in.ToolConfig.FunctionCallingConfig.AllowedFunctionNames
			if len(names) == 1 {
				oa["tool_choice"] = map[string]any{"type": "function", "function": map[string]any{"name": names[0]}}
			} else {
				oa["tool_choice"] = "required"
			}
		case "AUTO":
			oa["tool_choice"] = "auto"
		}
	}
	return oa, nil
}

// geminiWriter converts gateway (OpenAI style) output to the Gemini format.
type geminiWriter struct {
	w          http.ResponseWriter
	model      string
	wantStream bool
	status     int

	buf bytes.Buffer

	started   bool
	lineBuf   bytes.Buffer
	finalSent bool

	text         strings.Builder
	toolCalls    []map[string]any
	toolOrder    []int
	toolNames    map[int]string
	toolArgs     map[int]string
	finishReason string
	usage        *llm.Usage
}

func newGeminiWriter(w http.ResponseWriter, model string, stream bool) *geminiWriter {
	return &geminiWriter{w: w, model: model, wantStream: stream}
}

func (g *geminiWriter) Header() http.Header  { return g.w.Header() }
func (g *geminiWriter) WriteHeader(code int) { g.status = code }
func (g *geminiWriter) Flush() {
	if f, ok := g.w.(http.Flusher); ok {
		f.Flush()
	}
}

func (g *geminiWriter) Write(p []byte) (int, error) {
	if g.status == 0 {
		g.status = http.StatusOK
	}
	if g.status >= 400 || !g.wantStream {
		return g.buf.Write(p)
	}
	if !g.started {
		g.started = true
		g.w.Header().Del("Content-Length")
		g.w.Header().Set("Content-Type", "text/event-stream")
		g.w.WriteHeader(http.StatusOK)
	}
	g.lineBuf.Write(p)
	for {
		line, err := g.lineBuf.ReadString('\n')
		if err != nil {
			g.lineBuf.Reset()
			g.lineBuf.WriteString(line)
			break
		}
		g.handleLine(strings.TrimSpace(line))
	}
	return len(p), nil
}

func (g *geminiWriter) handleLine(line string) {
	data, ok := strings.CutPrefix(line, "data:")
	if !ok {
		return
	}
	data = strings.TrimSpace(data)
	if data == "" {
		return
	}
	if data == "[DONE]" {
		g.finalize()
		return
	}
	var chunk struct {
		Choices []struct {
			Delta struct {
				Content   string `json:"content"`
				ToolCalls []struct {
					Index    int    `json:"index"`
					ID       string `json:"id"`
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
	if json.Unmarshal([]byte(data), &chunk) != nil {
		return
	}
	if chunk.Usage != nil {
		g.usage = chunk.Usage
	}
	if len(chunk.Choices) == 0 {
		return
	}
	c := chunk.Choices[0]
	if c.Delta.Content != "" {
		g.text.WriteString(c.Delta.Content)
		g.writeChunk(map[string]any{
			"candidates": []map[string]any{{
				"content": map[string]any{"role": "model", "parts": []map[string]any{{"text": c.Delta.Content}}},
				"index":   0,
			}},
			"modelVersion": g.model,
		})
	}
	if g.toolNames == nil {
		g.toolNames = map[int]string{}
		g.toolArgs = map[int]string{}
	}
	for _, tc := range c.Delta.ToolCalls {
		if _, seen := g.toolNames[tc.Index]; !seen {
			g.toolOrder = append(g.toolOrder, tc.Index)
			g.toolNames[tc.Index] = tc.Function.Name
		}
		g.toolArgs[tc.Index] += tc.Function.Arguments
	}
	if c.FinishReason != nil && *c.FinishReason != "" {
		g.finishReason = *c.FinishReason
	}
}

func (g *geminiWriter) writeChunk(payload any) {
	b, _ := json.Marshal(payload)
	_, _ = fmt.Fprintf(g.w, "data: %s\n\n", b)
	g.Flush()
}

func (g *geminiWriter) finalize() {
	if g.finalSent {
		return
	}
	g.finalSent = true
	for _, idx := range g.toolOrder {
		args := g.toolArgs[idx]
		if args == "" {
			args = "{}"
		}
		var parsed any
		if json.Unmarshal([]byte(args), &parsed) != nil {
			parsed = map[string]any{}
		}
		g.toolCalls = append(g.toolCalls, map[string]any{
			"functionCall": map[string]any{"name": g.toolNames[idx], "args": parsed},
		})
	}
	payload := g.responseBody()
	payload["candidates"].([]map[string]any)[0]["finishReason"] = geminiFinish(g.finishReason)
	usage := map[string]any{}
	if g.usage != nil {
		usage["promptTokenCount"] = g.usage.PromptTokens
		usage["candidatesTokenCount"] = g.usage.CompletionTokens
		usage["totalTokenCount"] = g.usage.TotalTokens
	}
	payload["usageMetadata"] = usage
	g.writeChunk(payload)
}

func (g *geminiWriter) responseBody() map[string]any {
	parts := []map[string]any{}
	if t := g.text.String(); t != "" {
		parts = append(parts, map[string]any{"text": t})
	}
	parts = append(parts, g.toolCalls...)
	if len(parts) == 0 {
		parts = append(parts, map[string]any{"text": ""})
	}
	return map[string]any{
		"candidates": []map[string]any{{
			"content":      map[string]any{"role": "model", "parts": parts},
			"index":        0,
			"finishReason": geminiFinish(g.finishReason),
		}},
		"modelVersion": g.model,
	}
}

func geminiFinish(reason string) string {
	switch reason {
	case "length":
		return "MAX_TOKENS"
	case "tool_calls", "function_call":
		return "STOP"
	case "content_filter":
		return "SAFETY"
	default:
		return "STOP"
	}
}

func (g *geminiWriter) finish() {
	if g.status == 0 {
		g.status = http.StatusOK
	}
	if g.status >= 400 {
		msg := "upstream request failed"
		var env llm.ErrorResponse
		if json.Unmarshal(g.buf.Bytes(), &env) == nil && env.Error.Message != "" {
			msg = env.Error.Message
		}
		w := g.w
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(g.status)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{"code": g.status, "message": msg, "status": geminiStatus(g.status)},
		})
		return
	}
	if g.wantStream {
		if !g.started {
			g.started = true
			g.w.Header().Set("Content-Type", "text/event-stream")
			g.w.WriteHeader(http.StatusOK)
		}
		if data, ok := g.lineBuf.ReadString('\n'); ok == nil && strings.TrimSpace(data) != "" {
			g.handleLine(strings.TrimSpace(data))
		}
		g.finalize()
		return
	}
	var resp llm.ChatResponse
	if err := json.Unmarshal(g.buf.Bytes(), &resp); err != nil {
		writeGeminiError(g.w, http.StatusBadGateway, "INTERNAL", "cannot decode gateway response")
		return
	}
	g.usage = resp.Usage
	if len(resp.Choices) > 0 {
		ch := resp.Choices[0]
		if ch.Message != nil {
			g.text.WriteString(ch.Message.Text())
			if len(ch.Message.ToolCalls) > 0 {
				var calls []struct {
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				}
				if json.Unmarshal(ch.Message.ToolCalls, &calls) == nil {
					for _, c := range calls {
						var args any
						if json.Unmarshal([]byte(c.Function.Arguments), &args) != nil {
							args = map[string]any{}
						}
						g.toolCalls = append(g.toolCalls, map[string]any{
							"functionCall": map[string]any{"name": c.Function.Name, "args": args},
						})
					}
				}
			}
		}
		if ch.FinishReason != nil {
			g.finishReason = *ch.FinishReason
		}
	}
	body := g.responseBody()
	usage := map[string]any{}
	if g.usage != nil {
		usage["promptTokenCount"] = g.usage.PromptTokens
		usage["candidatesTokenCount"] = g.usage.CompletionTokens
		usage["totalTokenCount"] = g.usage.TotalTokens
	}
	body["usageMetadata"] = usage
	w := g.w
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(body)
}

func geminiStatus(status int) string {
	switch {
	case status == http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case status == http.StatusForbidden:
		return "PERMISSION_DENIED"
	case status == http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case status >= 500:
		return "UNAVAILABLE"
	default:
		return "INVALID_ARGUMENT"
	}
}

func writeGeminiError(w http.ResponseWriter, status int, kind, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{"code": status, "message": msg, "status": kind},
	})
}
