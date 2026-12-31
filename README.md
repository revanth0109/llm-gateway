# LLM Gateway (Go)

One OpenAI-compatible endpoint in front of many models. The gateway routes each
request by policy, caches exact and similar repeats, checks prompts and
completions, and records tokens and cost per gateway key.

Built in Go. Redis stores the cache, usage counters and rate limits, so all
gateway instances share them. OpenTelemetry adds traces and metrics. Both are
optional: without Redis the gateway keeps the same data in process memory.

## Request path

```
client -> authenticate key -> rate limit -> input guardrails -> route select
       -> budget check (daily and monthly, in-flight reservation) -> cache lookup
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
| Caching | Exact match on model, messages and sampling parameters. Optional semantic match finds a stored answer for a close prompt on the same model: by text similarity, or by embedding vectors (cosine similarity) when `cache.semantic_model` names an embedding model. Redis when `redis.addr` is set, else a bounded in-process LRU. Only non-streaming, low-temperature requests with no tools are cached. Cache hits cost 0 USD. |
| Guardrails | Input size limit, PII and secret detection (email, phone, SSN, card with Luhn check, API keys, private keys) with redact or block, prompt injection heuristics, output redaction and output policy patterns. Redaction happens before the cache key is computed. Streamed replies are checked too: matching text is redacted, and an output policy match stops the stream with an SSE error event. |
| Cost | Price table per model in USD per million tokens. Provider usage is used when present, otherwise a ~4 characters per token estimate. Spend is kept per key, per day, per model. |
| Cost controls | Daily and monthly USD budgets per key and per team. Before a chat call, the gateway estimates the worst-case cost (prompt tokens with a safety margin plus the output limit) and lowers `max_tokens` to fit the remaining budget. The reserved amount is held for the request in flight, so parallel requests cannot spend the same budget. A key or team that reaches its daily or monthly budget gets 402. Keys can request a budget increase for themselves or their team with a reason; an admin approves or rejects the request. The default output limit is `budget.default_max_output_tokens` (4096). |
| Governance | Gateway keys from `config.yaml` plus virtual keys and teams made at run time through `POST /admin/v1/keys` and `/admin/v1/teams` (memory, or Redis when set). Virtual key values are stored as SHA-256 hashes and compared in constant time, so plain text keys are not kept; a new key value is returned once at creation. A key can carry `expires_at`; an expired key gets 401. Old plain text virtual keys in Redis are migrated to hashes at startup. Daily and monthly USD budgets per key and per team (402), per-key or per-team token bucket rate limits (429) and allowed routes or models (403). A virtual key can request a higher daily or monthly budget for itself or its team with a required reason (`POST /v1/budget-requests`); an admin lists pending requests and approves or rejects them, and an approval updates the key or team budget. With Redis, limits and budget requests are shared across instances. |
| Admin API | `/admin/v1/keys`, `/admin/v1/teams`, `/admin/v1/budget-requests`, `/admin/v1/audit`, `/admin/v1/reload`, `/admin/v1/cluster`, `/admin/v1/mcp`, `/admin/v1/plugins`. Auth is the admin key (`admin.key` or `ADMIN_KEY`) or an admin OIDC session. Keys can be disabled, updated or deleted without a restart. `/admin/v1/audit` lists recent key, team, budget request and config changes (memory, or Redis when set). |
| SSO | OIDC login (`/auth/login`, `/auth/callback`) with discovery, code exchange, RS256 ID token and JWKS check, domain or email allowlists, admin emails, and an HMAC-signed session cookie. |
| MCP | MCP servers over streamable HTTP (`mcp.servers`). Their tools are added to non-streaming chat requests. Tool calls to MCP tools run in a loop up to `mcp.max_iterations`, and the final answer goes back to the client. |
| Plugins | Webhook plugins on `request` and `response` events. A request plugin can block with `allow: false`; `fail_open` picks the action when a plugin cannot be reached. |
| Drop-in endpoints | OpenAI path `/v1/...` plus `/openai/v1/...`, including `/v1/responses` for the Responses API (text, images, instructions, function tools, streaming). Anthropic Messages API at `/anthropic/v1/messages` and Gemini `generateContent` / `streamGenerateContent` at `/genai/v1beta/models/{model}:{method}` (text, images, tools, streaming), so their SDKs can point `base_url` at the gateway. |
| More model kinds | `kind: embedding` for `/v1/embeddings`, `kind: image` for `/v1/images/generations`, `kind: audio` for `/v1/audio/speech` and `/v1/audio/transcriptions`. OpenAI-compatible providers and `mock` support these. |
| Cluster | Nodes send heartbeats to Redis and show in `GET /admin/v1/cluster`; a single node without Redis shows itself. |
| Logs and console | Per-key request log at `GET /v1/logs` with request ids, plus a built-in web console at `/ui` with an overview dashboard, chat playground, usage charts, request logs, key and team management, cluster nodes, MCP and plugins, and system status with the admin audit log. |
| Observability | OTLP traces with `gen_ai.*` attributes (`gen_ai.request.model`, `gen_ai.usage.input_tokens`, `gen_ai.usage.output_tokens`) and Prometheus metrics on `/metrics`. JSON access logs. |
| Streaming | SSE pass-through. Output guardrails apply to buffered responses only. Usage is read from the final stream chunk. |
| Zero-config start | If the `-config` file is missing, the gateway starts with a built-in mock route named `default` and authentication off. |

## Screenshots

Screenshots of the built-in console at `/ui`, captured with sample data.

| Overview | Overview (dark theme) |
| --- | --- |
| ![Overview](docs/screenshots/overview.png) | ![Overview dark theme](docs/screenshots/overview-dark.png) |

| Playground | Usage |
| --- | --- |
| ![Playground](docs/screenshots/playground.png) | ![Usage](docs/screenshots/usage.png) |

| Logs | Keys |
| --- | --- |
| ![Logs](docs/screenshots/logs.png) | ![Keys](docs/screenshots/keys.png) |

| Teams | Cluster and Tools |
| --- | --- |
| ![Teams](docs/screenshots/teams.png) | ![Cluster and Tools](docs/screenshots/cluster.png) |

| System |
| --- |
| ![System](docs/screenshots/system.png) |

## Setup

### Requirements

- Go 1.23 or newer.
- Optional: Redis 7 or newer, for shared cache, usage, rate limits, virtual keys,
  teams, semantic cache and cluster nodes.
- Optional: Docker and Docker Compose.
- `curl` for the examples below.

The gateway does not need Redis to start. With no Redis, all state stays in
process memory and is lost on restart.

### 1. Get the code

```bash
git clone https://github.com/revanth0109/llm-gateway.git
cd llm-gateway
go mod download
```

### 2. Build and run

```bash
go build -o bin/gateway ./cmd/gateway
./bin/gateway -config config.yaml
```

Or run from source:

```bash
make run
# same as: go run ./cmd/gateway -config config.yaml
```

On Windows, run `go run ./cmd/gateway -config config.yaml` or
`bin\gateway.exe -config config.yaml`. `make` is optional.

Other Make targets: `make build`, `make test`, `make smoke`, `make tidy`, and
`make docker`.

`-config` sets the YAML config file. The default is `config.yaml`. You can also
set the `GATEWAY_CONFIG` environment variable to change the default path. If the
config file does not exist, the gateway starts with a small built-in mock setup
(route `default`, authentication off) and logs a warning. Use that only for
local tests.

### 3. Set environment variables

`config.yaml` expands `${VAR}` placeholders from the environment when it loads.
The repo has a template for these values:

```bash
cp .env.example .env
```

Edit `.env` and fill in the values you need. The gateway does not load `.env`
by itself. Load the file into your shell before start.

Bash or Git Bash:

```bash
set -a
. ./.env
set +a
```

PowerShell:

```powershell
Get-Content .env | Where-Object { $_ -match '^[A-Za-z_][A-Za-z0-9_]*=' } | ForEach-Object {
  $name, $value = $_ -split '=', 2
  [Environment]::SetEnvironmentVariable($name, $value)
}
```

Or set variables directly for one command, for example
`OPENAI_API_KEY=sk-... go run ./cmd/gateway -config config.yaml`.

Common environment variables:

| Variable | Use |
| --- | --- |
| `GATEWAY_CONFIG` | Config file path when `-config` is not passed. Default `config.yaml`. |
| `GATEWAY_ADDR` | Listen address for `server.addr`, for example `127.0.0.1:8080`. Empty or unset uses `:8080`. |
| `OPENAI_API_KEY` | OpenAI provider key. Also used by the `smart` route. |
| `ANTHROPIC_API_KEY` | Anthropic provider key. |
| `GEMINI_API_KEY` | Google Gemini provider key. |
| `GROQ_API_KEY`, `OPENROUTER_API_KEY` | Keys for those OpenAI-compatible providers. |
| `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_REGION` | AWS Bedrock credentials. Any standard AWS source works (env vars, shared config, SSO, IAM role). |
| `REDIS_ADDR`, `REDIS_PASSWORD` | Redis for shared state, for example `127.0.0.1:6379`. Leave `REDIS_ADDR` empty for in-memory mode. |
| `ADMIN_KEY` | Admin key for `/admin/v1/...` and the console admin pages. Any non-empty value turns the Admin API on. |
| `OIDC_CLIENT_SECRET`, `SESSION_SECRET` | OIDC sign-in settings. Used only when OIDC is enabled. |
| `OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_SERVICE_NAME` | Optional OTLP HTTP trace export, for example `http://127.0.0.1:4318`. |

