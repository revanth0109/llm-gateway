# LLM Gateway (Go)

One OpenAI-compatible endpoint in front of many models. The gateway routes each
request by policy, caches exact and similar repeats, checks prompts and
completions, and records tokens and cost per gateway key.

Built in Go. Redis stores the cache, usage counters and rate limits, so all
gateway instances share them. OpenTelemetry adds traces and metrics. Both are
optional: without Redis the gateway keeps the same data in process memory.

## Request path

```
client -> authenticate key -> rate limit -> budget check -> input guardrails
       -> route select (rules, context window, cost, weights) -> cache lookup
       -> provider call (key pool, retry / fallback chain) -> output guardrails
       -> tokens + cost + trace -> response
```

Cheap checks run first. A blocked or cached request never reaches a provider, so
it costs no tokens.

## Features

| Area | What it does |
| --- | --- |
| Providers | OpenAI-compatible (`openai`, also Groq, OpenRouter, Ollama and vLLM via `base_url`), Anthropic Messages API (`anthropic`), Google Gemini API (`gemini`), AWS Bedrock (`bedrock`, Converse API), and local `mock`. |
| Multimodal | Text and image inputs for OpenAI-compatible, Anthropic and Gemini providers (base64 data URLs and image URLs). Tool calls work on OpenAI-compatible, Bedrock, Anthropic and Gemini providers. |
| Routing | Named routes with an ordered target list. Rules send long or keyword prompts to a different route. Strategy `priority`, `cheapest` or `weighted`, set globally or per route. Targets over their context window are skipped. |
| Load balancing | Key pools: set `api_keys` or `api_key_envs` on a provider. Requests rotate over the keys, and a retryable failure moves to the next key. A weighted route picks its primary model by smooth weighted round-robin. |
| Fallback | Retry the next target on 429, timeout, network error or 5xx. A 4xx from the provider goes back to the client unchanged. |
| Caching | Exact match on model, messages and sampling parameters. Optional semantic match by text similarity finds a stored answer for a close prompt on the same model. Redis when `redis.addr` is set, else a bounded in-process LRU. Only non-streaming, low-temperature requests with no tools are cached. Cache hits cost 0 USD. |
| Guardrails | Input size limit, PII and secret detection (email, phone, SSN, card with Luhn check, API keys, private keys) with redact or block, prompt injection heuristics, output redaction and output policy patterns. Redaction happens before the cache key is computed. |
| Cost | Price table per model in USD per million tokens. Provider usage is used when present, otherwise a ~4 characters per token estimate. Spend is kept per key, per day, per model. |
| Governance | Gateway keys from `config.yaml` plus virtual keys and teams made at run time through `POST /admin/v1/keys` and `/admin/v1/teams` (memory, or Redis when set). Daily USD budgets per key and per team (402), per-key or per-team token bucket rate limits (429) and allowed routes or models (403). With Redis, limits are shared across instances. |
| Admin API | `/admin/v1/keys`, `/admin/v1/teams`, `/admin/v1/cluster`, `/admin/v1/mcp`, `/admin/v1/plugins`. Auth is the admin key (`admin.key` or `ADMIN_KEY`) or an admin OIDC session. Keys can be disabled, updated or deleted without a restart. |
| SSO | OIDC login (`/auth/login`, `/auth/callback`) with discovery, code exchange, RS256 ID token and JWKS check, domain or email allowlists, admin emails, and an HMAC-signed session cookie. |
| MCP | MCP servers over streamable HTTP (`mcp.servers`). Their tools are added to non-streaming chat requests. Tool calls to MCP tools run in a loop up to `mcp.max_iterations`, and the final answer goes back to the client. |
| Plugins | Webhook plugins on `request` and `response` events. A request plugin can block with `allow: false`; `fail_open` picks the action when a plugin cannot be reached. |
| Drop-in endpoints | OpenAI path `/v1/...` plus `/openai/v1/...`. Anthropic Messages API at `/anthropic/v1/messages` and Gemini `generateContent` / `streamGenerateContent` at `/genai/v1beta/models/{model}:{method}` (text, images, tools, streaming), so their SDKs can point `base_url` at the gateway. |
| More model kinds | `kind: embedding` for `/v1/embeddings`, `kind: image` for `/v1/images/generations`, `kind: audio` for `/v1/audio/speech` and `/v1/audio/transcriptions`. OpenAI-compatible providers and `mock` support these. |
| Cluster | Nodes send heartbeats to Redis and show in `GET /admin/v1/cluster`; a single node without Redis shows itself. |
| Logs and console | Per-key request log at `GET /v1/logs` with request ids, plus a built-in web console at `/ui` with an overview dashboard, chat playground, usage charts, request logs, key and team management, cluster nodes, MCP and plugins, and system status. |
| Observability | OTLP traces with `gen_ai.*` attributes (`gen_ai.request.model`, `gen_ai.usage.input_tokens`, `gen_ai.usage.output_tokens`) and Prometheus metrics on `/metrics`. JSON access logs. |
| Streaming | SSE pass-through. Output guardrails apply to buffered responses only. Usage is read from the final stream chunk. |
| Zero-config start | If the `-config` file is missing, the gateway starts with a built-in mock route named `default` and authentication off. |

