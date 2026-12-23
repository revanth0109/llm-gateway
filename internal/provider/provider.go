// Package provider talks to upstream model APIs. Each provider implements the
// same Do method so the gateway can fall back between them.
package provider

import (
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

// Result is either a decoded response or an open stream.
type Result struct {
	Response *llm.ChatResponse
	Usage    *llm.Usage
	Stream   io.ReadCloser
	Model    string
	Provider string
}

type Provider interface {
	Do(ctx context.Context, req *llm.ChatRequest, model string) (*Result, error)
}

type Error struct {
	Provider string
	Status   int
	Message  string
	Err      error
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %v", e.Provider, e.Err)
	}
	return fmt.Sprintf("%s: status %d: %s", e.Provider, e.Status, e.Message)
}

func (e *Error) Unwrap() error { return e.Err }

// Retryable reports whether another provider may serve the request.
func (e *Error) Retryable() bool {
	if e.Status == 0 {
		return true // network error or timeout
	}
	return e.Status == http.StatusTooManyRequests || e.Status == http.StatusRequestTimeout || e.Status >= 500
}

// Fatal reports a client-side error that no fallback can fix.
func (e *Error) Fatal() bool {
	return e.Status >= 400 && e.Status < 500 && e.Status != http.StatusTooManyRequests &&
		e.Status != http.StatusRequestTimeout
}

type OpenAIConfig struct {
	Name    string
	BaseURL string
	APIKey  string
	Timeout time.Duration
	Headers map[string]string
}

type OpenAI struct {
	cfg    OpenAIConfig
	client *http.Client
}

func NewOpenAI(cfg OpenAIConfig) *OpenAI {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 120 * time.Second
	}
	return &OpenAI{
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

func (p *OpenAI) Do(ctx context.Context, req *llm.ChatRequest, model string) (*Result, error) {
	body := *req
	body.Model = model
	if body.Stream {
		if body.StreamOptions == nil {
			body.StreamOptions = &llm.StreamOptions{}
		}
		body.StreamOptions.IncludeUsage = true
	}
	payload, err := json.Marshal(&body)
	if err != nil {
		return nil, &Error{Provider: p.cfg.Name, Message: "encode request", Err: err}
	}

	url := strings.TrimRight(p.cfg.BaseURL, "/") + "/chat/completions"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, &Error{Provider: p.cfg.Name, Err: err}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if p.cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)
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
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, &Error{Provider: p.cfg.Name, Status: resp.StatusCode, Message: strings.TrimSpace(string(msg))}
	}

	if body.Stream {
		return &Result{Stream: resp.Body, Model: model, Provider: p.cfg.Name}, nil
	}
	defer resp.Body.Close()

	var out llm.ChatResponse
	dec := json.NewDecoder(io.LimitReader(resp.Body, 16<<20))
	if err := dec.Decode(&out); err != nil {
		return nil, &Error{Provider: p.cfg.Name, Message: "decode response", Err: err}
	}
	return &Result{Response: &out, Usage: out.Usage, Model: model, Provider: p.cfg.Name}, nil
}
