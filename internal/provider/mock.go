package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/revanth0109/llm-gateway/internal/cost"
	"github.com/revanth0109/llm-gateway/internal/llm"
)

// Mock is a local provider for demos and tests. It echoes the last user
// message and reports token usage, so the full pipeline runs without keys.
type Mock struct {
	Name        string
	Latency     time.Duration
	FailStatus  int
	ReplyPrefix string
}

func (m *Mock) Do(ctx context.Context, req *llm.ChatRequest, model string) (*Result, error) {
	if m.Latency > 0 {
		select {
		case <-time.After(m.Latency):
		case <-ctx.Done():
			return nil, &Error{Provider: m.Name, Err: ctx.Err()}
		}
	}
	if m.FailStatus != 0 {
		return nil, &Error{Provider: m.Name, Status: m.FailStatus, Message: "mock failure"}
	}

	last := ""
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == "user" {
			last = req.Messages[i].Text()
			break
		}
	}
	prefix := m.ReplyPrefix
	if prefix == "" {
		prefix = "Mock reply"
	}
	reply := fmt.Sprintf("%s from %s. You said: %s", prefix, model, last)
	usage := &llm.Usage{
		PromptTokens:     cost.EstimateTokens(req.PromptText()),
		CompletionTokens: cost.EstimateTokens(reply),
	}
	usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens

	if req.Stream {
		return &Result{Stream: io.NopCloser(strings.NewReader(m.streamBody(model, reply, usage))), Model: model, Provider: m.Name}, nil
	}

	finish := "stop"
	return &Result{
		Response: &llm.ChatResponse{
			ID:      fmt.Sprintf("chatcmpl-mock-%d", time.Now().UnixNano()),
			Object:  "chat.completion",
			Created: time.Now().Unix(),
			Model:   model,
			Choices: []llm.Choice{{
				Index:        0,
				Message:      ptr(llm.NewTextMessage("assistant", reply)),
				FinishReason: &finish,
			}},
			Usage: usage,
		},
		Usage:    usage,
		Model:    model,
		Provider: m.Name,
	}, nil
}

func (m *Mock) streamBody(model, reply string, usage *llm.Usage) string {
	var b strings.Builder
	id := fmt.Sprintf("chatcmpl-mock-%d", time.Now().UnixNano())
	created := time.Now().Unix()
	chunk := func(delta string, finish *string, u *llm.Usage) {
		payload := map[string]any{
			"id":      id,
			"object":  "chat.completion.chunk",
			"created": created,
			"model":   model,
			"choices": []map[string]any{{
				"index":         0,
				"delta":         map[string]any{"content": delta},
				"finish_reason": finish,
			}},
		}
		if u != nil {
			payload["usage"] = u
			payload["choices"] = []map[string]any{}
		}
		raw, _ := json.Marshal(payload)
		b.WriteString("data: ")
		b.Write(raw)
		b.WriteString("\n\n")
	}
	chunk("", nil, nil)
	for _, word := range strings.Fields(reply) {
		chunk(word+" ", nil, nil)
	}
	stop := "stop"
	chunk("", &stop, nil)
	chunk("", nil, usage)
	b.WriteString("data: [DONE]\n\n")
	return b.String()
}

func ptr[T any](v T) *T { return &v }
