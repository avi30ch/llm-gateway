#!/usr/bin/env bash
set -euo pipefail

GATEWAY_URL="${GATEWAY_URL:-http://localhost:8080}"
CONTROL_URL="${CONTROL_URL:-http://localhost:8090}"
ADMIN_API_KEY="${ADMIN_API_KEY:-local-admin-key}"
DEMO_API_KEY="${DEMO_API_KEY:-demo-api-key}"

echo "waiting for gateway and control plane..."
for i in $(seq 1 60); do
  if curl -fsS "${GATEWAY_URL}/readyz" >/dev/null 2>&1 && curl -fsS "${CONTROL_URL}/readyz" >/dev/null 2>&1; then
    break
  fi
  if [[ "$i" -eq 60 ]]; then
    echo "timed out waiting for readiness" >&2
    exit 1
  fi
  sleep 2
done

payload='{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hello from kind"}]}'

echo "valid API key should complete a chat request"
body=$(curl -fsS "${GATEWAY_URL}/v1/chat/completions" \
  -H "X-API-Key: ${DEMO_API_KEY}" \
  -H "Content-Type: application/json" \
  -d "$payload")
echo "$body"
echo "$body" | grep -q '"object":"chat.completion"'
echo "$body" | grep -q 'mock:'

echo "identical prompt should hit the cache"
headers=$(curl -fsS -D - -o /tmp/k8s-smoke-cache.json "${GATEWAY_URL}/v1/chat/completions" \
  -H "X-API-Key: ${DEMO_API_KEY}" \
  -H "Content-Type: application/json" \
  -d "$payload")
echo "$headers"
echo "$headers" | grep -qi 'X-Cache: HIT'

echo "lowering the demo tenant token budget"
tenant_id=$(curl -fsS "${CONTROL_URL}/v1/tenants" -H "X-Admin-Key: ${ADMIN_API_KEY}" \
  | python3 -c 'import json,sys; print(next(t["id"] for t in json.load(sys.stdin)["data"] if t["name"]=="demo"))')

curl -fsS -X PUT "${CONTROL_URL}/v1/policies/${tenant_id}" \
  -H "X-Admin-Key: ${ADMIN_API_KEY}" \
  -H "Content-Type: application/json" \
  -d '{
    "tokens_per_minute": 8,
    "daily_budget_usd": 5,
    "monthly_budget_usd": 50,
    "cache_ttl_seconds": 0,
    "default_model": "gpt-4o-mini",
    "routes": {
      "gpt-4o-mini": [
        {"provider":"openai","model":"gpt-4o-mini","region":"global"}
      ]
    }
  }' >/dev/null

sleep 2

limited=0
for i in $(seq 1 6); do
  code=$(curl -sS -o /tmp/k8s-smoke-limit.json -w "%{http_code}" "${GATEWAY_URL}/v1/chat/completions" \
    -H "X-API-Key: ${DEMO_API_KEY}" \
    -H "Content-Type: application/json" \
    -d '{"model":"gpt-4o-mini","max_tokens":16,"messages":[{"role":"user","content":"budget check please"}]}')
  echo "attempt ${i} status ${code}"
  if [[ "$code" == "429" ]]; then
    limited=1
    break
  fi
done
if [[ "$limited" != "1" ]]; then
  echo "expected HTTP 429 after exceeding the tenant token budget" >&2
  cat /tmp/k8s-smoke-limit.json || true
  exit 1
fi

echo "kubernetes smoke test passed"
