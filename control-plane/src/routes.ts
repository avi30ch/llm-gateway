import { Router } from "express";
import type { Pool } from "pg";
import type { Redis } from "ioredis";
import { z } from "zod";
import { query, withTransaction } from "./db";
import { defaultPolicy } from "./defaults";
import { ApiError } from "./errors";
import { generateApiKey, hashApiKey } from "./hash";
import { pageResult, parsePageQuery } from "./pagination";
import {
  deleteTenantState,
  publishUpdate,
  readUsage,
  writeKey,
  writePolicy,
  type KeyRow,
  type PolicyRow,
  type Target,
} from "./redis-sync";

const uuid = z.string().uuid();

const targetSchema = z.object({
  provider: z.enum(["openai", "bedrock"]),
  model: z.string().min(1),
  region: z.string().min(1).default("global"),
});

const policyFields = {
  tokens_per_minute: z.number().int().nonnegative(),
  daily_budget_usd: z.number().nonnegative(),
  monthly_budget_usd: z.number().nonnegative(),
  cache_ttl_seconds: z.number().int().nonnegative(),
  default_model: z.string().min(1),
  routes: z.record(z.string(), z.array(targetSchema).min(1)),
};

const policyPut = z.object(policyFields);

const tenantCreate = z.object({
  name: z.string().min(1).max(80),
  enabled: z.boolean().optional().default(true),
  policy: policyPut.optional(),
});

const tenantPatch = z
  .object({
    name: z.string().min(1).max(80).optional(),
    enabled: z.boolean().optional(),
  })
  .refine((body) => Object.keys(body).length > 0, { message: "at least one field is required" });

const keyCreate = z.object({
  name: z.string().min(1).max(80).optional().default("default"),
});

type Deps = {
  pool: Pool;
  redis: Redis;
  channel: string;
};

type TenantRow = {
  id: string;
  name: string;
  enabled: boolean;
  created_at: Date;
  updated_at: Date;
};

type ApiKeyPublic = {
  id: string;
  tenant_id: string;
  name: string;
  prefix: string;
  status: string;
  created_at: Date;
  revoked_at: Date | null;
};

