package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"time"

	"github.com/revanth0109/llm-gateway/internal/provider"
	"github.com/revanth0109/llm-gateway/internal/router"
	"github.com/revanth0109/llm-gateway/internal/usage"
)

// capabilityTarget resolves a model or route name to the first target of the
// requested kind (embedding, image, audio) and returns its provider.
func (g *Gateway) capabilityTarget(name, kind string) (router.Target, provider.Provider, error) {
	_, targets, err := g.router.Resolve(name, 0, "")
	if err != nil {
		return router.Target{}, nil, err
	}
	for _, t := range targets {
		if t.Kind == kind {
			prov, ok := g.providers[t.Provider]
			if !ok {
				return router.Target{}, nil, fmt.Errorf("provider %q is not configured", t.Provider)
			}
			return t, prov, nil
		}
	}
	return router.Target{}, nil, fmt.Errorf("model %q does not support %s", name, kind)
}

// capabilityStart checks the principal and the rate limit of a non-chat call.
func (g *Gateway) capabilityStart(w http.ResponseWriter, r *http.Request) (Principal, bool) {
	principal, ok := PrincipalFrom(r.Context())
	if !ok {
		g.writeError(w, http.StatusUnauthorized, "unauthenticated", "authentication_error", "missing or invalid gateway key")
		return Principal{}, false
	}
	if !g.limiter.Allow(r.Context(), principal.Name, principal.RateLimitRPM) {
		g.writeError(w, http.StatusTooManyRequests, "rate_limit_exceeded", "rate_limit_error", "too many requests for this gateway key")
		return Principal{}, false
	}
	return principal, true
}

func (g *Gateway) billCapability(ctx context.Context, started time.Time, principalName, team, routeName string, target router.Target, in, out int, spend float64, status int) {
	now := g.now()
	rec := usage.Record{
		RequestID: RequestIDFrom(ctx), Key: principalName, Route: routeName,
		Model: target.Key, Provider: target.Provider, Status: status,
		PromptTokens: in, CompletionTokens: out, CostUSD: spend,
		LatencyMS: now.Sub(started).Milliseconds(), At: now, Cache: "bypass",
	}
	ctx = context.WithoutCancel(ctx)
	_ = g.usage.Add(ctx, rec)
	if team != "" {
		teamRec := rec
		teamRec.Key = "team:" + team
		teamRec.RequestID = ""
		_ = g.usage.Add(ctx, teamRec)
	}
}

func (g *Gateway) checkCapability(ctx context.Context, w http.ResponseWriter, principal Principal, name, kind string) (router.Target, provider.Provider, bool) {
	if msg, over := g.budgetBlocked(ctx, principal); over {
		g.writeError(w, http.StatusPaymentRequired, "budget_exceeded", "insufficient_quota", msg)
		return router.Target{}, nil, false
	}
	target, prov, err := g.capabilityTarget(name, kind)
	if err != nil {
		g.writeError(w, http.StatusBadRequest, "unknown_model", "invalid_request_error", err.Error())
		return router.Target{}, nil, false
	}
	return target, prov, true
}

func (g *Gateway) readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, g.cfg.Server.MaxBodyBytes+1))
	if err != nil {
		g.writeError(w, http.StatusBadRequest, "invalid_body", "invalid_request_error", "cannot read request body")
		return nil, false
	}
	if int64(len(body)) > g.cfg.Server.MaxBodyBytes {
		g.writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "invalid_request_error", "request body is too large")
		return nil, false
	}
	return body, true
}

// Embeddings handles POST /v1/embeddings.
func (g *Gateway) Embeddings(w http.ResponseWriter, r *http.Request) {
	started := g.now()
	principal, ok := g.capabilityStart(w, r)
	if !ok {
		return
	}
	body, ok := g.readBody(w, r)
	if !ok {
		return
	}
	var req provider.EmbeddingRequest
	if err := json.Unmarshal(body, &req); err != nil {
		g.writeError(w, http.StatusBadRequest, "invalid_json", "invalid_request_error", "request body is not valid JSON: "+err.Error())
		return
	}
	target, prov, ok := g.checkCapability(r.Context(), w, principal, req.Model, "embedding")
	if !ok {
		return
	}
	emb, ok := prov.(provider.Embedder)
	if !ok {
		g.writeError(w, http.StatusBadRequest, "unsupported", "invalid_request_error", "selected provider does not support embeddings")
		return
	}
	resp, err := emb.Embed(r.Context(), &req, target.Model)
	if err != nil {
		g.writeCapabilityError(w, err)
		g.billCapability(r.Context(), started, principal.Name, principal.Team, req.Model, target, 0, 0, 0, capabilityStatus(err))
		return
	}
	in := 0
	if resp.Usage != nil {
		in = resp.Usage.PromptTokens
	}
	spend := g.costs.Cost(target.Key, in, 0)
	g.setResponseHeaders(w, req.Model, target.Provider, target.Model, "bypass", spend, 1)
	g.billCapability(r.Context(), started, principal.Name, principal.Team, req.Model, target, in, 0, spend, http.StatusOK)
	g.writeJSON(w, http.StatusOK, resp)
}

// Images handles POST /v1/images/generations with a JSON body.
func (g *Gateway) Images(w http.ResponseWriter, r *http.Request) {
	g.rawJSON(w, r, "image", "/images/generations")
}

