package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/revanth0109/llm-gateway/internal/llm"
)

// EmbeddingRequest is the OpenAI embeddings request body.
type EmbeddingRequest struct {
	Model          string          `json:"model"`
	Input          json.RawMessage `json:"input"`
	EncodingFormat string          `json:"encoding_format,omitempty"`
	Dimensions     *int            `json:"dimensions,omitempty"`
	User           string          `json:"user,omitempty"`
}

type EmbeddingData struct {
	Object    string    `json:"object"`
	Index     int       `json:"index"`
	Embedding []float64 `json:"embedding"`
}

type EmbeddingResponse struct {
	Object string          `json:"object"`
	Model  string          `json:"model"`
	Data   []EmbeddingData `json:"data"`
	Usage  *llm.Usage      `json:"usage,omitempty"`
}

// Embedder is implemented by providers that support POST /embeddings.
type Embedder interface {
	Embed(ctx context.Context, req *EmbeddingRequest, model string) (*EmbeddingResponse, error)
}

// RawResponse is an unmodified upstream response for images and audio.
type RawResponse struct {
	Status      int
	ContentType string
	Body        []byte
}

// RawCaller is implemented by providers that can call an OpenAI-style path
// such as /images/generations or /audio/speech.
type RawCaller interface {
	Raw(ctx context.Context, path, contentType string, body []byte) (*RawResponse, error)
}

func (p *OpenAI) Embed(ctx context.Context, req *EmbeddingRequest, model string) (*EmbeddingResponse, error) {
	body := *req
	body.Model = model
	payload, err := json.Marshal(&body)
	if err != nil {
		return nil, &Error{Provider: p.cfg.Name, Message: "encode request", Err: err}
	}
	httpReq, err := p.rawRequest(ctx, "/embeddings", "application/json", payload)
	if err != nil {
		return nil, err
	}
	resp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, &Error{Provider: p.cfg.Name, Message: "request failed", Err: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		return nil, &Error{Provider: p.cfg.Name, Status: resp.StatusCode, Message: errorMessage(raw)}
	}
	var out EmbeddingResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&out); err != nil {
		return nil, &Error{Provider: p.cfg.Name, Message: "decode response", Err: err}
	}
	if out.Model == "" {
		out.Model = model
	}
	return &out, nil
}

func (p *OpenAI) Raw(ctx context.Context, path, contentType string, body []byte) (*RawResponse, error) {
	httpReq, err := p.rawRequest(ctx, path, contentType, body)
	if err != nil {
		return nil, err
	}
	resp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, &Error{Provider: p.cfg.Name, Message: "request failed", Err: err}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, &Error{Provider: p.cfg.Name, Message: "read response", Err: err}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &Error{Provider: p.cfg.Name, Status: resp.StatusCode, Message: errorMessage(raw)}
	}
	return &RawResponse{Status: resp.StatusCode, ContentType: resp.Header.Get("Content-Type"), Body: raw}, nil
}

func (p *OpenAI) rawRequest(ctx context.Context, path, contentType string, payload []byte) (*http.Request, error) {
	url := strings.TrimRight(p.cfg.BaseURL, "/") + path
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, &Error{Provider: p.cfg.Name, Err: err}
	}
	if contentType != "" {
		httpReq.Header.Set("Content-Type", contentType)
	}
	if p.cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)
	}
	for k, v := range p.cfg.Headers {
		httpReq.Header.Set(k, v)
	}
	return httpReq, nil
}

// Embed returns a small deterministic vector for local use.
func (m *Mock) Embed(ctx context.Context, req *EmbeddingRequest, model string) (*EmbeddingResponse, error) {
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
	inputs, err := embeddingInputs(req.Input)
	if err != nil {
		return nil, &Error{Provider: m.Name, Status: http.StatusBadRequest, Message: err.Error()}
	}
	out := &EmbeddingResponse{Object: "list", Model: model}
	for i, in := range inputs {
		out.Data = append(out.Data, EmbeddingData{Object: "embedding", Index: i, Embedding: mockVector(in)})
	}
	out.Usage = &llm.Usage{PromptTokens: len(inputs) * 4, TotalTokens: len(inputs) * 4}
	return out, nil
}

