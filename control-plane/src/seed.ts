import type { Pool } from "pg";
import type { Redis } from "ioredis";
import type { Logger } from "pino";
import { hashApiKey } from "./hash";
import { query } from "./db";
import { hydrateRedis } from "./redis-sync";
import { defaultPolicy } from "./defaults";

export async function seedDemoTenant(
  pool: Pool,
  redis: Redis,
  opts: { demoApiKey: string },
  log: Logger,
): Promise<void> {
  const existing = await query<{ id: string }>(pool, "SELECT id FROM tenants WHERE name = $1", ["demo"]);
  if (existing.length > 0) {
    await hydrateRedis(pool, redis);
    log.info("demo tenant already present, redis rehydrated");
    return;
  }

  const tenants = await query<{ id: string }>(
    pool,
    `INSERT INTO tenants (name, enabled) VALUES ($1, TRUE) RETURNING id`,
    ["demo"],
  );
  const tenantId = tenants[0].id;

  await pool.query(
    `INSERT INTO policies (
        tenant_id, tokens_per_minute, daily_budget_usd, monthly_budget_usd,
        cache_enabled, cache_ttl_seconds, default_model, routes
     ) VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb)`,
    [
      tenantId,
      defaultPolicy.tokens_per_minute,
      defaultPolicy.daily_budget_usd,
      defaultPolicy.monthly_budget_usd,
      defaultPolicy.cache_enabled,
      defaultPolicy.cache_ttl_seconds,
      defaultPolicy.default_model,
      JSON.stringify(defaultPolicy.routes),
    ],
  );

  const hash = hashApiKey(opts.demoApiKey);
  await pool.query(
    `INSERT INTO api_keys (tenant_id, name, key_hash, key_prefix, status)
     VALUES ($1, 'demo', $2, $3, 'active')`,
    [tenantId, hash, opts.demoApiKey.slice(0, 12)],
  );

  await hydrateRedis(pool, redis);
  log.info({ tenantId }, "seeded demo tenant");
}