// AudioSpeech handles POST /v1/audio/speech with a JSON body.
func (g *Gateway) AudioSpeech(w http.ResponseWriter, r *http.Request) {
	g.rawJSON(w, r, "audio", "/audio/speech")
}

func (g *Gateway) rawJSON(w http.ResponseWriter, r *http.Request, kind, path string) {
	started := g.now()
	principal, ok := g.capabilityStart(w, r)
	if !ok {
		return
	}
	body, ok := g.readBody(w, r)
	if !ok {
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		g.writeError(w, http.StatusBadRequest, "invalid_json", "invalid_request_error", "request body is not valid JSON: "+err.Error())
		return
	}
	model, _ := payload["model"].(string)
	target, prov, ok := g.checkCapability(r.Context(), w, principal, model, kind)
	if !ok {
		return
	}
	raw, ok := prov.(provider.RawCaller)
	if !ok {
		g.writeError(w, http.StatusBadRequest, "unsupported", "invalid_request_error", "selected provider does not support this endpoint")
		return
	}
	payload["model"] = target.Model
	forward, _ := json.Marshal(payload)
	res, err := raw.Raw(r.Context(), path, "application/json", forward)
	if err != nil {
		g.writeCapabilityError(w, err)
		g.billCapability(r.Context(), started, principal.Name, principal.Team, model, target, 0, 0, 0, capabilityStatus(err))
		return
	}
	g.forwardRaw(w, model, target, res)
	g.billCapability(r.Context(), started, principal.Name, principal.Team, model, target, 0, 0, 0, http.StatusOK)
}

func (g *Gateway) forwardRaw(w http.ResponseWriter, model string, target router.Target, res *provider.RawResponse) {
	g.setResponseHeaders(w, model, target.Provider, target.Model, "bypass", 0, 1)
	w.Header().Set("X-Gateway-Cost-USD", "0.00000000")
	if res.ContentType != "" {
		w.Header().Set("Content-Type", res.ContentType)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(res.Body)
}

// AudioTranscriptions handles POST /v1/audio/transcriptions with a multipart
// body. It forwards the file and replaces the model field with the upstream
// model id.
func (g *Gateway) AudioTranscriptions(w http.ResponseWriter, r *http.Request) {
	started := g.now()
	principal, ok := g.capabilityStart(w, r)
	if !ok {
		return
	}
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	boundary := params["boundary"]
	if err != nil || boundary == "" {
		g.writeError(w, http.StatusBadRequest, "invalid_body", "invalid_request_error", "content type must be multipart/form-data")
		return
	}
	raw, ok := g.readBody(w, r)
	if !ok {
		return
	}
	mr := multipart.NewReader(bytes.NewReader(raw), boundary)
	model := ""
	type part struct {
		header  textproto.MIMEHeader
		content []byte
	}
	var parts []part
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			g.writeError(w, http.StatusBadRequest, "invalid_body", "invalid_request_error", "cannot read multipart body")
			return
		}
		content, _ := io.ReadAll(p)
		if p.FormName() == "model" {
			model = strings.TrimSpace(string(content))
		}
		parts = append(parts, part{header: p.Header, content: content})
		_ = p.Close()
	}
	if model == "" {
		g.writeError(w, http.StatusBadRequest, "invalid_request", "invalid_request_error", "model field is required")
		return
	}
	target, prov, ok := g.checkCapability(r.Context(), w, principal, model, "audio")
	if !ok {
		return
	}
	rawProv, ok := prov.(provider.RawCaller)
	if !ok {
		g.writeError(w, http.StatusBadRequest, "unsupported", "invalid_request_error", "selected provider does not support this endpoint")
		return
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, p := range parts {
		name := ""
		if cd := p.header["Content-Disposition"]; len(cd) > 0 {
			_, dispParams, _ := mime.ParseMediaType(cd[0])
			name = dispParams["name"]
		}
		wPart, err := mw.CreatePart(p.header)
		if err != nil {
			continue
		}
		if name == "model" {
			_, _ = wPart.Write([]byte(target.Model))
		} else {
			_, _ = wPart.Write(p.content)
		}
	}
	_ = mw.Close()
	res, err := rawProv.Raw(r.Context(), "/audio/transcriptions", mw.FormDataContentType(), buf.Bytes())
	if err != nil {
		g.writeCapabilityError(w, err)
		g.billCapability(r.Context(), started, principal.Name, principal.Team, model, target, 0, 0, 0, capabilityStatus(err))
		return
	}
	g.forwardRaw(w, model, target, res)
	g.billCapability(r.Context(), started, principal.Name, principal.Team, model, target, 0, 0, 0, http.StatusOK)
}

func capabilityError(err error) (int, string, string) {
	status, code, msg := http.StatusBadGateway, "upstream_error", err.Error()
	var pe *provider.Error
	if errors.As(err, &pe) {
		if pe.Status > 0 {
			status = pe.Status
		}
		if pe.Message != "" {
			msg = pe.Message
		}
		if pe.Fatal() {
			code = "upstream_rejected"
		}
	}
	return status, code, msg
}

func (g *Gateway) writeCapabilityError(w http.ResponseWriter, err error) {
	status, code, msg := capabilityError(err)
	g.writeError(w, status, code, "upstream_error", msg)
}

func capabilityStatus(err error) int {
	status, _, _ := capabilityError(err)
	return status
}