func embeddingInputs(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, fmt.Errorf("input is required")
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []string{s}, nil
	}
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		if len(list) == 0 {
			return nil, fmt.Errorf("input must not be empty")
		}
		return list, nil
	}
	return nil, fmt.Errorf("input must be a string or a list of strings")
}

func mockVector(text string) []float64 {
	sum := sha256.Sum256([]byte(text))
	vec := make([]float64, 8)
	for i := range vec {
		vec[i] = float64(sum[i])/127.5 - 1
	}
	return vec
}

// Raw returns canned local responses for images and audio paths.
func (m *Mock) Raw(ctx context.Context, path, contentType string, body []byte) (*RawResponse, error) {
	if m.FailStatus != 0 {
		return nil, &Error{Provider: m.Name, Status: m.FailStatus, Message: "mock failure"}
	}
	now := time.Now().Unix()
	switch {
	case strings.Contains(path, "/images/"):
		payload, _ := json.Marshal(map[string]any{
			"created": now,
			"data":    []map[string]any{{"url": "https://mock.local/image.png"}},
		})
		return &RawResponse{Status: http.StatusOK, ContentType: "application/json", Body: payload}, nil
	case strings.Contains(path, "/audio/speech"):
		return &RawResponse{Status: http.StatusOK, ContentType: "audio/mpeg", Body: []byte("mock audio data")}, nil
	case strings.Contains(path, "/audio/transcriptions"):
		return &RawResponse{Status: http.StatusOK, ContentType: "application/json", Body: []byte(`{"text":"mock transcript"}`)}, nil
	default:
		return &RawResponse{Status: http.StatusOK, ContentType: "application/json", Body: []byte(`{"ok":true}`)}, nil
	}
}

func (p *Pool) Embed(ctx context.Context, req *EmbeddingRequest, model string) (*EmbeddingResponse, error) {
	if len(p.providers) == 0 {
		return nil, &Error{Provider: p.name, Message: "no provider clients configured"}
	}
	start := int(p.next.Add(1)-1) % len(p.providers)
	var lastErr error
	for i := range p.providers {
		idx := (start + i) % len(p.providers)
		e, ok := p.providers[idx].(Embedder)
		if !ok {
			lastErr = &Error{Provider: p.name, Message: "provider does not support embeddings"}
			continue
		}
		res, err := e.Embed(ctx, req, model)
		if err == nil {
			return res, nil
		}
		lastErr = err
		if fatal(err) || ctx.Err() != nil {
			break
		}
	}
	return nil, lastErr
}

func (p *Pool) Raw(ctx context.Context, path, contentType string, body []byte) (*RawResponse, error) {
	if len(p.providers) == 0 {
		return nil, &Error{Provider: p.name, Message: "no provider clients configured"}
	}
	start := int(p.next.Add(1)-1) % len(p.providers)
	var lastErr error
	for i := range p.providers {
		idx := (start + i) % len(p.providers)
		r, ok := p.providers[idx].(RawCaller)
		if !ok {
			lastErr = &Error{Provider: p.name, Message: "provider does not support this endpoint"}
			continue
		}
		res, err := r.Raw(ctx, path, contentType, body)
		if err == nil {
			return res, nil
		}
		lastErr = err
		if fatal(err) || ctx.Err() != nil {
			break
		}
	}
	return nil, lastErr
}

func fatal(err error) bool {
	var pe *Error
	return errors.As(err, &pe) && pe.Fatal()
}

var _ Embedder = (*OpenAI)(nil)
var _ RawCaller = (*OpenAI)(nil)
var _ Embedder = (*Mock)(nil)
var _ RawCaller = (*Mock)(nil)
var _ Embedder = (*Pool)(nil)
var _ RawCaller = (*Pool)(nil)
