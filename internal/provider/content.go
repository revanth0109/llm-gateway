package provider

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/revanth0109/llm-gateway/internal/llm"
)

// contentPart is one OpenAI-style message content part (text or image).
type contentPart struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL *struct {
		URL    string `json:"url"`
		Detail string `json:"detail,omitempty"`
	} `json:"image_url,omitempty"`
}

// parseContentParts returns the content of a message as parts. A plain string
// becomes one text part. Audio and other part types are an error.
func parseContentParts(m llm.Message) ([]contentPart, error) {
	if len(m.Content) == 0 || string(m.Content) == "null" {
		return nil, nil
	}
	var s string
	if err := json.Unmarshal(m.Content, &s); err == nil {
		return []contentPart{{Type: "text", Text: s}}, nil
	}
	var parts []contentPart
	if err := json.Unmarshal(m.Content, &parts); err == nil {
		return parts, nil
	}
	return nil, fmt.Errorf("content must be a string or a list of content parts")
}

// parseDataURL splits "data:<mime>;base64,<data>". ok is false for other URLs.
func parseDataURL(u string) (mime, data string, ok bool) {
	if !strings.HasPrefix(u, "data:") {
		return "", "", false
	}
	rest := strings.TrimPrefix(u, "data:")
	comma := strings.Index(rest, ",")
	if comma < 0 {
		return "", "", false
	}
	meta := rest[:comma]
	if !strings.HasSuffix(meta, ";base64") {
		return "", "", false
	}
	return strings.TrimSuffix(meta, ";base64"), rest[comma+1:], true
}

// guessMime returns an image MIME type from a URL file extension.
func guessMime(url string) string {
	u := url
	if q := strings.IndexAny(u, "?#"); q >= 0 {
		u = u[:q]
	}
	lower := strings.ToLower(u)
	switch {
	case strings.HasSuffix(lower, ".png"):
		return "image/png"
	case strings.HasSuffix(lower, ".webp"):
		return "image/webp"
	case strings.HasSuffix(lower, ".gif"):
		return "image/gif"
	default:
		return "image/jpeg"
	}
}

// parseStopSequences reads the OpenAI "stop" field, which is a string or a list.
func parseStopSequences(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if s == "" {
			return nil
		}
		return []string{s}
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		out := make([]string, 0, len(list))
		for _, v := range list {
			if v != "" {
				out = append(out, v)
			}
		}
		return out
	}
	return nil
}

type openAIToolDef struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

func parseToolDefs(raw json.RawMessage) ([]openAIToolDef, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var tools []openAIToolDef
	if err := json.Unmarshal(raw, &tools); err != nil {
		return nil, fmt.Errorf("tools: %w", err)
	}
	return tools, nil
}

// parseOpenAIToolChoice returns "auto", "none", "required" or a tool name.
// A specific tool choice has required=false.
func parseOpenAIToolChoice(raw json.RawMessage) (mode, name string, ok bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, "", true
	}
	var obj struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil && obj.Type == "function" && obj.Function.Name != "" {
		return "tool", obj.Function.Name, true
	}
	return "", "", false
}

// rawText reads tool result content: a string or a list of text blocks.
func rawText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &blocks); err == nil {
		var b strings.Builder
		for _, blk := range blocks {
			if blk.Type == "text" || blk.Type == "" {
				b.WriteString(blk.Text)
			}
		}
		return b.String()
	}
	return string(raw)
}

// compactJSON turns raw JSON into a compact string, or "{}" when empty.
func compactJSON(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "{}"
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return "{}"
	}
	out := buf.String()
	if out == "" || out == "null" {
		return "{}"
	}
	return out
}

// mapFinishReason converts a provider finish reason to OpenAI form.
func mapStopReason(reason string) string {
	switch reason {
	case "end_turn", "stop_sequence", "stop":
		return "stop"
	case "max_tokens", "length":
		return "length"
	case "tool_use", "tool_calls", "function_call":
		return "tool_calls"
	case "refusal", "content_filter", "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII":
		return "content_filter"
	default:
		return "stop"
	}
}

// sseChunkWriter writes OpenAI-compatible SSE "data:" chunks.
type sseChunkWriter struct {
	w       interface{ Write([]byte) (int, error) }
	id      string
	model   string
	created int64
}

func (s sseChunkWriter) raw(payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(s.w, "data: %s\n\n", b)
	return err
}

func (s sseChunkWriter) delta(delta any, finish any) error {
	return s.raw(map[string]any{
		"id":      s.id,
		"object":  "chat.completion.chunk",
		"created": s.created,
		"model":   s.model,
		"choices": []map[string]any{{
			"index":         0,
			"delta":         delta,
			"finish_reason": finish,
		}},
	})
}

func (s sseChunkWriter) usage(u *llm.Usage) error {
	return s.raw(map[string]any{
		"id":      s.id,
		"object":  "chat.completion.chunk",
		"created": s.created,
		"model":   s.model,
		"choices": []any{},
		"usage":   u,
	})
}

func (s sseChunkWriter) done() error {
	_, err := fmt.Fprintf(s.w, "data: [DONE]\n\n")
	return err
}