export function apiRouter({ pool, redis, channel }: Deps): Router {
  const router = Router();

  router.get("/tenants", async (req, res, next) => {
    try {
      const page = parsePageQuery(req.query as Record<string, unknown>);
      const params: unknown[] = [];
      let where = "";
      if (page.cursor) {
        params.push(page.cursor.createdAt, page.cursor.id);
        where = `WHERE (t.created_at, t.id) > ($1::timestamptz, $2::uuid)`;
      }
      params.push(page.limit + 1);
      const rows = await query<TenantRow & { cursor_ts: string }>(
        pool,
        `SELECT t.id, t.name, t.enabled, t.created_at, t.updated_at,
                t.created_at::text AS cursor_ts
           FROM tenants t
           ${where}
           ORDER BY t.created_at ASC, t.id ASC
           LIMIT $${params.length}`,
        params,
      );
      res.json(pageResult(rows, page.limit));
    } catch (err) {
      next(err);
    }
  });

  router.post("/tenants", async (req, res, next) => {
    try {
      const parsed = tenantCreate.safeParse(req.body);
      if (!parsed.success) {
        throw new ApiError(400, "invalid_request", "invalid tenant", parsed.error.flatten());
      }
      const body = parsed.data;
      const policy = body.policy ?? defaultPolicy;

      const created = await withTransaction(pool, async (client) => {
        const tenantRes = await client.query<TenantRow>(
          `INSERT INTO tenants (name, enabled)
           VALUES ($1, $2)
           RETURNING id, name, enabled, created_at, updated_at`,
          [body.name, body.enabled],
        );
        const tenant = tenantRes.rows[0];
        await client.query(
          `INSERT INTO policies (
              tenant_id, tokens_per_minute, daily_budget_usd, monthly_budget_usd,
              cache_ttl_seconds, default_model, routes
           ) VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb)`,
          [
            tenant.id,
            policy.tokens_per_minute,
            policy.daily_budget_usd,
            policy.monthly_budget_usd,
            policy.cache_ttl_seconds,
            policy.default_model,
            JSON.stringify(policy.routes),
          ],
        );
        return tenant;
      });

      await syncTenant(pool, redis, channel, created.id, "tenant.created");
      res.setHeader("Location", `/v1/tenants/${created.id}`);
      res.status(201).json({ data: created });
    } catch (err: unknown) {
      if (isUniqueViolation(err)) {
        next(new ApiError(409, "conflict", "tenant name already exists"));
        return;
      }
      next(err);
    }
  });

  router.get("/tenants/:tenantId", async (req, res, next) => {
    try {
      const tenant = await loadTenant(pool, parseId(req.params.tenantId, "tenantId"));
      res.json({ data: tenant });
    } catch (err) {
      next(err);
    }
  });

  router.patch("/tenants/:tenantId", async (req, res, next) => {
    try {
      const tenantId = parseId(req.params.tenantId, "tenantId");
      const parsed = tenantPatch.safeParse(req.body);
      if (!parsed.success) {
        throw new ApiError(400, "invalid_request", "invalid tenant", parsed.error.flatten());
      }
      const current = await loadTenant(pool, tenantId);
      const nextTenant = { ...current, ...parsed.data };
      await pool.query(
        `UPDATE tenants SET name = $2, enabled = $3, updated_at = now() WHERE id = $1`,
        [tenantId, nextTenant.name, nextTenant.enabled],
      );
      await syncTenant(pool, redis, channel, tenantId, "tenant.updated");
      const tenant = await loadTenant(pool, tenantId);
      res.json({ data: tenant });
    } catch (err: unknown) {
      if (isUniqueViolation(err)) {
        next(new ApiError(409, "conflict", "tenant name already exists"));
        return;
      }
      next(err);
    }
  });

  router.delete("/tenants/:tenantId", async (req, res, next) => {
    try {
      const tenantId = parseId(req.params.tenantId, "tenantId");
      const keys = await query<KeyRow>(pool, "SELECT id, tenant_id, key_hash, status FROM api_keys WHERE tenant_id = $1", [
        tenantId,
      ]);
      const deleted = await pool.query("DELETE FROM tenants WHERE id = $1 RETURNING id", [tenantId]);
      if (deleted.rowCount === 0) {
        throw new ApiError(404, "not_found", "tenant not found");
      }
      await deleteTenantState(
        redis,
        tenantId,
        keys.map((k) => k.key_hash),
      );
      await publishUpdate(redis, channel, { type: "tenant.deleted", tenant_id: tenantId });
      res.status(204).send();
    } catch (err) {
      next(err);
    }
  });

  router.get("/policies", async (req, res, next) => {
    try {
      const page = parsePageQuery(req.query as Record<string, unknown>);
      const params: unknown[] = [];
      let where = "";
      if (page.cursor) {
        params.push(page.cursor.createdAt, page.cursor.id);
        where = `WHERE (p.updated_at, p.tenant_id) > ($1::timestamptz, $2::uuid)`;
      }
      params.push(page.limit + 1);
      const rows = await query<{
        id: string;
        tenant_id: string;
        tokens_per_minute: number;
        daily_budget_usd: string;
        monthly_budget_usd: string;
        cache_ttl_seconds: number;
        default_model: string;
        routes: Record<string, Target[]>;
        created_at: Date;
        updated_at: Date;
        cursor_ts: string;
      }>(
        pool,
        `SELECT p.tenant_id AS id, p.tenant_id, p.tokens_per_minute, p.daily_budget_usd, p.monthly_budget_usd,
                p.cache_ttl_seconds, p.default_model, p.routes, p.updated_at AS created_at, p.updated_at,
                p.updated_at::text AS cursor_ts
           FROM policies p
           ${where}
           ORDER BY p.updated_at ASC, p.tenant_id ASC
           LIMIT $${params.length}`,
        params,
      );
      const pageBody = pageResult(rows, page.limit);
      res.json({
        data: pageBody.data.map(({ id: _id, created_at: _created, ...policy }) => serializePolicy(policy)),
        pagination: pageBody.pagination,
      });
    } catch (err) {
      next(err);
    }
  });

  router.get("/policies/:tenantId", async (req, res, next) => {
    try {
      const tenantId = parseId(req.params.tenantId, "tenantId");
      const policy = await loadPolicy(pool, tenantId);
      res.json({ data: policy });
    } catch (err) {
      next(err);
    }
  });

  router.put("/policies/:tenantId", async (req, res, next) => {
    try {
      const tenantId = parseId(req.params.tenantId, "tenantId");
      const parsed = policyPut.safeParse(req.body);
      if (!parsed.success) {
        throw new ApiError(400, "invalid_request", "invalid policy", parsed.error.flatten());
      }
      await loadTenant(pool, tenantId);
      const p = parsed.data;
      await pool.query(
        `INSERT INTO policies (
            tenant_id, tokens_per_minute, daily_budget_usd, monthly_budget_usd,
            cache_ttl_seconds, default_model, routes, updated_at
         ) VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, now())
         ON CONFLICT (tenant_id) DO UPDATE
           SET tokens_per_minute = EXCLUDED.tokens_per_minute,
               daily_budget_usd = EXCLUDED.daily_budget_usd,
               monthly_budget_usd = EXCLUDED.monthly_budget_usd,
               cache_ttl_seconds = EXCLUDED.cache_ttl_seconds,
               default_model = EXCLUDED.default_model,
               routes = EXCLUDED.routes,
               updated_at = now()`,
        [
          tenantId,
          p.tokens_per_minute,
          p.daily_budget_usd,
          p.monthly_budget_usd,
          p.cache_ttl_seconds,
          p.default_model,
          JSON.stringify(p.routes),
        ],
      );
      await syncTenant(pool, redis, channel, tenantId, "policy.updated");
      const policy = await loadPolicy(pool, tenantId);
      res.json({ data: policy });
    } catch (err) {
      next(err);
    }
  });

  router.get("/tenants/:tenantId/api-keys", async (req, res, next) => {
    try {
      const tenantId = parseId(req.params.tenantId, "tenantId");
      await loadTenant(pool, tenantId);
      const page = parsePageQuery(req.query as Record<string, unknown>);
      const params: unknown[] = [tenantId];
      let cursorClause = "";
      if (page.cursor) {
        params.push(page.cursor.createdAt, page.cursor.id);
        cursorClause = `AND (created_at, id) > ($2::timestamptz, $3::uuid)`;
      }
      params.push(page.limit + 1);
      const rows = await query<ApiKeyPublic & { key_prefix: string }>(
        pool,
        `SELECT id, tenant_id, name, key_prefix AS prefix, status, created_at, revoked_at,
                created_at::text AS cursor_ts
           FROM api_keys
          WHERE tenant_id = $1
            ${cursorClause}
          ORDER BY created_at ASC, id ASC
          LIMIT $${params.length}`,
        params,
      );
      res.json(pageResult(rows, page.limit));
    } catch (err) {
      next(err);
    }
  });

  router.post("/tenants/:tenantId/api-keys", async (req, res, next) => {
    try {
      const tenantId = parseId(req.params.tenantId, "tenantId");
      const parsed = keyCreate.safeParse(req.body ?? {});
      if (!parsed.success) {
        throw new ApiError(400, "invalid_request", "invalid api key", parsed.error.flatten());
      }
      await loadTenant(pool, tenantId);
      const generated = generateApiKey();
      const rows = await query<KeyRow & { name: string; key_prefix: string; created_at: Date; revoked_at: Date | null }>(
        pool,
        `INSERT INTO api_keys (tenant_id, name, key_hash, key_prefix, status)
         VALUES ($1, $2, $3, $4, 'active')
         RETURNING id, tenant_id, name, key_hash, key_prefix, status, created_at, revoked_at`,
        [tenantId, parsed.data.name, hashApiKey(generated.raw), generated.prefix],
      );
      await writeKey(redis, rows[0]);
      await publishUpdate(redis, channel, { type: "key.created", tenant_id: tenantId });
      res.setHeader("Location", `/v1/tenants/${tenantId}/api-keys/${rows[0].id}`);
      res.status(201).json({
        data: {
          id: rows[0].id,
          tenant_id: rows[0].tenant_id,
          name: rows[0].name,
          prefix: rows[0].key_prefix,
          status: rows[0].status,
          created_at: rows[0].created_at,
          revoked_at: rows[0].revoked_at,
          secret: generated.raw,
        },
      });
    } catch (err) {
      next(err);
    }
  });

  router.get("/tenants/:tenantId/api-keys/:keyId", async (req, res, next) => {
    try {
      const tenantId = parseId(req.params.tenantId, "tenantId");
      const keyId = parseId(req.params.keyId, "keyId");
      const key = await loadKey(pool, tenantId, keyId);
      res.json({ data: key });
    } catch (err) {
      next(err);
    }
  });

  router.post("/tenants/:tenantId/api-keys/:keyId/rotate", async (req, res, next) => {
    try {
      const tenantId = parseId(req.params.tenantId, "tenantId");
      const keyId = parseId(req.params.keyId, "keyId");
      const existing = await query<KeyRow & { name: string }>(
        pool,
        "SELECT id, tenant_id, name, key_hash, status FROM api_keys WHERE id = $1 AND tenant_id = $2",
        [keyId, tenantId],
      );
      if (existing.length === 0) {
        throw new ApiError(404, "not_found", "api key not found");
      }
      if (existing[0].status !== "active") {
        throw new ApiError(409, "conflict", "cannot rotate a revoked api key");
      }

      const generated = generateApiKey();
      const created = await withTransaction(pool, async (client) => {
        await client.query(`UPDATE api_keys SET status = 'revoked', revoked_at = now() WHERE id = $1`, [keyId]);
        const inserted = await client.query(
          `INSERT INTO api_keys (tenant_id, name, key_hash, key_prefix, status)
           VALUES ($1, $2, $3, $4, 'active')
           RETURNING id, tenant_id, name, key_prefix, status, created_at, revoked_at, key_hash`,
          [tenantId, existing[0].name, hashApiKey(generated.raw), generated.prefix],
        );
        return inserted.rows[0];
      });

      await writeKey(redis, { ...existing[0], status: "revoked" });
      await writeKey(redis, created);
      await publishUpdate(redis, channel, { type: "key.rotated", tenant_id: tenantId });
      res.setHeader("Location", `/v1/tenants/${tenantId}/api-keys/${created.id}`);
      res.status(201).json({
        data: {
          id: created.id,
          tenant_id: created.tenant_id,
          name: created.name,
          prefix: created.key_prefix,
          status: created.status,
          created_at: created.created_at,
          revoked_at: created.revoked_at,
          secret: generated.raw,
        },
      });
    } catch (err) {
      next(err);
    }
  });

  router.delete("/tenants/:tenantId/api-keys/:keyId", async (req, res, next) => {
    try {
      const tenantId = parseId(req.params.tenantId, "tenantId");
      const keyId = parseId(req.params.keyId, "keyId");
      const rows = await query<KeyRow>(
        pool,
        `UPDATE api_keys
            SET status = 'revoked', revoked_at = now()
          WHERE id = $1 AND tenant_id = $2 AND status = 'active'
          RETURNING id, tenant_id, key_hash, status`,
        [keyId, tenantId],
      );
      if (rows.length === 0) {
        const existing = await query(pool, "SELECT id FROM api_keys WHERE id = $1 AND tenant_id = $2", [keyId, tenantId]);
        if (existing.length === 0) {
          throw new ApiError(404, "not_found", "api key not found");
        }
        throw new ApiError(409, "conflict", "api key is already revoked");
      }
      await writeKey(redis, rows[0]);
      await publishUpdate(redis, channel, { type: "key.revoked", tenant_id: tenantId });
      const key = await loadKey(pool, tenantId, keyId);
      res.json({ data: key });
    } catch (err) {
      next(err);
    }
  });

  router.get("/tenants/:tenantId/metrics", async (req, res, next) => {
    try {
      const tenantId = parseId(req.params.tenantId, "tenantId");
      await loadTenant(pool, tenantId);
      const usage = await readUsage(redis, tenantId);
      res.json({ data: usage });
    } catch (err) {
      next(err);
    }
  });

  return router;
}

