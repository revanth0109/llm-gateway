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

	"github.com/revanth0109/llm-gateway/internal/audit"
	"github.com/revanth0109/llm-gateway/internal/budgetreq"
	"github.com/revanth0109/llm-gateway/internal/cluster"
	"github.com/revanth0109/llm-gateway/internal/config"
	"github.com/revanth0109/llm-gateway/internal/gateway"
	"github.com/revanth0109/llm-gateway/internal/keystore"
	"github.com/revanth0109/llm-gateway/internal/llm"
	"github.com/revanth0109/llm-gateway/internal/mcp"
	"github.com/revanth0109/llm-gateway/internal/oidc"
	"github.com/revanth0109/llm-gateway/internal/plugin"
	"github.com/revanth0109/llm-gateway/internal/telemetry"
)

// Services holds the optional run-time services of the HTTP API.
type Services struct {
	Audit          audit.Store
	Reload         func() error
	Keys           keystore.Store
	BudgetRequests budgetreq.Store
	OIDC           *oidc.Provider
	Cluster        *cluster.Registry
	MCP            *mcp.Manager
	Plugins        *plugin.Runner
}

type API struct {
	gw         *gateway.Gateway
	cfg        *config.Config
	tel        *telemetry.Telemetry
	log        *slog.Logger
	keys       keystore.Store
	budgetReqs budgetreq.Store

	audit   audit.Store
	reload  func() error
	oidc    *oidc.Provider
	cluster *cluster.Registry
	mcp     *mcp.Manager
	plugins *plugin.Runner
}

