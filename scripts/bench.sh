#!/usr/bin/env bash
set -euo pipefail

GATEWAY_URL="${GATEWAY_URL:-http://localhost:8080}"
UPSTREAM_URL="${UPSTREAM_URL:-http://localhost:8081}"
CONTROL_URL="${CONTROL_URL:-http://localhost:8090}"
ADMIN_API_KEY="${ADMIN_API_KEY:-local-admin-key}"
DEMO_API_KEY="${DEMO_API_KEY:-demo-api-key}"
OUT_DIR="${OUT_DIR:-/tmp/llm-bench}"
mkdir -p "$OUT_DIR"

echo "Raising demo tenant limits so the load test measures gateway overhead, not 429s..."
TENANT_ID=$(curl -fsS "$CONTROL_URL/v1/tenants" -H "X-Admin-Key: $ADMIN_API_KEY" | python3 -c 'import json,sys; ts=json.load(sys.stdin)["data"]; print(next(t["id"] for t in ts if t["name"]=="demo"))')

curl -fsS -X PUT "$CONTROL_URL/v1/policies/$TENANT_ID" \
  -H "X-Admin-Key: $ADMIN_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "tokens_per_minute": 0,
    "daily_budget_usd": 0,
    "monthly_budget_usd": 0,
    "cache_ttl_seconds": 120,
    "default_model": "gpt-4o-mini",
    "routes": {
      "gpt-4o-mini": [
        {"provider":"openai","model":"gpt-4o-mini","region":"global"},
        {"provider":"bedrock","model":"anthropic.claude-3-haiku-20240307-v1:0","region":"us-east-1"}
      ]
    }
  }' >/dev/null

sleep 1

echo
echo "== baseline: mock provider directly (k6, unique prompts) =="
k6 run --summary-export "$OUT_DIR/upstream-k6.json" \
  -e VUS=20 -e DURATION=12s -e UNIQUE=true \
  -e UPSTREAM_URL="$UPSTREAM_URL" \
  scripts/k6-upstream.js | tee "$OUT_DIR/upstream-k6.txt"

echo
echo "== gateway path, unique prompts / cache misses (k6) =="
k6 run --summary-export "$OUT_DIR/gateway-miss-k6.json" \
  -e VUS=20 -e DURATION=12s -e UNIQUE=true \
  -e GATEWAY_URL="$GATEWAY_URL" \
  -e API_KEY="$DEMO_API_KEY" \
  scripts/loadtest.js | tee "$OUT_DIR/gateway-miss-k6.txt"

echo
echo "== gateway path, identical prompts / cache hits (k6) =="
# Warm the cache once.
curl -fsS "$GATEWAY_URL/v1/chat/completions" \
  -H "X-API-Key: $DEMO_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o-mini","max_tokens":32,"messages":[{"role":"user","content":"benchmark prompt"}]}' >/dev/null

k6 run --summary-export "$OUT_DIR/gateway-hit-k6.json" \
  -e VUS=20 -e DURATION=12s -e UNIQUE=false \
  -e GATEWAY_URL="$GATEWAY_URL" \
  -e API_KEY="$DEMO_API_KEY" \
  scripts/loadtest.js | tee "$OUT_DIR/gateway-hit-k6.txt"

echo
echo "Raw results written to $OUT_DIR"