function parseId(value: string, field: string): string {
  const parsed = uuid.safeParse(value);
  if (!parsed.success) {
    throw new ApiError(400, "invalid_request", `${field} must be a UUID`);
  }
  return parsed.data;
}

async function loadTenant(pool: Pool, id: string): Promise<TenantRow> {
  const rows = await query<TenantRow>(
    pool,
    `SELECT id, name, enabled, created_at, updated_at FROM tenants WHERE id = $1`,
    [id],
  );
  if (!rows[0]) {
    throw new ApiError(404, "not_found", "tenant not found");
  }
  return rows[0];
}

async function loadPolicy(pool: Pool, tenantId: string) {
  const rows = await query<{
    tenant_id: string;
    tokens_per_minute: number;
    daily_budget_usd: string;
    monthly_budget_usd: string;
    cache_ttl_seconds: number;
    default_model: string;
    routes: Record<string, Target[]>;
    updated_at: Date;
  }>(
    pool,
    `SELECT tenant_id, tokens_per_minute, daily_budget_usd, monthly_budget_usd,
            cache_ttl_seconds, default_model, routes, updated_at
       FROM policies WHERE tenant_id = $1`,
    [tenantId],
  );
  if (!rows[0]) {
    throw new ApiError(404, "not_found", "policy not found");
  }
  return serializePolicy(rows[0]);
}

