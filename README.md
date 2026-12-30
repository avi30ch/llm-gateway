# LLM Gateway

An OpenAI-compatible chat completions gateway for multiple model providers.

- **Go gateway (data plane)** authenticates API keys, reserves token and dollar budget, checks an exact-match prompt cache, and routes to OpenAI or Anthropic Claude on AWS Bedrock.
- **Node.js + TypeScript control plane** is a versioned REST API for tenants, API keys, routing policies, and live usage.
- **Redis** stores hashed keys, policies, token buckets, dollar spend, the prompt cache, and usage counters, and fans out policy changes over pub/sub.
- **Postgres** is the source of truth for control-plane config.
- **Mock LLM providers** speak the OpenAI and Bedrock invoke APIs so the stack runs with no real credentials.

The stack runs on Kubernetes. Docker Compose is still available as a quick local option.

## Architecture

```mermaid
flowchart LR
  Client -->|API key| Gateway[Go gateway]
  Admin -->|X-Admin-Key| Control[Control plane REST API]
  Control -->|SQL| Postgres[(Postgres)]
  Control -->|keys, policies, pub/sub| Redis[(Redis)]
  Gateway -->|budget, cache, key lookup| Redis
  Gateway -->|chat completions| OpenAI[OpenAI or mock]
  Gateway -->|invoke| Bedrock[Claude on Bedrock or mock]
  Gateway -->|/metrics| Prometheus[Prometheus]
```

Request path:

1. Client sends `X-API-Key` or `Authorization: Bearer <key>` to `POST /v1/chat/completions`.
2. Gateway hashes the key with SHA-256 and looks up the tenant in Redis.
3. Gateway loads the tenant policy (in-process cache, invalidated by Redis pub/sub).
4. Prompt tokens are estimated, then a Redis Lua script reserves tokens-per-minute capacity and daily/monthly dollar budget.
5. The gateway looks up an exact-match cache entry keyed on the tenant and a normalized request.
6. On a miss, the tenant route list is tried in order. Transient errors are retried with backoff. If a target keeps failing, its circuit opens and the next provider, model, or region is used.
7. After the provider returns, reserved tokens and cost are reconciled with the actual usage from the response.

The control plane never sits on the request path. It writes Postgres, hydrates Redis, and publishes `llm:policy-updates` so gateways drop stale cache entries without a restart.

## Design decisions

### Token and dollar budgets

Request-count limits are a poor fit for LLM traffic. One chat call can be 20 tokens or 20,000. Each tenant policy therefore sets:

- `tokens_per_minute`
- `daily_budget_usd`
- `monthly_budget_usd`

Before the provider call, the gateway estimates prompt tokens with a cheap character heuristic (about 4 bytes per token plus a small per-message overhead) and adds `max_tokens`. That estimate is reserved in Redis so concurrent requests cannot oversubscribe the tenant. After the response, unused reservation is refunded and the real prompt/completion counts from the provider are charged. Dollar cost uses a small static price table per model. A value of `0` means that limit is unlimited.

If Redis is unavailable the request fails closed with `503`. Limited requests get `429` plus `Retry-After` and remaining-budget headers.

### Routing and fallback

Each tenant policy maps a client-facing model alias to an ordered list of targets:

```json
{
  "provider": "openai",
  "model": "gpt-4o-mini",
  "region": "global"
}
```

The first target is the primary. On timeout, `429`, or `5xx`, the gateway retries that target with exponential backoff and jitter, then moves to the next target. A per-target circuit breaker opens after repeated failures and skips that target until a probe succeeds. Bedrock targets carry a region so a tenant can fail over from `us-east-1` to another region by listing a second target.

Successful fallback responses include `X-Fallback: true`, `X-Provider`, `X-Model`, and `X-Region`.

### Caching

Identical prompts are cached in Redis with an exact-match key. The gateway normalizes the model, messages, and sampling fields, hashes that JSON, and stores the completion under `llm:cache:{tenant}:{hash}` with the tenant TTL. Cache keys are tenant-scoped so one customer never reads another customer's completion. Streaming requests can still hit the cache; a hit is replayed as server-sent events.

Semantic caching is not included. Exact match is easier to reason about and does not need an embedding model on the request path.

### Providers and local mode

`PROVIDER_MODE=mock` (the default) sends OpenAI traffic to the mock server's `/v1/chat/completions` and Bedrock traffic to `/model/{id}/invoke`. Set `PROVIDER_MODE=live` and provide `OPENAI_API_KEY` plus AWS credentials to call the real APIs. `PROVIDER_MODE=auto` stays on mocks unless a real credential is present.

## Run locally with Docker Compose

Requirements: Docker Compose.

```bash
docker compose up --build
```

Demo defaults (local only):

| Service | URL |
| --- | --- |
| Gateway | http://localhost:8080 |
| Control plane REST API | http://localhost:8090 |
| OpenAPI spec | http://localhost:8090/openapi.yaml |
| REST docs page | http://localhost:8090/docs |
| Mock LLM providers | http://localhost:8081 |
| Prometheus | http://localhost:9090 |

```bash
# chat completion
curl -i http://localhost:8080/v1/chat/completions \
  -H "X-API-Key: demo-api-key" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hello"}]}'

# list tenants
curl http://localhost:8090/v1/tenants -H "X-Admin-Key: local-admin-key"
```

Override the demo credentials with `ADMIN_API_KEY` and `DEMO_API_KEY`. Do not reuse these values outside local compose.

Useful Make targets:

```bash
make up        # docker compose up --build -d
make down
make kind-up   # kind cluster + kubectl apply -k k8s/overlays/local
make kind-smoke
make kind-down
make test
make lint
make demo
make bench
```

## Run on Kubernetes

