// Package mcp is a small Model Context Protocol client. It lists tools from
// configured servers over streamable HTTP and calls them for the gateway.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/revanth0109/llm-gateway/internal/config"
)

// Tool is one tool exposed by an MCP server.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

type server struct {
	name    string
	url     string
	headers map[string]string
	timeout time.Duration

	initMu   sync.Mutex
	initDone bool

	mu        sync.Mutex
	sessionID string
	nextID    int64
}

// Manager lists and calls tools across MCP servers. The tool list is cached
// for 30 seconds, or retried after 10 seconds when a server fails.
type Manager struct {
	servers []*server
	maxIter int

	refreshMu sync.Mutex

	mu          sync.Mutex
	tools       []Tool
	bindings    map[string]binding
	nextRefresh time.Time
}

type binding struct {
	server *server
	name   string
}

func NewManager(cfg config.MCPConfig) *Manager {
	if !cfg.Enabled || len(cfg.Servers) == 0 {
		return nil
	}
	timeout := cfg.Timeout.Duration
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	maxIter := cfg.MaxIterations
	if maxIter <= 0 {
		maxIter = 4
	}
	m := &Manager{maxIter: maxIter, bindings: map[string]binding{}}
	for _, s := range cfg.Servers {
		st := s.Timeout.Duration
		if st <= 0 {
			st = timeout
		}
		m.servers = append(m.servers, &server{name: s.Name, url: s.URL, headers: s.Headers, timeout: st})
	}
	return m
}

func (m *Manager) MaxIterations() int {
	if m == nil {
		return 0
	}
	return m.maxIter
}

func (m *Manager) ServerNames() []string {
	if m == nil {
		return nil
	}
	out := make([]string, 0, len(m.servers))
	for _, s := range m.servers {
		out = append(out, s.name)
	}
	return out
}

// Tools returns the merged tool list from all servers.
func (m *Manager) Tools(ctx context.Context) []Tool {
	if m == nil {
		return nil
	}
	if tools, ok := m.cached(); ok {
		return tools
	}
	m.refreshMu.Lock()
	defer m.refreshMu.Unlock()
	if tools, ok := m.cached(); ok {
		return tools
	}
	m.refresh(ctx)
	tools, _ := m.cached()
	return tools
}

func (m *Manager) cached() ([]Tool, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.nextRefresh.IsZero() || time.Now().After(m.nextRefresh) {
		return nil, false
	}
	return append([]Tool(nil), m.tools...), true
}

func (m *Manager) refresh(ctx context.Context) {
	var tools []Tool
	bindings := map[string]binding{}
	failed := false
	for _, s := range m.servers {
		list, err := s.listTools(ctx)
		if err != nil {
			failed = true
			continue
		}
		for _, t := range list {
			orig := t.Name
			exposed := orig
			if _, taken := bindings[exposed]; taken {
				exposed = s.name + "__" + orig
			}
			t.Name = exposed
			bindings[exposed] = binding{server: s, name: orig}
			tools = append(tools, t)
		}
	}
	next := time.Now().Add(30 * time.Second)
	if failed {
		next = time.Now().Add(10 * time.Second)
	}
	m.mu.Lock()
	m.tools, m.bindings, m.nextRefresh = tools, bindings, next
	m.mu.Unlock()
}

// Call runs an MCP tool and returns its text output.
func (m *Manager) Call(ctx context.Context, name string, args json.RawMessage) (string, error) {
	if m == nil {
		return "", fmt.Errorf("mcp is not enabled")
	}
	m.mu.Lock()
	b, ok := m.bindings[name]
	m.mu.Unlock()
	if !ok {
		return "", fmt.Errorf("unknown mcp tool %q", name)
	}
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	result, err := b.server.rpc(ctx, "tools/call", map[string]any{"name": b.name, "arguments": args})
	if err != nil {
		return "", err
	}
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if json.Unmarshal(result, &out) == nil && len(out.Content) > 0 {
		var sb strings.Builder
		for _, c := range out.Content {
			if c.Text != "" {
				sb.WriteString(c.Text)
			}
		}
		text := sb.String()
		if out.IsError {
			text = "tool error: " + text
		}
		return text, nil
	}
	var buf bytes.Buffer
	if json.Compact(&buf, result) == nil {
		return buf.String(), nil
	}
	return string(result), nil
}

func (s *server) listTools(ctx context.Context) ([]Tool, error) {
	var out []Tool
	cursor := ""
	for page := 0; page < 10; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := s.rpc(ctx, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var res struct {
			Tools      []Tool `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, err
		}
		out = append(out, res.Tools...)
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
	}
	return out, nil
}

func (s *server) nextRequestID() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	return s.nextID
}

func (s *server) rpc(ctx context.Context, method string, params any) (json.RawMessage, error) {
	s.ensureInit(ctx)
	body := map[string]any{"jsonrpc": "2.0", "id": s.nextRequestID(), "method": method}
	if params != nil {
		body["params"] = params
	}
	raw, err := s.post(ctx, body)
	if err != nil {
		return nil, err
	}
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	if env.Error != nil {
		return nil, fmt.Errorf("mcp %s: %s", method, env.Error.Message)
	}
	return env.Result, nil
}

func (s *server) ensureInit(ctx context.Context) {
	s.initMu.Lock()
	defer s.initMu.Unlock()
	if s.initDone {
		return
	}
	raw, err := s.post(ctx, map[string]any{
		"jsonrpc": "2.0",
		"id":      s.nextRequestID(),
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-03-26",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "llm-gateway", "version": "1.0"},
		},
	})
	if err != nil || len(raw) == 0 {
		return
	}
	_, _ = s.post(ctx, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	s.initDone = true
}

func (s *server) post(ctx context.Context, body map[string]any) (json.RawMessage, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	tctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodPost, s.url, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range s.headers {
		req.Header.Set(k, v)
	}
	s.mu.Lock()
	sid := s.sessionID
	s.mu.Unlock()
	if sid != "" {
		req.Header.Set("Mcp-Session-Id", sid)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		s.mu.Lock()
		s.sessionID = sid
		s.mu.Unlock()
	}
	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
		return nil, nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("mcp server %s status %d: %s", s.name, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		return sseResult(raw)
	}
	return raw, nil
}

// sseResult pulls the JSON-RPC result out of an SSE response body.
func sseResult(raw []byte) (json.RawMessage, error) {
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64*1024), 8<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "" || data == "[DONE]" || !json.Valid([]byte(data)) {
			continue
		}
		var probe struct {
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal([]byte(data), &probe) == nil && (len(probe.Result) > 0 || len(probe.Error) > 0) {
			return json.RawMessage(data), nil
		}
	}
	return nil, fmt.Errorf("mcp server returned no data")
}