## Run

```bash
go run ./cmd/gateway -config config.yaml
```

The example config uses the `mock` provider, so no keys are needed:

```bash
curl -sS http://127.0.0.1:8080/v1/chat/completions \
  -H 'Authorization: Bearer sk-gw-dev-0001' \
  -H 'Content-Type: application/json' \
  -d '{"model":"fast","messages":[{"role":"user","content":"hello"}]}'
```

The same request again returns `X-Gateway-Cache: hit` with cost 0. A close
rewording of the prompt can return `X-Gateway-Cache: semantic` with cost 0.

To use a real provider, set its key and call its route:

- `OPENAI_API_KEY` -> route `smart` (`gpt-4o` with `gpt-4o-mini` fallback).
- `ANTHROPIC_API_KEY` -> route `anthropic` (`claude-sonnet`).
- `GEMINI_API_KEY` -> route `gemini` (`gemini-flash`).
- AWS credentials (`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_REGION`)
  -> route `bedrock` (`amazon.nova-lite-v1:0` with `amazon.nova-pro-v1:0`
  fallback). The IAM principal needs `bedrock:InvokeModel` and
  `bedrock:InvokeModelWithResponseStream`.

For streaming add `"stream": true`.

The Anthropic drop-in endpoint works with the Anthropic Messages format:

```bash
curl -sS http://127.0.0.1:8080/anthropic/v1/messages \
  -H 'x-api-key: sk-gw-dev-0001' \
  -H 'Content-Type: application/json' \
  -d '{"model":"fast","max_tokens":64,"messages":[{"role":"user","content":"hello"}]}'
```

With a local Redis (cache, usage and rate limits go to Redis):

```bash
REDIS_ADDR=127.0.0.1:6379 go run ./cmd/gateway -config config.yaml
```

The startup log shows `redis backend in use`. To check, make one request, repeat
it (`X-Gateway-Cache: hit`), then run `redis-cli keys 'gw:*'` to see the cache
entry, the usage hashes and the rate limit bucket.

With Docker (gateway, Redis, Jaeger):

```bash
OPENAI_API_KEY=sk-... docker compose up --build
```

Jaeger UI: http://localhost:16686. Metrics: http://localhost:8080/metrics.
Dashboard: http://localhost:8080/ui.

## Endpoints

| Method | Path | Notes |
| --- | --- | --- |
| POST | `/v1/chat/completions` | OpenAI-compatible. `model` is a route name, a concrete model name, `auto`, or empty. |
| POST | `/openai/v1/chat/completions` | Same handler under the OpenAI drop-in prefix. |
| GET | `/v1/models`, `/openai/v1/models` | Lists routes. |
| GET | `/v1/usage?days=7` | Spend and tokens for the calling key, plus the last 20 requests. |
| GET | `/v1/logs?limit=50` | Request records for the calling key, newest first (max 100). |
| POST | `/anthropic/v1/messages` | Anthropic Messages drop-in: OpenAI-format translation in, Anthropic response or SSE out. |
| POST | `/genai/v1beta/models/{model}:generateContent`, `:streamGenerateContent` | Gemini drop-in. The key can be a Bearer token, `x-goog-api-key` or `?key=`. |
| GET | `/genai/v1beta/models` | Gemini-style model list. |
| POST | `/v1/embeddings`, `/openai/v1/embeddings` | Embeddings for models with `kind: embedding`. |
| POST | `/v1/images/generations` | Images for models with `kind: image`. |
| POST | `/v1/audio/speech`, `/v1/audio/transcriptions` | Text to speech and transcription for models with `kind: audio`. |
| GET/POST | `/auth/login`, `/auth/callback`, `/auth/logout`, `/auth/me` | OIDC login flow and session info. |
| GET | `/api/info` | Enabled features (auth, admin, OIDC, MCP, plugins, cluster). |
| GET/POST/PUT/DELETE | `/admin/v1/keys`, `/admin/v1/keys/{name}` | Virtual keys (admin auth). |
| GET/POST/PUT/DELETE | `/admin/v1/teams`, `/admin/v1/teams/{name}` | Teams with daily budget and rate limit (admin auth). |
| GET | `/admin/v1/cluster`, `/admin/v1/mcp`, `/admin/v1/plugins` | Cluster nodes, MCP servers and tools, plugin names (admin auth). |
| GET | `/ui` | Built-in web console. |
| GET | `/healthz` | Cache and auth status. |
| GET | `/metrics` | Prometheus text format. |

Response headers:

```
X-Gateway-Route: fast
X-Gateway-Provider: openai
X-Gateway-Model: gpt-4o-mini
X-Gateway-Cache: hit | semantic | miss | bypass
X-Gateway-Cost-USD: 0.00001200        (absent on streams)
X-Gateway-Attempts: 1
```

## Config

See `config.yaml` for a full example. `${VAR}` is expanded from the environment
at load time.

- `providers` — `type: openai` works with any OpenAI-compatible API through
  `base_url`. `type: anthropic` calls the Anthropic Messages API, `type: gemini`
  calls Google Gemini, `type: bedrock` calls AWS Bedrock (`region` is required,
  credentials come from the standard AWS chain), `type: mock` is local.
  `api_key_env` names one key. For a key pool, use `api_keys` and/or
  `api_key_envs`; requests rotate over the keys and fail over on retryable
  errors.
- `models` — a gateway model id: provider, real model id, prices, context
  window, and `weight` (default 1) for weighted routes.
- `routes` — a name, an ordered model list (also the fallback order), and an
  optional `strategy` override: `priority`, `cheapest` or `weighted`.
- `routing.rules` — first match wins when the request asks for `auto`:
  `min_prompt_tokens`, `max_prompt_tokens`, `max_prompt_chars`, `prompt_contains`.
- `cache.semantic_enabled`, `cache.semantic_threshold` (default 0.75),
  `cache.semantic_max_entries` (default 500) — control the semantic cache. It
  is in Redis when `redis.addr` is set, else in process memory.
- `keys` — gateway keys with `budget_usd`, `rate_limit_rpm`, `allowed_routes`.
  With no keys, authentication is off (logged as a warning).
- `models[].kind` — `chat` (default), `embedding`, `image` or `audio`. Non-chat
  models are called by their model name on the matching endpoint.
- `admin` — admin key for `/admin/v1/...`. A key can also come from `key_env`.
- `oidc` — issuer, client id and secret, redirect URL, allowlists, admin emails
  and `session_secret` for the signed login cookie. If `session_secret` is
  empty, the gateway makes a random secret for the process and logs a warning,
  so sessions end at restart. The client secret is never used as a fallback.
- `mcp` — enable MCP, set `max_iterations` (default 4, max 20), and list
  servers (`name`, `url`, optional `headers` and `timeout`). When the loop hits
  the limit, the gateway returns an error instead of a tool call it cannot run.
  MCP tools that share a name with a client tool are not added.
- `plugins` — webhook plugins with `url`, `events` (`request`, `response`, `*`),
  `timeout`, `headers` and `fail_open`.
- `cluster` — node id, advertised address and heartbeat `ttl` for the node list
  in Redis.

## Metrics

`gateway_requests_total`, `gateway_request_duration_seconds`,
`gateway_tokens_total`, `gateway_cost_usd_total`, `gateway_cache_requests_total`,
`gateway_guardrail_findings_total`.

## Tests

```bash
go test ./...
```

Covered: PII redaction and Luhn check, injection blocking, router rules, cost
and weighted strategies, context window filtering, LRU expiry, semantic cache
similarity and expiry (memory and Redis), cost maths, rate limiter refill, the
Redis cache, usage store and rate limiter (against an in-process Redis test
server), the full HTTP pipeline (auth, cache hit, semantic cache hit, fallback,
budget, rate limit, streaming, usage and logs endpoints, OpenAI alias,
Anthropic drop-in with streaming, Gemini drop-in with streaming, embeddings,
images and audio against the mock provider), the Admin API for keys and teams
with stored-key auth, the Bedrock, Anthropic and Gemini providers against fake
endpoints (request translation, text, images, tools, streaming, error status
mapping), the provider key pool, OIDC RS256 token and session checks, the MCP
tool list and call client, and webhook plugin decisions.

## Limits

- Semantic caching uses character-trigram similarity, not an embedding model.
- Without Redis, keys, teams, rate limits, cluster nodes and semantic cache
  entries are per process. Set `redis.addr` (or `REDIS_ADDR`) to share them.
- MCP tool calls run only for non-streaming chat requests. Streaming requests
  do not get MCP tools.
- OIDC checks RS256 ID tokens only. It does not create or store users.
- The cluster list shows live nodes and their addresses. It does not push config
  changes between nodes.
- Plugins are HTTP webhooks. They can block a request but cannot rewrite it.
- Embeddings, images and audio work through OpenAI-compatible providers and
  `mock`; Anthropic, Gemini and Bedrock models support chat only.
- Caching is on chat completions only. The token estimate is approximate until
  the provider reports usage.
- If Redis fails after startup, requests still run: the rate limiter lets them
  through and cache/usage calls log a warning.
- Output guardrails do not inspect streamed tokens as they arrive.
- The Bedrock provider handles text content and function tools only. Images,
  audio, `seed`, `n` and `response_format` are not sent to Bedrock. Anthropic
  and Gemini reject audio content parts.
- Gateway keys, admin keys and stored virtual keys are kept in plain text, in
  the config file or in Redis.