If a referenced variable is unset, startup logs a warning and uses an empty
value. A missing provider key does not stop startup, but calls to that provider
fail. A bad config (unknown route or model reference, bad provider type, missing
required field) stops startup and prints the list of errors.

### 4. Start with the mock provider

The example `config.yaml` includes a local `mock` provider and a development
gateway key, so no API keys are needed for the first test:

```bash
go run ./cmd/gateway -config config.yaml
```

In a second terminal, send a chat request:

```bash
curl -sS http://127.0.0.1:8080/v1/chat/completions \
  -H 'Authorization: Bearer sk-gw-dev-0001' \
  -H 'Content-Type: application/json' \
  -d '{"model":"fast","messages":[{"role":"user","content":"hello"}]}'
```

The same request again returns `X-Gateway-Cache: hit` with cost 0. A close
rewording of the prompt can return `X-Gateway-Cache: semantic` with cost 0.

Check these URLs after start:

- Health: http://127.0.0.1:8080/healthz
- Model and route list: http://127.0.0.1:8080/v1/models
- Web console: http://127.0.0.1:8080/ui
- Prometheus metrics: http://127.0.0.1:8080/metrics

For streaming, add `"stream": true` to the request body.

The Anthropic drop-in endpoint uses the Anthropic Messages format:

```bash
curl -sS http://127.0.0.1:8080/anthropic/v1/messages \
  -H 'x-api-key: sk-gw-dev-0001' \
  -H 'Content-Type: application/json' \
  -d '{"model":"fast","max_tokens":64,"messages":[{"role":"user","content":"hello"}]}'
```

The Responses API drop-in uses the OpenAI Responses format:

```bash
curl -sS http://127.0.0.1:8080/v1/responses \
  -H 'Authorization: Bearer sk-gw-dev-0001' \
  -H 'Content-Type: application/json' \
  -d '{"model":"fast","input":"hello"}'
```

### 5. Use real providers

Set the provider key, then call a route that uses that provider. In the example
config:

- `OPENAI_API_KEY` -> route `smart` (`gpt-4o` with `gpt-4o-mini` fallback).
- `ANTHROPIC_API_KEY` -> route `anthropic` (`claude-sonnet`).
- `GEMINI_API_KEY` -> route `gemini` (`gemini-flash`).
- AWS credentials -> route `bedrock` (`amazon.nova-lite-v1:0` with
  `amazon.nova-pro-v1:0` fallback). The IAM principal needs `bedrock:InvokeModel`
  and `bedrock:InvokeModelWithResponseStream`.

To use the gateway as a capped Bedrock endpoint, keep the model prices in
`models` equal to your AWS Bedrock prices, then give the key a daily budget and
allow only the `bedrock` route:

