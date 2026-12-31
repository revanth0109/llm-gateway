package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/revanth0109/llm-gateway/internal/api"
	"github.com/revanth0109/llm-gateway/internal/cache"
	"github.com/revanth0109/llm-gateway/internal/config"
	"github.com/revanth0109/llm-gateway/internal/gateway"
	"github.com/revanth0109/llm-gateway/internal/guardrails"
	"github.com/revanth0109/llm-gateway/internal/router"
	"github.com/revanth0109/llm-gateway/internal/telemetry"
	"github.com/revanth0109/llm-gateway/internal/usage"
)

func writeReloadConfig(t *testing.T, path, prefix string) {
	t.Helper()
	raw := fmt.Sprintf(`providers:
  mock:
    type: mock
    reply_prefix: %q
models:
  mock-small:
    provider: mock
    model: mock-small
routes:
  - name: fast
    models: [mock-small]
routing:
  default: fast
keys:
  - name: dev
    value: "sk-gw-reload"
    allowed_routes: ["*"]
admin:
  key: "adm-reload"
`, prefix)
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
}

// testBuildHandler builds a real API handler from one config, using the mock
// provider. It mirrors what main does during initial start and reload.
func testBuildHandler(tel *telemetry.Telemetry, log *slog.Logger) func(*config.Config) (http.Handler, int, error) {
	return func(c *config.Config) (http.Handler, int, error) {
		rt, err := router.New(c)
		if err != nil {
			return nil, 0, err
		}
		guard, err := guardrails.New(c.Guardrails)
		if err != nil {
			return nil, 0, err
		}
		providers, err := buildProviders(context.Background(), c, log)
		if err != nil {
			return nil, 0, err
		}
		gw := gateway.New(gateway.Deps{
			Config: c, Router: rt, Providers: providers,
			Cache: cache.NewMemory(c.Cache.MaxEntries), Guard: guard,
			Usage: usage.NewMemory(), Telemetry: tel, Log: log,
		})
		return api.New(gw, c, tel, log, api.Services{}), len(rt.Routes()), nil
	}
}

func TestConfigReloadSwapsHandler(t *testing.T) {
	ctx := context.Background()
	tel, err := telemetry.Setup(ctx, telemetry.Config{ServiceName: "reload-test"})
	if err != nil {
		t.Fatal(err)
	}
	defer tel.Shutdown(ctx)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	writeReloadConfig(t, path, "first")

	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	build := testBuildHandler(tel, log)
	store := &handlerStore{}
	rl := &reloadable{store: store, path: path, build: build, log: log}
	initial, _, err := build(cfg)
	if err != nil {
		t.Fatal(err)
	}
	store.set(initial)

	srv := httptest.NewServer(store)
	defer srv.Close()

	ask := func(prefix string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/chat/completions",
			strings.NewReader(`{"model":"fast","messages":[{"role":"user","content":"hi"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-gw-reload")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, body = %s", resp.StatusCode, raw)
		}
		if !strings.Contains(string(raw), prefix) {
			t.Fatalf("response %q does not contain %q", raw, prefix)
		}
	}

	ask("first")

	// Invalid YAML keeps the old handler.
	if err := os.WriteFile(path, []byte("providers: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rl.Reload(); err == nil {
		t.Fatal("reload of invalid YAML should fail")
	}
	ask("first")

	// A missing file keeps the old handler.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := rl.Reload(); err == nil {
		t.Fatal("reload of missing file should fail")
	}
	ask("first")

	// A valid new config swaps in a new handler.
	writeReloadConfig(t, path, "second")
	if err := rl.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	ask("second")
}

func TestConfigReloadKeepsHandlerOnBuildError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	writeReloadConfig(t, path, "first")

	store := &handlerStore{}
	store.set(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "old handler")
	}))
	rl := &reloadable{
		store: store,
		path:  path,
		build: func(*config.Config) (http.Handler, int, error) {
			return nil, 0, errors.New("build failed")
		},
	}
	if err := rl.Reload(); err == nil {
		t.Fatal("reload with a failing build should return an error")
	}

	rec := httptest.NewRecorder()
	store.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Body.String() != "old handler" {
		t.Fatalf("handler after failed build = %q, want old handler", rec.Body.String())
	}
}
