#!/usr/bin/env bash
set -euo pipefail

GATEWAY_URL="${GATEWAY_URL:-http://localhost:8080}"
CONTROL_URL="${CONTROL_URL:-http://localhost:8090}"
ADMIN_API_KEY="${ADMIN_API_KEY:-local-admin-key}"
DEMO_API_KEY="${DEMO_API_KEY:-demo-api-key}"

echo "waiting for gateway..."
for i in $(seq 1 40); do
  if curl -fsS "$GATEWAY_URL/readyz" >/dev/null 2>&1; then
    break
  fi
  sleep 1
done

echo
echo "== health =="
curl -fsS "$GATEWAY_URL/healthz"
echo
curl -fsS "$CONTROL_URL/healthz"
echo

echo
echo "== REST API tenants =="
curl -fsS "$CONTROL_URL/v1/tenants" -H "X-Admin-Key: $ADMIN_API_KEY"
echo

echo
echo "== chat completion =="
curl -fsS -D - "$GATEWAY_URL/v1/chat/completions" \
  -H "X-API-Key: $DEMO_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hello"}]}'
echo
