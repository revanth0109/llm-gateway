// Package plugin calls webhook plugins on request and response events.
// A request plugin can block the call; a response plugin only observes it.
package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/revanth0109/llm-gateway/internal/config"
)

// Event is the JSON body sent to each plugin.
type Event struct {
	Event            string  `json:"event"`
	RequestID        string  `json:"request_id,omitempty"`
	Key              string  `json:"key,omitempty"`
	Route            string  `json:"route,omitempty"`
	Model            string  `json:"model,omitempty"`
	Prompt           string  `json:"prompt,omitempty"`
	Status           int     `json:"status,omitempty"`
	PromptTokens     int     `json:"prompt_tokens,omitempty"`
	CompletionTokens int     `json:"completion_tokens,omitempty"`
	CostUSD          float64 `json:"cost_usd,omitempty"`
}

// Decision is the JSON body a plugin may return.
type Decision struct {
	Allow   *bool  `json:"allow,omitempty"`
	Message string `json:"message,omitempty"`
}

type Runner struct {
	plugins []config.PluginConfig
	client  *http.Client
}

// New returns nil when no plugins are configured.
func New(cfgs []config.PluginConfig) *Runner {
	if len(cfgs) == 0 {
		return nil
	}
	return &Runner{plugins: cfgs, client: &http.Client{Timeout: 15 * time.Second}}
}

func (r *Runner) Names() []string {
	if r == nil {
		return nil
	}
	out := make([]string, 0, len(r.plugins))
	for _, p := range r.plugins {
		out = append(out, p.Name)
	}
	return out
}

// Run calls every plugin that listens for the event. It stops at the first
// plugin that blocks. A plugin that fails blocks only when FailOpen is false.
func (r *Runner) Run(ctx context.Context, ev Event) (bool, string) {
	if r == nil {
		return false, ""
	}
	for _, p := range r.plugins {
		if !listens(p, ev.Event) {
			continue
		}
		allow, msg, err := r.call(ctx, p, ev)
		if err != nil {
			if p.FailOpen {
				continue
			}
			return true, fmt.Sprintf("plugin %q failed: %v", p.Name, err)
		}
		if !allow {
			if msg == "" {
				msg = fmt.Sprintf("request blocked by plugin %q", p.Name)
			}
			return true, msg
		}
	}
	return false, ""
}

func listens(p config.PluginConfig, event string) bool {
	if len(p.Events) == 0 {
		return event == "request"
	}
	for _, e := range p.Events {
		if e == event || e == "*" {
			return true
		}
	}
	return false
}

func (r *Runner) call(ctx context.Context, p config.PluginConfig, ev Event) (bool, string, error) {
	raw, err := json.Marshal(ev)
	if err != nil {
		return true, "", err
	}
	timeout := p.Timeout.Duration
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodPost, p.URL, bytes.NewReader(raw))
	if err != nil {
		return true, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range p.Headers {
		req.Header.Set(k, v)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return true, "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return true, "", fmt.Errorf("status %d: %s", resp.StatusCode, string(body))
	}
	var dec Decision
	if len(bytes.TrimSpace(body)) == 0 {
		return true, "", nil
	}
	if err := json.Unmarshal(body, &dec); err != nil {
		return true, "", fmt.Errorf("bad plugin response: %w", err)
	}
	if dec.Allow == nil {
		return true, dec.Message, nil
	}
	return *dec.Allow, dec.Message, nil
}