Requirements: Docker, [kind](https://kind.sigs.k8s.io/), and `kubectl`.

```bash
make kind-up
make kind-smoke
```

`make kind-up` creates a kind cluster, builds the gateway, control plane, and mock LLM images, loads them into the cluster, applies `k8s/overlays/local`, and waits for rollouts. The kind config uses nftables kube-proxy so ClusterIP routing works on kernels that omit the `xt_statistic` iptables match. The local overlay publishes:

| Service | URL |
| --- | --- |
| Gateway | http://localhost:8080 |
| Control plane REST API | http://localhost:8090 |

Manifests live under `k8s/`:

- `k8s/base` — Namespace, Deployments, Services, ConfigMap, Secret, probes, resource requests/limits, and a gateway HorizontalPodAutoscaler
- `k8s/overlays/local` — kind-friendly NodePorts and local image tags

```bash
kubectl apply -k k8s/overlays/local
```

The gateway HPA scales on CPU between 2 and 6 replicas. kind does not ship metrics-server, so the HPA object is created even if scaling stays idle until metrics are installed.

Tear the cluster down with `make kind-down`.

## Gateway API

| Method | Path | Purpose |
| --- | --- | --- |
| `GET` | `/healthz` | Liveness |
| `GET` | `/readyz` | Redis readiness |
| `GET` | `/metrics` | Prometheus metrics |
| `GET` | `/v1/models` | Model aliases enabled for the tenant |
| `POST` | `/v1/chat/completions` | OpenAI-compatible chat completions, including `stream: true` |

Example streaming request:

```bash
curl -N http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer demo-api-key" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"hello"}]}'
```

Useful response headers:

| Header | Meaning |
| --- | --- |
| `X-Cache` | `HIT` or `MISS` |
| `X-Provider` | Provider that served the request |
| `X-Model` | Provider model id |
| `X-Fallback` | `true` if a later route target was used |
| `X-RateLimit-Remaining-Tokens` | Tokens left in the current TPM bucket |
| `X-Budget-Remaining-Daily-USD` | Daily dollar budget left |

Limited responses use the OpenAI error shape:

```json
{
  "error": {
    "message": "tokens per minute limit exceeded",
    "type": "rate_limit_error"
  }
}
```

## Control plane REST API

The control plane is a resource-oriented REST API under `/v1`. Successful responses wrap payloads in `data`. List endpoints are paginated with `limit` (1-100, default 20) and an opaque `cursor`. Errors always look like:

```json
{
  "error": {
    "code": "not_found",
    "message": "tenant not found"
  }
}
```

Auth: `X-Admin-Key: <admin key>` or `Authorization: Bearer <admin key>`.

The OpenAPI document is checked in at [`control-plane/openapi.yaml`](control-plane/openapi.yaml) and served at `GET /openapi.yaml`.

### Tenants

```bash
curl -i http://localhost:8090/v1/tenants \
  -H "X-Admin-Key: local-admin-key" \
  -H "Content-Type: application/json" \
  -d '{"name":"acme"}'
```

`POST /v1/tenants` returns `201` and a `Location` header. Create also inserts the default routing and budget policy.

### API keys

Plaintext secrets are returned only on create or rotate. Postgres stores a SHA-256 hash.

```bash
curl -i http://localhost:8090/v1/tenants/$TENANT_ID/api-keys \
  -H "X-Admin-Key: local-admin-key" \
  -H "Content-Type: application/json" \
  -d '{"name":"primary"}'
```

### Policies

```bash
curl -X PUT http://localhost:8090/v1/policies/$TENANT_ID \
  -H "X-Admin-Key: local-admin-key" \
  -H "Content-Type: application/json" \
  -d '{
    "tokens_per_minute": 20000,
    "daily_budget_usd": 5,
    "monthly_budget_usd": 50,
    "cache_ttl_seconds": 120,
    "default_model": "gpt-4o-mini",
    "routes": {
      "gpt-4o-mini": [
        {"provider":"openai","model":"gpt-4o-mini","region":"global"},
        {"provider":"bedrock","model":"anthropic.claude-3-haiku-20240307-v1:0","region":"us-east-1"}
      ]
    }
  }'
```

A policy update is written to Postgres, copied into Redis, and published on `llm:policy-updates`.

### Live usage

```bash
curl http://localhost:8090/v1/tenants/$TENANT_ID/metrics \
  -H "X-Admin-Key: local-admin-key"
```

The payload includes requests, cache hits, fallbacks, prompt and completion tokens, dollar cost, and average latency.

## Observability

The gateway exposes Prometheus metrics at `/metrics`. A Grafana dashboard is checked in at [`grafana/dashboard.json`](grafana/dashboard.json). Docker Compose also starts Prometheus on port 9090 with a scrape config for the gateway.

## Tests

Gateway tests need Redis on `localhost:6379`. Control-plane tests need Postgres and Redis.

```bash
cd gateway && REDIS_ADDR=localhost:6379 go test ./... -race
cd control-plane && DATABASE_URL=postgres://llmgw:llmgw@127.0.0.1:5432/llmgw_test npm test
```

GitHub Actions runs lint and tests for both services, a compose smoke test, and a kind deploy that checks a chat completion, a cache hit, and an over-budget `429`.

## Benchmarks

See [BENCHMARKS.md](BENCHMARKS.md) for measured latency, throughput, and cache-hit speedup against the mock providers.

## Layout

```
gateway/          Go chat gateway, budgets, cache, routing, providers
control-plane/    TypeScript REST API, OpenAPI spec, SQL migrations
mock-llm/         Fake OpenAI and Bedrock backends
scripts/          Demo, load-test, and kind helpers
k8s/              Kustomize manifests for Kubernetes
grafana/          Grafana dashboard JSON
prometheus/       Local Prometheus scrape config
docker-compose.yml
```
