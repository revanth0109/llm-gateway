// Package api wires HTTP routes, authentication and middleware.
package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/freebuff/llm-gateway/internal/config"
	"github.com/freebuff/llm-gateway/internal/gateway"
	"github.com/freebuff/llm-gateway/internal/llm"
	"github.com/freebuff/llm-gateway/internal/telemetry"
)

type API struct {
	gw  *gateway.Gateway
	cfg *config.Config
	tel *telemetry.Telemetry
	log *slog.Logger
}

func New(gw *gateway.Gateway, cfg *config.Config, tel *telemetry.Telemetry, log *slog.Logger) http.Handler {
	a := &API{gw: gw, cfg: cfg, tel: tel, log: log}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", a.auth(gw.ChatCompletions))
	mux.HandleFunc("GET /v1/models", a.auth(a.models))
	mux.HandleFunc("GET /v1/usage", a.auth(a.usage))
	mux.HandleFunc("GET /healthz", a.health)
	mux.Handle("GET /metrics", tel.Metrics)
	mux.HandleFunc("/", a.notFound)

	var h http.Handler = mux
	h = otelhttp.NewHandler(h, "llm-gateway")
	h = requestID(h)
	h = accessLog(a.log, h)
	h = recoverPanic(a.log, h)
	return h
}

func (a *API) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := r.Header.Get("Authorization")
		if token == "" {
			token = r.Header.Get("X-Api-Key")
		}
		p, ok := a.gw.Authenticate(token)
		if !ok {
			writeError(w, http.StatusUnauthorized, "unauthenticated", "authentication_error", "missing or invalid gateway key")
			return
		}
		next(w, r.WithContext(gateway.WithPrincipal(r.Context(), p)))
	}
}

func (a *API) models(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": a.gw.Models()})
}

func (a *API) usage(w http.ResponseWriter, r *http.Request) {
	p, _ := gateway.PrincipalFrom(r.Context())
	days := 7
	if v := r.URL.Query().Get("days"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 90 {
			days = n
		}
	}
	s, err := a.gw.Summary(r.Context(), p.Name, days)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "usage_error", "server_error", "cannot read usage: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s)
}

func (a *API) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	status, ok := a.gw.Health(ctx)
	code := http.StatusOK
	if !ok {
		code = http.StatusServiceUnavailable
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": status,
		"auth":   a.gw.AuthEnabled(),
	})
}

func (a *API) notFound(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotFound, "not_found", "invalid_request_error", "no route for "+r.Method+" "+r.URL.Path)
}

func writeError(w http.ResponseWriter, status int, code, kind, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(llm.ErrorResponse{Error: llm.APIError{Message: msg, Type: kind, Code: code}})
}

type ctxKey string

const requestIDKey ctxKey = "request_id"

func requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-Id")
		if id == "" {
			id = "req_" + strconv.FormatInt(time.Now().UnixNano(), 36)
		}
		w.Header().Set("X-Request-Id", id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestIDKey, id)))
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func accessLog(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		if strings.HasPrefix(r.URL.Path, "/metrics") {
			return
		}
		log.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", sw.status,
			"duration_ms", time.Since(start).Milliseconds(),
			"request_id", w.Header().Get("X-Request-Id"),
			"route", w.Header().Get("X-Gateway-Route"),
			"model", w.Header().Get("X-Gateway-Model"),
			"cache", w.Header().Get("X-Gateway-Cache"),
			"cost_usd", w.Header().Get("X-Gateway-Cost-USD"),
		)
	})
}

func recoverPanic(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				log.Error("panic", "value", v, "path", r.URL.Path)
				writeError(w, http.StatusInternalServerError, "internal_error", "server_error", "internal error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}
