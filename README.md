# LLM Gateway (Go)

One OpenAI-compatible endpoint in front of many models. The gateway routes each
request by policy, caches exact repeats, checks prompts and completions, and
records tokens and cost per gateway key.

Built in Go. Redis stores the cache, usage counters and rate limits, so all
gateway instances share them. OpenTelemetry adds traces and metrics. Both are
optional: without Redis the gateway keeps the same data in process memory.

## Request path

```
client -> authenticate key -> rate limit -> budget check -> input guardrails
       -> route select (rules, context window, cost) -> cache lookup
       -> provider call (retry / fallback chain) -> output guardrails
       -> tokens + cost + trace -> response
```

Cheap checks run first. A blocked or cached request never reaches a provider, so
it costs no tokens.

## Features

| Area | What it does |
| --- | --- |
| Routing | Named routes with an ordered target list. Rules send long or keyword prompts to a different route. Strategy `priority` or `cheapest`. Targets over their context window are skipped. |
| Fallback | Retry the next target on 429, timeout, network error or 5xx. A 4xx from the provider goes back to the client unchanged. |
| Caching | Exact match on model, messages and sampling parameters. Redis when `redis.addr` is set, else a bounded in-process LRU. Only non-streaming, low-temperature requests with no tools are cached. Cache hits cost 0 USD. |
| Guardrails | Input size limit, PII and secret detection (email, phone, SSN, card with Luhn check, API keys, private keys) with redact or block, prompt injection heuristics, output redaction and output policy patterns. Redaction happens before the cache key is computed. |
| Cost | Price table per model in USD per million tokens. Provider usage is used when present, otherwise a ~4 characters per token estimate. Spend is kept per key, per day, per model. |
| Budgets and limits | Daily USD budget per key (402 when used up) and per-key token bucket rate limit (429). With Redis, rate limits are shared across instances. |
| Observability | OTLP traces with `gen_ai.*` attributes (`gen_ai.request.model`, `gen_ai.usage.input_tokens`, `gen_ai.usage.output_tokens`) and Prometheus metrics on `/metrics`. JSON access logs. |
| Streaming | SSE pass-through. Output guardrails apply to buffered responses only. Usage is read from the final stream chunk. |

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

The same request again returns `X-Gateway-Cache: hit` with cost 0.

To use a real provider, set `OPENAI_API_KEY` and call route `smart` (gpt-4o with
gpt-4o-mini fallback). For streaming add `"stream": true`.

To use AWS Bedrock, set AWS credentials (for example `AWS_ACCESS_KEY_ID`,
`AWS_SECRET_ACCESS_KEY` and `AWS_REGION`) and call route `bedrock`
(`amazon.nova-lite-v1:0` with `amazon.nova-pro-v1:0` fallback). The provider
uses the Bedrock Converse API and the standard AWS credential chain (env vars,
shared config files, SSO or an IAM role). The IAM principal needs
`bedrock:InvokeModel` and `bedrock:InvokeModelWithResponseStream`.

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

## Endpoints

| Method | Path | Notes |
| --- | --- | --- |
| POST | `/v1/chat/completions` | OpenAI-compatible. `model` is a route name, a concrete model name, `auto`, or empty. |
| GET | `/v1/models` | Lists routes. |
| GET | `/v1/usage?days=7` | Spend and tokens for the calling key, plus the last 20 requests. |
| GET | `/healthz` | Cache and auth status. |
| GET | `/metrics` | Prometheus text format. |

Response headers:

```
X-Gateway-Route: fast
X-Gateway-Provider: openai
X-Gateway-Model: gpt-4o-mini
X-Gateway-Cache: hit | miss | bypass
X-Gateway-Cost-USD: 0.00001200        (absent on streams)
X-Gateway-Attempts: 1
```

## Config

See `config.yaml` for a full example. `${VAR}` is expanded from the environment
at load time.

- `providers` — `type: openai` works with any OpenAI-compatible API (OpenAI,
  Groq, Together, vLLM, Ollama) through `base_url`. `type: mock` is local.
  `type: bedrock` calls AWS Bedrock and needs `region`; credentials come from
  the standard AWS chain. It uses the Converse API with text messages and
  function tools.
- `models` — a gateway model id: provider, real model id, prices, context window.
- `routes` — a name and an ordered model list. Order is the fallback order.
- `routing.rules` — first match wins when the request asks for `auto`:
  `min_prompt_tokens`, `max_prompt_tokens`, `max_prompt_chars`, `prompt_contains`.
- `keys` — gateway keys with `budget_usd`, `rate_limit_rpm`, `allowed_routes`.
  With no keys, authentication is off (logged as a warning).

## Metrics

`gateway_requests_total`, `gateway_request_duration_seconds`,
`gateway_tokens_total`, `gateway_cost_usd_total`, `gateway_cache_requests_total`,
`gateway_guardrail_findings_total`.

## Tests

```bash
go test ./...
```

Covered: PII redaction and Luhn check, injection blocking, router rules and cost
strategy, context window filtering, LRU expiry, cost maths, rate limiter refill,
the Redis cache, usage store and rate limiter (against an in-process Redis test
server), the full HTTP pipeline (auth, cache hit, fallback, budget, rate
limit, streaming, usage endpoint) against the mock provider, and the Bedrock
provider against a fake Bedrock endpoint (Converse request and response,
streaming events, error status mapping).

## Limits

- Caching is exact match, not semantic. A reworded prompt is a miss.
- The token estimate is approximate. Real spend needs provider usage, which the
  OpenAI-compatible APIs return.
- Without Redis, rate limits are per process. Set `redis.addr` (or `REDIS_ADDR`)
  to share the cache, usage and rate limits across instances.
- If Redis fails after startup, requests still run: the rate limiter lets them
  through and cache/usage calls log a warning.
- Output guardrails do not inspect streamed tokens as they arrive.
- The Bedrock provider handles text content and function tools only. Images,
  audio, `seed`, `n` and `response_format` are not sent to Bedrock.
- Gateway keys are stored in plain text in the config file.
- No `/v1/embeddings`, images or audio. Chat completions only.