func New(gw *gateway.Gateway, cfg *config.Config, tel *telemetry.Telemetry, log *slog.Logger, s Services) http.Handler {
	if s.Keys == nil {
		s.Keys = gw.KeyStore()
	}
	if s.Audit == nil {
		s.Audit = audit.NewMemory()
	}
	if s.BudgetRequests == nil {
		s.BudgetRequests = budgetreq.NewMemory()
	}
	a := &API{gw: gw, cfg: cfg, tel: tel, log: log, keys: s.Keys, budgetReqs: s.BudgetRequests, audit: s.Audit, reload: s.Reload, oidc: s.OIDC, cluster: s.Cluster, mcp: s.MCP, plugins: s.Plugins}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", a.auth(gw.ChatCompletions))
	mux.HandleFunc("POST /openai/v1/chat/completions", a.auth(gw.ChatCompletions))
	mux.HandleFunc("POST /v1/responses", a.auth(a.responses))
	mux.HandleFunc("POST /openai/v1/responses", a.auth(a.responses))
	mux.HandleFunc("POST /v1/embeddings", a.auth(gw.Embeddings))
	mux.HandleFunc("POST /openai/v1/embeddings", a.auth(gw.Embeddings))
	mux.HandleFunc("POST /v1/images/generations", a.auth(gw.Images))
	mux.HandleFunc("POST /openai/v1/images/generations", a.auth(gw.Images))
	mux.HandleFunc("POST /v1/audio/speech", a.auth(gw.AudioSpeech))
	mux.HandleFunc("POST /openai/v1/audio/speech", a.auth(gw.AudioSpeech))
	mux.HandleFunc("POST /v1/audio/transcriptions", a.auth(gw.AudioTranscriptions))
	mux.HandleFunc("POST /openai/v1/audio/transcriptions", a.auth(gw.AudioTranscriptions))
	mux.HandleFunc("GET /v1/models", a.auth(a.models))
	mux.HandleFunc("GET /openai/v1/models", a.auth(a.models))
	mux.HandleFunc("GET /v1/usage", a.auth(a.usage))
	mux.HandleFunc("GET /v1/logs", a.auth(a.logs))
	mux.HandleFunc("POST /v1/budget-requests", a.auth(a.createBudgetRequest))
	mux.HandleFunc("GET /v1/budget-requests", a.auth(a.listMyBudgetRequests))
	mux.HandleFunc("POST /anthropic/v1/messages", a.auth(a.anthropicMessages))
	mux.HandleFunc("POST /genai/v1beta/models/{action}", a.auth(a.geminiGenerate))
	mux.HandleFunc("GET /genai/v1beta/models", a.auth(a.geminiModels))
	mux.HandleFunc("GET /auth/login", a.authLogin)
	mux.HandleFunc("GET /auth/callback", a.authCallback)
	mux.HandleFunc("GET /auth/logout", a.authLogout)
	mux.HandleFunc("POST /auth/logout", a.authLogout)
	mux.HandleFunc("GET /auth/me", a.authMe)
	mux.HandleFunc("GET /api/info", a.info)
	mux.HandleFunc("GET /admin/v1/keys", a.adminAuth(a.adminListKeys))
	mux.HandleFunc("POST /admin/v1/keys", a.adminAuth(a.adminCreateKey))
	mux.HandleFunc("GET /admin/v1/keys/{name}", a.adminAuth(a.adminGetKey))
	mux.HandleFunc("PUT /admin/v1/keys/{name}", a.adminAuth(a.adminUpdateKey))
	mux.HandleFunc("DELETE /admin/v1/keys/{name}", a.adminAuth(a.adminDeleteKey))
	mux.HandleFunc("GET /admin/v1/teams", a.adminAuth(a.adminListTeams))
	mux.HandleFunc("POST /admin/v1/teams", a.adminAuth(a.adminCreateTeam))
	mux.HandleFunc("GET /admin/v1/teams/{name}", a.adminAuth(a.adminGetTeam))
	mux.HandleFunc("PUT /admin/v1/teams/{name}", a.adminAuth(a.adminUpdateTeam))
	mux.HandleFunc("DELETE /admin/v1/teams/{name}", a.adminAuth(a.adminDeleteTeam))
	mux.HandleFunc("GET /admin/v1/budget-requests", a.adminAuth(a.adminListBudgetRequests))
	mux.HandleFunc("POST /admin/v1/budget-requests/{id}/approve", a.adminAuth(a.adminApproveBudgetRequest))
	mux.HandleFunc("POST /admin/v1/budget-requests/{id}/reject", a.adminAuth(a.adminRejectBudgetRequest))
	mux.HandleFunc("GET /admin/v1/audit", a.adminAuth(a.adminAudit))
	mux.HandleFunc("POST /admin/v1/reload", a.adminAuth(a.adminReload))
	mux.HandleFunc("GET /admin/v1/cluster", a.adminAuth(a.adminCluster))
	mux.HandleFunc("GET /admin/v1/mcp", a.adminAuth(a.adminMCP))
	mux.HandleFunc("GET /admin/v1/plugins", a.adminAuth(a.adminPlugins))
	mux.HandleFunc("GET /healthz", a.health)
	mux.Handle("GET /metrics", tel.Metrics)
	mux.HandleFunc("GET /ui", a.ui)
	mux.HandleFunc("/", a.notFound)

	var h http.Handler = mux
	h = otelhttp.NewHandler(h, "llm-gateway")
	h = requestID(h)
	h = accessLog(a.log, h)
	h = recoverPanic(a.log, h)
	return h
}

func bearerToken(r *http.Request) string {
	token := r.Header.Get("Authorization")
	if token == "" {
		token = r.Header.Get("X-Api-Key")
	}
	if token == "" {
		token = r.Header.Get("x-goog-api-key")
	}
	if token == "" {
		token = r.URL.Query().Get("key")
	}
	return token
}

func (a *API) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := a.gw.Authenticate(r.Context(), bearerToken(r))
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
	s.Team = p.Team
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s)
}

func (a *API) logs(w http.ResponseWriter, r *http.Request) {
	p, _ := gateway.PrincipalFrom(r.Context())
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	recs, err := a.gw.Logs(r.Context(), p.Name, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "logs_error", "server_error", "cannot read logs: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": recs})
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
		"auth":   a.gw.AuthEnabled(r.Context()),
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

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONStatus(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-Id")
		if id == "" {
			id = "req_" + strconv.FormatInt(time.Now().UnixNano(), 36)
		}
		w.Header().Set("X-Request-Id", id)
		next.ServeHTTP(w, r.WithContext(gateway.WithRequestID(r.Context(), id)))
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

func (s *statusWriter) Unwrap() http.ResponseWriter {
	return s.ResponseWriter
}

func accessLog(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		if skipAccessLog(r.URL.Path) {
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

func skipAccessLog(path string) bool {
	if strings.HasPrefix(path, "/metrics") {
		return true
	}
	if path == "/healthz" || path == "/ui" || strings.HasPrefix(path, "/ui/") {
		return true
	}
	return false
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