function serializePolicy(policy: {
  tenant_id: string;
  tokens_per_minute: number;
  daily_budget_usd: string | number;
  monthly_budget_usd: string | number;
  cache_ttl_seconds: number;
  default_model: string;
  routes: Record<string, Target[]>;
  updated_at: Date;
}) {
  return {
    tenant_id: policy.tenant_id,
    tokens_per_minute: Number(policy.tokens_per_minute),
    daily_budget_usd: Number(policy.daily_budget_usd),
    monthly_budget_usd: Number(policy.monthly_budget_usd),
    cache_ttl_seconds: Number(policy.cache_ttl_seconds),
    default_model: policy.default_model,
    routes: policy.routes,
    updated_at: policy.updated_at,
  };
}

async function loadKey(pool: Pool, tenantId: string, keyId: string): Promise<ApiKeyPublic> {
  const rows = await query<ApiKeyPublic>(
    pool,
    `SELECT id, tenant_id, name, key_prefix AS prefix, status, created_at, revoked_at
       FROM api_keys
      WHERE id = $1 AND tenant_id = $2`,
    [keyId, tenantId],
  );
  if (!rows[0]) {
    throw new ApiError(404, "not_found", "api key not found");
  }
  return rows[0];
}

async function syncTenant(pool: Pool, redis: Redis, channel: string, tenantId: string, type: string) {
  const policies = await query<PolicyRow>(
    pool,
    `SELECT t.id AS tenant_id, t.name, t.enabled,
            p.tokens_per_minute, p.daily_budget_usd, p.monthly_budget_usd,
            p.cache_ttl_seconds, p.default_model, p.routes
       FROM tenants t
       JOIN policies p ON p.tenant_id = t.id
      WHERE t.id = $1`,
    [tenantId],
  );
  if (policies[0]) {
    await writePolicy(redis, policies[0]);
  }
  await publishUpdate(redis, channel, { type, tenant_id: tenantId });
}

function isUniqueViolation(err: unknown): boolean {
  return typeof err === "object" && err !== null && "code" in err && (err as { code: string }).code === "23505";
}