```yaml
keys:
  - name: bedrock-app
    value: "sk-gw-bedrock-0001"
    budget_usd: 5.00
    rate_limit_rpm: 60
    allowed_routes: [bedrock]
```

Requests from this key can call only the Bedrock models in that route. The
gateway caps `max_tokens` so the worst-case cost of each chat request fits the
remaining daily budget, and returns 402 when the request cannot fit. This
applies to `/v1/chat/completions`, `/v1/responses`, `/anthropic/v1/messages`,
`/genai/...` and streaming calls. Bedrock `Converse` and `ConverseStream` both
receive the capped output limit.

Note: route `fast` lists `mock-small` before `gpt-4o-mini`. With the default
`priority` strategy, `fast` stays on the mock provider. Use `smart` for OpenAI,
or reorder the `fast` model list in `config.yaml`.

To add another provider, add entries to the matching top-level sections of
`config.yaml`. This example adds an OpenAI-compatible server such as vLLM or
Ollama:

```yaml
providers:
  vllm:
    type: openai
    base_url: http://127.0.0.1:8000/v1
    api_key: local
    timeout: 120s

models:
  qwen:
    provider: vllm
    model: Qwen/Qwen2.5-7B-Instruct
    input_price_per_million: 0
    output_price_per_million: 0
    context_window: 32768

routes:
  - name: local-vllm
    models: [qwen]
```

For a key pool on one provider, set `api_keys` or `api_key_envs` on that
provider. Requests rotate over the keys and fail over on retryable errors.

### 6. Enable Redis (optional)

Redis stores the cache, usage counters, rate limits, virtual keys, teams,
semantic cache and cluster nodes, so several gateway instances share them.
Start Redis, then set its address:

```bash
REDIS_ADDR=127.0.0.1:6379 go run ./cmd/gateway -config config.yaml
```

The startup log shows `redis backend in use`. To check, make one request, repeat
it (`X-Gateway-Cache: hit`), then run `redis-cli keys 'gw:*'` to see the cache
entry, the usage hashes and the rate limit bucket. Change the key prefix with
`redis.prefix` in `config.yaml`.

If Redis cannot be reached at startup, the gateway logs `redis unavailable` and
continues with in-memory state.

To list nodes that share Redis, set this in `config.yaml`:

```yaml
cluster:
  enabled: true
  node_id: gateway-1
  advertise: 127.0.0.1:8080
  ttl: 30s
```

Start each instance with its own `node_id` and `advertise` address.

### 7. Enable the Admin API and console

Set `ADMIN_KEY` before start. Then check the Admin API:

```bash
curl -sS http://127.0.0.1:8080/admin/v1/keys -H "Authorization: Bearer $ADMIN_KEY"
```

Create a virtual key:

```bash
curl -sS -X POST http://127.0.0.1:8080/admin/v1/keys \
  -H "Authorization: Bearer $ADMIN_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"name":"mobile-app","budget_usd":5,"rate_limit_rpm":60}'
```

The response has `value` (the new key) once, and `value_hash` (its SHA-256 hex).
`GET /admin/v1/keys` returns `value_hash` only. To set a key value yourself,
send `"value"` in the body; it is hashed before it is stored.

Keys can have a daily budget (`budget_usd`) and a monthly budget
(`monthly_budget_usd`). The gateway blocks calls with 402 when either budget
is used up. A virtual key can ask for a higher budget with a reason:

```bash
curl -sS -X POST http://127.0.0.1:8080/v1/budget-requests \
  -H 'Authorization: Bearer <virtual key>' \
  -H 'Content-Type: application/json' \
  -d '{"daily_budget_usd":10,"monthly_budget_usd":100,"reason":"Launch week traffic needs more headroom"}'
```

A key must give a reason of at least 10 characters and can have only one
pending request. The new value must be higher than the current budget; leave a
field out or set it to 0 to keep that budget unchanged. Only virtual keys can
send key requests. To ask for a higher team budget, add `"team": "eng"` to the
body. The calling key must belong to that team, and a team can have only one
pending request.

