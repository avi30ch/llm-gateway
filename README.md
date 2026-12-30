# LLM Gateway

An OpenAI-compatible chat completions gateway in front of OpenAI and Anthropic Claude on AWS Bedrock.

- **Go gateway (data plane)** authenticates API keys, reserves token and dollar budgets in Redis, routes by tenant policy, caches identical prompts, and falls back across providers.
- **Node.js + TypeScript control plane** is a versioned REST API for tenants, API keys, routing policies, and live usage.
- **Mock providers** speak the OpenAI and Bedrock request shapes so the stack runs with no real API keys.
- **Redis** stores hashed keys, policies, token buckets, cost counters, the exact-match cache, and usage metrics.
- **Postgres** is the source of truth for control-plane config.

The stack runs on Kubernetes. Docker Compose is the quick local option.

## Architecture

```mermaid
flowchart LR
  Client -->|API key| Gateway[Go gateway]
  Admin -->|X-Admin-Key| Control[Control plane REST API]
  Control -->|SQL| Postgres[(Postgres)]
  Control -->|keys, policies, pub/sub| Redis[(Redis)]
  Gateway -->|auth, budgets, cache, usage| Redis
  Gateway -->|chat completions| OpenAI[OpenAI or mock]
  Gateway -->|Claude Messages API| Bedrock[Bedrock Claude or mock]
```

Request path:

1. Client calls `POST /v1/chat/completions` with `Authorization: Bearer <key>` or `X-API-Key`.
2. Gateway hashes the key with SHA-256 and loads the tenant policy from Redis.
3. Identical non-streaming prompts can return from the Redis exact-match cache.
4. The gateway estimates prompt tokens, reserves tokens-per-minute and dollar budget in a Redis Lua script, then calls the first healthy provider.
5. Retries with backoff, circuit breakers, and the tenant fallback list cover timeouts, 429s, and 5xxs.
6. After the provider responds, the gateway reconciles reserved tokens and cost against the usage the provider reported.

The control plane never sits on the request path. It writes Postgres, hydrates Redis, and publishes `llmgw:policy-updates` so gateways drop stale cache entries without a restart.

## Design decisions

### Token budgeting

Request-count limits are a poor fit for LLM traffic. One short prompt and one long prompt are not the same amount of work, and providers bill by tokens.

Each tenant has:

- a tokens-per-minute token bucket, refilled from Redis `TIME`
- a daily dollar budget
- a monthly dollar budget

The gateway estimates tokens before the provider call (`ceil(runes/4)` plus a small per-message overhead) and reserves that estimate plus the matching dollar cost. After the response, it reconciles against the provider's `usage` block. Unused reservation is refunded. If the provider used more than the estimate, the extra is charged even if that pushes the tenant slightly over for that minute.

Cache hits skip the provider and do not consume tokens or budget. They still show up in request and cache-hit counters.

### Routing and fallback

A tenant policy maps a public model alias such as `gpt-4o-mini` to an ordered list of targets:

```json
{
  "alias": "gpt-4o-mini",
  "targets": [
    {"provider": "openai", "model": "gpt-4o-mini"},
    {"provider": "bedrock", "model": "anthropic.claude-3-haiku-20240307-v1:0", "region": "us-east-1"}
  ]
}
```

The gateway tries targets in order. Each provider call retries retryable errors with exponential backoff and jitter. A per-replica circuit breaker opens after repeated failures for a provider and region, then allows a probe after a cooldown. If the primary target is down, throttled, or timed out, the next target is used and the response includes `X-Fallback: true`.

Bedrock calls are translated to and from the OpenAI chat completions shape, including streaming Server-Sent Events.

### Caching

Non-streaming responses are stored in Redis under a SHA-256 of a normalized request: tenant id, model, messages, and sampling parameters. The TTL comes from the tenant policy. Streaming requests are not cached. Tenants do not share cache entries.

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
| Mock providers | http://localhost:8081 |
| Gateway metrics | http://localhost:8080/metrics |

```bash
curl -s http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer demo-api-key" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hello"}]}'
```

The same request a second time should return `X-Cache: HIT`.

`PROVIDER_MODE=mock` is the default. Set `PROVIDER_MODE=live` plus `OPENAI_API_KEY` and AWS credentials to call real providers.

Useful Make targets:

```bash
make up
make down
make kind-up
make kind-smoke
make kind-down
make test
make lint
make bench
```

## Run on Kubernetes

