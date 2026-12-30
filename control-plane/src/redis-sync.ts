import type { Redis } from "ioredis";
import type { Pool } from "pg";
import { query } from "./db";

export type PolicyRow = {
  tenant_id: string;
  name: string;
  enabled: boolean;
  tokens_per_minute: number;
  daily_budget_usd: number;
  monthly_budget_usd: number;
  cache_enabled: boolean;
  cache_ttl_seconds: number;
  default_model: string;
  routes: unknown;
};

export type KeyRow = {
  id: string;
  tenant_id: string;
  key_hash: string;
  status: string;
};

const apiKeyKey = (hash: string) => `llmgw:apikey:${hash}`;
const policyKey = (tenantId: string) => `llmgw:tenant:${tenantId}:policy`;

export async function publishUpdate(
  redis: Redis,
  channel: string,
  payload: { type: string; tenant_id?: string },
): Promise<void> {
  await redis.publish(channel, JSON.stringify(payload));
}

export async function writeKey(redis: Redis, key: KeyRow): Promise<void> {
  if (key.status !== "active") {
    await redis.del(apiKeyKey(key.key_hash));
    return;
  }
  await redis.set(
    apiKeyKey(key.key_hash),
    JSON.stringify({
      tenant_id: key.tenant_id,
      key_id: key.id,
      status: key.status,
    }),
  );
}

export async function writePolicy(redis: Redis, policy: PolicyRow): Promise<void> {
  await redis.set(policyKey(policy.tenant_id), JSON.stringify(policyPayload(policy)));
}

export async function deleteTenantState(redis: Redis, tenantId: string, hashes: string[]): Promise<void> {
  const keys = [policyKey(tenantId), ...hashes.map(apiKeyKey)];
  if (keys.length > 0) {
    await redis.del(...keys);
  }
}

export async function hydrateRedis(pool: Pool, redis: Redis): Promise<void> {
  const policies = await query<PolicyRow>(
    pool,
    `SELECT t.id AS tenant_id, t.name, t.enabled,
            p.tokens_per_minute, p.daily_budget_usd, p.monthly_budget_usd,
            p.cache_enabled, p.cache_ttl_seconds, p.default_model, p.routes
       FROM tenants t
       JOIN policies p ON p.tenant_id = t.id`,
  );
  const keys = await query<KeyRow>(pool, `SELECT id, tenant_id, key_hash, status FROM api_keys`);

  const pipeline = redis.pipeline();
  for (const policy of policies) {
    pipeline.set(policyKey(policy.tenant_id), JSON.stringify(policyPayload(policy)));
  }
  for (const key of keys) {
    if (key.status === "active") {
      pipeline.set(
        apiKeyKey(key.key_hash),
        JSON.stringify({ tenant_id: key.tenant_id, key_id: key.id, status: key.status }),
      );
    } else {
      pipeline.del(apiKeyKey(key.key_hash));
    }
  }
  await pipeline.exec();
}

export async function readUsage(redis: Redis, tenantId: string) {
  const fields = [
    "requests",
    "allowed",
    "limited",
    "cache_hits",
    "fallbacks",
    "errors",
    "prompt_tokens",
    "completion_tokens",
    "cost_micros",
    "latency_ms_sum",
    "latency_count",
  ];
  const values = await redis.mget(...fields.map((field) => `llmgw:usage:${tenantId}:${field}`));
  const num = (i: number) => Number(values[i] ?? 0);
  const latencyCount = num(10);
  const costMicros = num(8);
  return {
    tenant_id: tenantId,
    requests: num(0),
    allowed: num(1),
    limited: num(2),
    cache_hits: num(3),
    fallbacks: num(4),
    errors: num(5),
    prompt_tokens: num(6),
    completion_tokens: num(7),
    cost_usd: costMicros / 1_000_000,
    avg_latency_ms: latencyCount > 0 ? num(9) / latencyCount : 0,
  };
}

function policyPayload(policy: PolicyRow) {
  return {
    tenant_id: policy.tenant_id,
    name: policy.name,
    enabled: policy.enabled,
    tokens_per_minute: Number(policy.tokens_per_minute),
    daily_budget_usd: Number(policy.daily_budget_usd),
    monthly_budget_usd: Number(policy.monthly_budget_usd),
    cache_enabled: policy.cache_enabled,
    cache_ttl_seconds: Number(policy.cache_ttl_seconds),
    default_model: policy.default_model,
    routes: policy.routes,
  };
}
