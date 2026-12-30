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

echo "valid API key should complete a chat request"
body=$(curl -fsS "${GATEWAY_URL}/v1/chat/completions" \
  -H "Authorization: Bearer ${DEMO_API_KEY}" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hello from kind"}]}')
echo "$body"
echo "$body" | grep -q '"object":"chat.completion"'

echo "lowering the demo tenant token budget"
tenant_id=$(curl -fsS "${CONTROL_URL}/v1/tenants" -H "X-Admin-Key: ${ADMIN_API_KEY}" \
  | python3 -c 'import json,sys; print(next(t["id"] for t in json.load(sys.stdin)["data"] if t["name"]=="demo"))')

curl -fsS -X PUT "${CONTROL_URL}/v1/policies/${tenant_id}" \
  -H "X-Admin-Key: ${ADMIN_API_KEY}" \
  -H "Content-Type: application/json" \
  -d '{
    "tokens_per_minute": 8,
    "daily_budget_usd": 25,
    "monthly_budget_usd": 250,
    "cache_enabled": false,
    "cache_ttl_seconds": 30,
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

sleep 2

curl -sS -o /tmp/k8s-smoke-first.json -w "%{http_code}" "${GATEWAY_URL}/v1/chat/completions" \
  -H "Authorization: Bearer ${DEMO_API_KEY}" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o-mini","messages":[{"role":"user","content":"first limited request with a fairly long prompt"}],"max_tokens":16}' >/tmp/k8s-smoke-first.code
echo
limited_code=$(curl -sS -o /tmp/k8s-smoke-429.json -w "%{http_code}" "${GATEWAY_URL}/v1/chat/completions" \
  -H "Authorization: Bearer ${DEMO_API_KEY}" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o-mini","messages":[{"role":"user","content":"second limited request with a fairly long prompt"}],"max_tokens":16}')
echo "over-limit status: ${limited_code}"
cat /tmp/k8s-smoke-429.json
echo
if [[ "$limited_code" != "429" ]]; then
  echo "expected HTTP 429 after exceeding the tenant token budget" >&2
  exit 1
fi

echo "kubernetes smoke test passed"