```bash
curl -sS -X POST http://127.0.0.1:8080/v1/budget-requests \
  -H 'Authorization: Bearer <virtual key in team eng>' \
  -H 'Content-Type: application/json' \
  -d '{"team":"eng","daily_budget_usd":100,"monthly_budget_usd":1000,"reason":"Team launch week traffic needs more headroom"}'
```

An admin sees the requests and decides. Use `?team=eng` or `?key=app` with
`status` to filter the admin list:

```bash
curl -sS http://127.0.0.1:8080/admin/v1/budget-requests?status=pending -H "Authorization: Bearer $ADMIN_KEY"

curl -sS -X POST http://127.0.0.1:8080/admin/v1/budget-requests/<id>/approve \
  -H "Authorization: Bearer $ADMIN_KEY" -H 'Content-Type: application/json' \
  -d '{"note":"Approved for launch week"}'

curl -sS -X POST http://127.0.0.1:8080/admin/v1/budget-requests/<id>/reject \
  -H "Authorization: Bearer $ADMIN_KEY" -H 'Content-Type: application/json' \
  -d '{"note":"Use the cache first"}'
```

Approval updates the key or team budget at once. A key can list its own
requests and its team requests with `GET /v1/budget-requests`. Every request,
approval and rejection is added to the audit log. The pending check and the
creation are one atomic step, and a review claims a pending request atomically.
So two simultaneous requests cannot make two pending requests, and two admins
cannot review the same request twice.

In Redis, virtual keys use two hashes: `gw:keystore:keys` (name -> key JSON
with `value_hash`) and `gw:keystore:values` (value hash -> name). At startup,
old plain text entries are rewritten with hashes and the plain text fields are
removed. To check, run `redis-cli hgetall gw:keystore:values`. Each field must
be a 64-character SHA-256 hex string.

Keys accept an optional `expires_at` (RFC 3339, for example
`2027-01-31T00:00:00Z`). An expired key gets 401. Every key, team and config
change goes to the audit log:

```bash
curl -sS http://127.0.0.1:8080/admin/v1/audit -H "Authorization: Bearer $ADMIN_KEY"
```

To reload the config without a restart, edit `config.yaml` and send SIGHUP or
call the reload endpoint:

```bash
kill -HUP <gateway pid>
curl -sS -X POST http://127.0.0.1:8080/admin/v1/reload -H "Authorization: Bearer $ADMIN_KEY"
```

Reload applies routes, models, providers, guardrails, config keys, plugins and
MCP servers. A bad config is rejected and the old config stays active. Changes
to `server.addr`, Redis, OIDC and cluster settings need a restart.

Open http://127.0.0.1:8080/ui, click **Connection**, and enter the gateway key
(for example `sk-gw-dev-0001`) and your admin key. The browser keeps these keys
in local storage only. The console reads and changes data through the gateway
endpoints.

### 8. Enable OIDC single sign-on (optional)

Register a client in your identity provider. Set the redirect URL to the gateway
callback, for example `http://localhost:8080/auth/callback`. Then set OIDC in
`config.yaml` and the secrets in your environment:

```yaml
oidc:
  enabled: true
  issuer: https://accounts.example.com
  client_id: llm-gateway
  client_secret: "${OIDC_CLIENT_SECRET}"
  redirect_url: http://localhost:8080/auth/callback
  scopes: [openid, email, profile]
  allowed_domains: [example.com]
  allowed_emails: []
  admin_emails: [you@example.com]
  session_secret: "${SESSION_SECRET}"
  session_ttl: 24h
```

`allowed_domains` and `allowed_emails` limit who can log in. Users in
`admin_emails` get admin access. If `session_secret` is empty, the gateway makes
a random secret for the process and logs a warning, so sessions end at restart.
Start the gateway and open http://localhost:8080/auth/login. The callback is
handled at `/auth/callback`; `/auth/me` shows the current session and
`/auth/logout` ends it.

### 9. Enable MCP tools and webhook plugins (optional)

MCP servers over streamable HTTP add their tools to non-streaming chat requests:

```yaml
mcp:
  enabled: true
  max_iterations: 4
  timeout: 30s
  servers:
    - name: calc
      url: http://127.0.0.1:9000/mcp
```

