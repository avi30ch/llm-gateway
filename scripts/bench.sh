#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
GATEWAY_URL="${GATEWAY_URL:-http://localhost:8080}"
MOCK_URL="${MOCK_URL:-http://localhost:8081}"
CONTROL_URL="${CONTROL_URL:-http://localhost:8090}"
ADMIN_API_KEY="${ADMIN_API_KEY:-local-admin-key}"
DEMO_API_KEY="${DEMO_API_KEY:-demo-api-key}"
OUT_DIR="${OUT_DIR:-/tmp/llmgw-bench}"
mkdir -p "$OUT_DIR"

echo "Raising demo tenant limits so the load test measures gateway overhead, not 429s..."
TENANT_ID=$(curl -fsS "$CONTROL_URL/v1/tenants" -H "X-Admin-Key: $ADMIN_API_KEY" | python3 -c 'import json,sys; ts=json.load(sys.stdin)["data"]; print(next(t["id"] for t in ts if t["name"]=="demo"))')

curl -fsS -X PUT "$CONTROL_URL/v1/policies/$TENANT_ID" \
  -H "X-Admin-Key: $ADMIN_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "tokens_per_minute": 10000000,
    "daily_budget_usd": 100000,
    "monthly_budget_usd": 100000,
    "cache_enabled": true,
    "cache_ttl_seconds": 300,
    "default_model": "gpt-4o-mini",
    "routes": [
      {
        "alias": "gpt-4o-mini",
        "targets": [
          {"provider":"openai","model":"gpt-4o-mini"},
          {"provider":"bedrock","model":"anthropic.claude-3-haiku-20240307-v1:0","region":"us-east-1"}
        ]
      }
    ]
  }' >/dev/null

sleep 1

echo "building load tool..."
(cd "$ROOT/gateway" && go build -o /tmp/llmgw-loadtest ./cmd/loadtest)

echo
echo "== baseline: mock OpenAI provider directly =="
/tmp/llmgw-loadtest -url "$MOCK_URL/v1/chat/completions" -n 400 -c 20 -unique=true | tee "$OUT_DIR/mock.txt"

echo
echo "== gateway path, unique prompts (cache miss) =="
/tmp/llmgw-loadtest -url "$GATEWAY_URL/v1/chat/completions" -key "$DEMO_API_KEY" -n 400 -c 20 -unique=true | tee "$OUT_DIR/gateway-miss.txt"

echo
echo "== gateway path, identical prompts (cache hit after warmup) =="
# Warm the cache with one request, then repeat the same prompt.
curl -fsS "$GATEWAY_URL/v1/chat/completions" \
  -H "Authorization: Bearer $DEMO_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o-mini","messages":[{"role":"user","content":"benchmark prompt"}],"max_tokens":32}' >/dev/null
/tmp/llmgw-loadtest -url "$GATEWAY_URL/v1/chat/completions" -key "$DEMO_API_KEY" -n 400 -c 20 -unique=false | tee "$OUT_DIR/gateway-hit.txt"

if command -v k6 >/dev/null 2>&1; then
  echo
  echo "== k6 gateway miss path =="
  k6 run --summary-export "$OUT_DIR/gateway-k6.json" \
    -e VUS=20 -e DURATION=10s \
    -e GATEWAY_URL="$GATEWAY_URL" \
    -e API_KEY="$DEMO_API_KEY" \
    "$ROOT/scripts/loadtest.js"
fi

echo
echo "Raw results written to $OUT_DIR"
