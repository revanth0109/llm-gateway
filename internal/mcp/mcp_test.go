package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/revanth0109/llm-gateway/internal/config"
)

func TestManagerListsAndCallsTools(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
		case "tools/list":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"add","description":"add numbers","inputSchema":{"type":"object"}}]}}`)
		case "tools/call":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"4"}]}}`)
		default:
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"no such method"}}`)
		}
	}))
	defer srv.Close()

	m := NewManager(config.MCPConfig{
		Enabled: true,
		Servers: []config.MCPServerConfig{{Name: "calc", URL: srv.URL}},
	})
	tools := m.Tools(context.Background())
	if len(tools) != 1 || tools[0].Name != "add" {
		t.Fatalf("tools = %+v", tools)
	}
	out, err := m.Call(context.Background(), "add", json.RawMessage(`{"a":2,"b":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if out != "4" {
		t.Fatalf("call output = %q", out)
	}
}
