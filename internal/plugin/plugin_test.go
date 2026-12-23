package plugin

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/revanth0109/llm-gateway/internal/config"
)

func TestRunnerBlocksAndAllows(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), `"event":"request"`) {
			_, _ = io.WriteString(w, `{"allow":false,"message":"blocked by policy"}`)
			return
		}
		_, _ = io.WriteString(w, `{"allow":true}`)
	}))
	defer srv.Close()

	r := New([]config.PluginConfig{{Name: "policy", URL: srv.URL, Events: []string{"request", "response"}}})
	blocked, msg := r.Run(context.Background(), Event{Event: "request", Key: "k", Prompt: "hi"})
	if !blocked || !strings.Contains(msg, "blocked by policy") {
		t.Fatalf("request run = %v %q", blocked, msg)
	}
	blocked, msg = r.Run(context.Background(), Event{Event: "response", Key: "k", Status: 200})
	if blocked {
		t.Fatalf("response run blocked: %q", msg)
	}
}