Requirements: Docker, [kind](https://kind.sigs.k8s.io/), and `kubectl`.

```bash
make kind-up
make kind-smoke
```

`make kind-up` creates a kind cluster, builds the gateway, control plane, and mock provider images, loads them into the cluster, applies `k8s/overlays/local`, and waits for rollouts. The kind config uses nftables kube-proxy so ClusterIP routing works on kernels that omit the `xt_statistic` iptables match. The local overlay publishes:

| Service | URL |
| --- | --- |
| Gateway | http://localhost:8080 |
| Control plane REST API | http://localhost:8090 |

Manifests live under `k8s/`:

- `k8s/base` — Namespace, Deployments, Services, ConfigMap, Secret, probes, resource requests/limits, and a gateway HorizontalPodAutoscaler
- `k8s/overlays/local` — kind-friendly NodePorts and local image tags

The gateway HPA scales on CPU between 2 and 6 replicas. kind does not ship metrics-server, so the HPA object is created even if scaling stays idle until metrics are installed.

## Gateway API

| Method | Path | Purpose |
| --- | --- | --- |
| `GET` | `/healthz` | Liveness |
| `GET` | `/readyz` | Redis readiness |
| `GET` | `/metrics` | Prometheus metrics |
| `GET` | `/v1/models` | Model aliases enabled for the tenant |
| `POST` | `/v1/chat/completions` | OpenAI-compatible chat completions, including `stream: true` |

Successful responses include:

```http
X-LLM-Provider: openai
X-LLM-Model: gpt-4o-mini
X-Cache: MISS
X-Fallback: false
X-RateLimit-Limit-Tokens: 100000
X-RateLimit-Remaining-Tokens: 99840
```

Limited responses use HTTP 429 and an OpenAI-style error body.

Streaming uses `text/event-stream` and ends with `data: [DONE]`.

## Control plane REST API

The control plane is a resource-oriented REST API under `/v1`. Successful responses wrap payloads in `data`. List endpoints are paginated with `limit` (1-100, default 20) and an opaque `cursor`.

Auth: `X-Admin-Key: <admin key>` or `Authorization: Bearer <admin key>`.

The OpenAPI document is checked in at [`control-plane/openapi.yaml`](control-plane/openapi.yaml) and served at `GET /openapi.yaml`.

### Tenants

```bash
curl -i http://localhost:8090/v1/tenants \
  -H "X-Admin-Key: local-admin-key" \
  -H "Content-Type: application/json" \
  -d '{"name":"acme"}'
```

`POST /v1/tenants` returns `201` and a `Location` header. Create also inserts a default policy with token, budget, cache, and routing fields.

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
    "tokens_per_minute": 50000,
    "daily_budget_usd": 10,
    "monthly_budget_usd": 100,
    "cache_enabled": true,
    "cache_ttl_seconds": 300,
    "default_model": "gpt-4o-mini",
    "routes": [
      {
        "alias": "gpt-4o-mini",
        "targets": [
          {"provider": "openai", "model": "gpt-4o-mini"},
          {"provider": "bedrock", "model": "anthropic.claude-3-haiku-20240307-v1:0", "region": "us-east-1"}
        ]
      }
    ]
  }'
```

### Live usage

```bash
curl http://localhost:8090/v1/tenants/$TENANT_ID/metrics \
  -H "X-Admin-Key: local-admin-key"
```

The payload includes requests, limited requests, cache hits, fallbacks, prompt and completion tokens, cost in USD, and average latency.

A Grafana dashboard is in [`grafana/dashboard.json`](grafana/dashboard.json). Point it at the gateway `/metrics` endpoint.

## Tests

Gateway tests need Redis on `localhost:6379`. Control-plane tests need Postgres and Redis.

```bash
cd gateway && REDIS_ADDR=localhost:6379 go test ./... -race
cd control-plane && DATABASE_URL=postgres://llmgw:llmgw@127.0.0.1:5432/llmgw_test npm test
```

GitHub Actions runs lint and tests for both services, a compose smoke test, and a kind deploy that checks a chat completion and an over-budget `429`.

## Benchmarks

See [BENCHMARKS.md](BENCHMARKS.md) for numbers measured against the mock providers.

## Layout

```
gateway/          Go data plane, mock providers, and load tool
control-plane/    TypeScript REST API, OpenAPI spec, SQL migrations
grafana/          Dashboard JSON
scripts/          Load-test and kind helpers
k8s/              Kustomize manifests for Kubernetes
docker-compose.yml
```