Webhook plugins run on request and response events:

```yaml
plugins:
  - name: policy
    url: http://127.0.0.1:9100/check
    events: [request, response]
    timeout: 5s
    fail_open: false
```

A request plugin can block a request with `allow: false`. `fail_open` picks the
action when the webhook cannot be reached. The startup log shows enabled
features, MCP servers and plugin count.

### 10. Run with Docker (optional)

Docker Compose starts the gateway, Redis and Jaeger:

```bash
OPENAI_API_KEY=sk-... docker compose up --build
```

Then open:

- Console: http://localhost:8080/ui
- Jaeger UI: http://localhost:16686
- Metrics: http://localhost:8080/metrics

In the compose setup, the gateway gets `REDIS_ADDR`, the OTLP endpoint and
`OPENAI_API_KEY` only. To use the Admin API or other providers, add those
variables under `services.gateway.environment` in `docker-compose.yml`. For
example:

```yaml
    environment:
      ADMIN_KEY: ${ADMIN_KEY:-}
      ANTHROPIC_API_KEY: ${ANTHROPIC_API_KEY:-}
```

Then run `ADMIN_KEY=adm-local docker compose up --build`.

With plain Docker, the image bakes in `config.yaml`. Mount your own file if you
changed it:

```bash
docker build -t llm-gateway .
docker run --rm -p 8080:8080 \
  -e OPENAI_API_KEY=sk-... \
  -e ADMIN_KEY=adm-local \
  -v "$PWD/config.yaml:/config.yaml:ro" \
  llm-gateway
```

For a small standalone binary:

```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/gateway ./cmd/gateway
```

### 11. Verify and troubleshoot

Run the test suite:

```bash
go test ./...
```

Common startup checks:

| Symptom | Cause and fix |
| --- | --- |
| `invalid config:` and a list of errors | Fix the listed fields in `config.yaml`. Check route, model and provider names. |
| `environment variables referenced by config are unset` | Export the listed variables in the shell that starts the gateway. |
| `no gateway keys configured: authentication is OFF` | Add a key under `keys` in `config.yaml` or use an Admin API virtual key. |
| `provider has no API key; calls will fail upstream` | Set the provider key variable, for example `OPENAI_API_KEY`. |
| `redis unavailable, using in-memory cache and usage store` | Check `REDIS_ADDR`, Redis is running, and the password. The gateway still runs, but state is per process. |
| `401` from a chat request | Send a valid gateway key in `Authorization: Bearer ...`. Check the key is not disabled and is allowed on the route. |
| `402` or `429` from a chat request | The key or team is over its daily budget (402) or rate limit (429). |
| `401` from the console admin pages | Set the admin key in **Connection**. Start the gateway with `ADMIN_KEY` set. |
| Requests on route `fast` only use mock | `fast` lists `mock-small` first. Use `smart` or reorder the `fast` models. |
| OIDC login fails or sessions end at restart | Check issuer, client ID, secret and redirect URL. Set `SESSION_SECRET` to keep sessions across restarts. |

## Endpoints

| Method | Path | Notes |
| --- | --- | --- |
| POST | `/v1/chat/completions` | OpenAI-compatible. `model` is a route name, a concrete model name, `auto`, or empty. |
| POST | `/openai/v1/chat/completions` | Same handler under the OpenAI drop-in prefix. |
| POST | `/v1/responses`, `/openai/v1/responses` | OpenAI Responses API drop-in: text, images, instructions, function tools, streaming. No stored response state. |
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
| GET | `/admin/v1/audit` | Recent admin changes: keys, teams and config reloads (admin auth). |
| POST | `/admin/v1/reload` | Reload the config file without a restart (admin auth). |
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
  credentials come from the standard AWS chain, optional `base_url` sets the
  endpoint), `type: mock` is local.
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
  is in Redis when `redis.addr` is set, else in process memory. Set
  `cache.semantic_model` to a model with `kind: embedding` to compare embedding
  vectors by cosine similarity instead of text trigrams; a threshold of 0.8 to
  0.9 works well for embeddings.
- `keys` — gateway keys with `budget_usd` (daily), `monthly_budget_usd`,
  `rate_limit_rpm`, `allowed_routes`. With no keys, authentication is off
  (logged as a warning). Virtual keys accept `expires_at` (RFC 3339) and get
  401 after that time.
- `budget.default_max_output_tokens` — output token cap for requests from keys
  or teams with a daily budget, when the request sets no `max_tokens`. The cap
  is lowered further when the remaining budget pays for fewer tokens. Default
  4096.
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
go vet ./...
go build ./...
go test ./...
```

GitHub Actions runs a `gofmt` check and these three commands on every push and
pull request (`.github/workflows/ci.yml`). A Go file that is not formatted
fails the build.

Covered: PII redaction and Luhn check, injection blocking, router rules, cost
and weighted strategies, context window filtering, LRU expiry, semantic cache
similarity and expiry (memory and Redis), cost maths, rate limiter refill, the
Redis cache, usage store and rate limiter (against an in-process Redis test
server), the full HTTP pipeline (auth, cache hit, semantic cache hit, fallback,
budget, rate limit, streaming, usage and logs endpoints, OpenAI alias,
Anthropic drop-in with streaming, Gemini drop-in with streaming, embeddings,
images and audio against the mock provider), the Admin API for keys and teams
with stored-key auth, key hash storage and Redis migration of old plain text
keys, the Bedrock, Anthropic and Gemini providers against fake endpoints
(request translation, text, images, tools, streaming, error status mapping),
the provider key pool, OIDC RS256 token and session checks, the MCP
tool list and call client, webhook plugin decisions, virtual key expiry, the
admin audit log, the reload endpoint, the config reload handler swap (new
config takes effect, bad or missing config keeps the old handler), the gateway
with a Bedrock provider (chat, streaming and Responses API against a fake
Converse endpoint, including budget-capped `maxTokens` and a 402 before the
Bedrock call), hard budget checks (max_tokens cap, default output cap,
unlimited keys, blocked requests and in-flight budget reservation for parallel
requests, monthly limits and monthly output caps), budget increase requests
for keys and teams (required reason, validation, one pending request per key or
team, team membership check, admin approve and reject, key and team budget
update, audit entries, atomic pending target checks and single review,
concurrent request and review tests, memory and Redis stores), streaming
output guardrails, embedding-based semantic cache and the Responses API drop-in.

See [CONTRIBUTING.md](CONTRIBUTING.md) for how to send a change, and
[SECURITY.md](SECURITY.md) for how to report a security problem.

## Limits

- Semantic caching uses character-trigram similarity by default. With
  `cache.semantic_model` set, it compares embedding vectors by cosine
  similarity. An embedding call adds latency to each cacheable request. If the
  embedding call fails, the lookup falls back to text similarity.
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
- Output guardrails on streams redact each chunk and block when the text seen
  so far matches an output policy. A PII match split across two chunks is not
  redacted.
- The Responses API supports text, images, instructions, function tools and
  streaming. It does not store responses on the server, so
  `previous_response_id`, built-in tools and file inputs are not supported.
- Daily and monthly budgets are enforced before each chat call with an
  estimated prompt size (2x the token estimate plus 16) and a capped output
  limit. The final charge uses provider usage. In-flight reservations are kept
  per process: with Redis and several gateway instances, spend is shared but a
  short burst can still pass the check on two instances at the same time.
  Embedding, image and audio calls check only the spend so far. A budget
  request can only raise a budget. A virtual key and a team can each have one
  pending request at a time, also under simultaneous requests. A team request
  needs a key that belongs to that team. Config keys need a config edit
  instead. Month and day limits use UTC.
- Config reload does not change `server` (listen address, timeouts, log level),
  `redis`, `oidc` or `cluster` settings. Restart the gateway for those.
- The Bedrock provider handles text content and function tools only. Images,
  audio, `seed`, `n` and `response_format` are not sent to Bedrock. Anthropic
  and Gemini reject audio content parts.
- Gateway keys from `config.yaml` and the admin key are kept in plain text, in
  the config file or an environment variable. Virtual keys are stored as
  SHA-256 hashes. Old plain text virtual key entries in Redis are migrated to
  hashes at startup.
