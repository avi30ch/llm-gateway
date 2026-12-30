import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest";
import request from "supertest";
import Redis from "ioredis";
import { createPool, migrate } from "../src/db";
import { createApp } from "../src/app";
import { hashApiKey } from "../src/hash";
import type { Pool } from "pg";

const databaseUrl = process.env.DATABASE_URL ?? "postgres://llmgw:llmgw@127.0.0.1:5432/llmgw_test";
const redisUrl = process.env.REDIS_URL ?? "redis://localhost:6379";
const adminKey = "test-admin-key";

let pool: Pool;
let redis: Redis;
let app: ReturnType<typeof createApp>;

beforeAll(async () => {
  pool = createPool(databaseUrl);
  redis = new Redis(redisUrl);
  await migrate(pool);
  app = createApp({
    pool,
    redis,
    adminApiKey: adminKey,
    channel: "llmgw:policy-updates",
    logLevel: "silent",
  });
});

beforeEach(async () => {
  await pool.query("TRUNCATE api_keys, policies, tenants CASCADE");
  const keys = await redis.keys("llmgw:*");
  if (keys.length > 0) {
    await redis.del(...keys);
  }
});

afterAll(async () => {
  await redis.quit();
  await pool.end();
});

function admin() {
  return { "X-Admin-Key": adminKey };
}

describe("control plane REST API", () => {
  it("rejects unauthenticated requests with a consistent error envelope", async () => {
    const res = await request(app).get("/v1/tenants");
    expect(res.status).toBe(401);
    expect(res.body.error.code).toBe("unauthorized");
  });

  it("serves the OpenAPI spec", async () => {
    const res = await request(app).get("/openapi.yaml");
    expect(res.status).toBe(200);
    expect(res.text).toContain("LLM Gateway Control Plane REST API");
    expect(res.text).toContain("/v1/tenants/{tenantId}/api-keys");
  });

  it("creates a tenant with a default policy and syncs Redis", async () => {
    const res = await request(app).post("/v1/tenants").set(admin()).send({ name: "acme" });

    expect(res.status).toBe(201);
    expect(res.headers.location).toBe(`/v1/tenants/${res.body.data.id}`);
    expect(res.body.data.name).toBe("acme");

    const cached = await redis.get(`llmgw:tenant:${res.body.data.id}:policy`);
    expect(cached).toBeTruthy();
    const policy = JSON.parse(cached!);
    expect(policy.tokens_per_minute).toBe(100000);
    expect(policy.default_model).toBe("gpt-4o-mini");
    expect(policy.routes[0].targets[1].provider).toBe("bedrock");
  });

  it("paginates tenant listing", async () => {
    for (const name of ["one", "two", "three"]) {
      await request(app).post("/v1/tenants").set(admin()).send({ name });
    }

    const first = await request(app).get("/v1/tenants?limit=2").set(admin());
    expect(first.status).toBe(200);
    expect(first.body.data).toHaveLength(2);
    expect(first.body.pagination.next_cursor).toBeTruthy();

    const second = await request(app)
      .get(`/v1/tenants?limit=2&cursor=${encodeURIComponent(first.body.pagination.next_cursor)}`)
      .set(admin());
    expect(second.body.data).toHaveLength(1);
    expect(second.body.pagination.next_cursor).toBeNull();
  });

  it("creates, rotates, and revokes API keys without storing plaintext", async () => {
    const tenant = await request(app).post("/v1/tenants").set(admin()).send({ name: "keys-co" });
    const tenantId = tenant.body.data.id;

    const created = await request(app).post(`/v1/tenants/${tenantId}/api-keys`).set(admin()).send({ name: "primary" });
    expect(created.status).toBe(201);
    expect(created.body.data.secret).toMatch(/^lgw_/);

    const hash = hashApiKey(created.body.data.secret);
    const stored = await pool.query("SELECT key_hash FROM api_keys WHERE id = $1", [created.body.data.id]);
    expect(stored.rows[0].key_hash).toBe(hash);
    expect(stored.rows[0].key_hash).not.toBe(created.body.data.secret);

    const listed = await request(app).get(`/v1/tenants/${tenantId}/api-keys`).set(admin());
    expect(listed.body.data[0].secret).toBeUndefined();

    const rotated = await request(app).post(`/v1/tenants/${tenantId}/api-keys/${created.body.data.id}/rotate`).set(admin());
    expect(rotated.status).toBe(201);
    expect(rotated.body.data.secret).not.toBe(created.body.data.secret);

    const oldRedis = await redis.get(`llmgw:apikey:${hash}`);
    expect(oldRedis).toBeNull();

    const revoked = await request(app).delete(`/v1/tenants/${tenantId}/api-keys/${rotated.body.data.id}`).set(admin());
    expect(revoked.status).toBe(200);
    expect(revoked.body.data.status).toBe("revoked");
    const newHash = hashApiKey(rotated.body.data.secret);
    expect(await redis.get(`llmgw:apikey:${newHash}`)).toBeNull();
  });

  it("replaces a policy through /v1/policies and publishes the change", async () => {
    const tenant = await request(app).post("/v1/tenants").set(admin()).send({ name: "policy-co" });
    const tenantId = tenant.body.data.id;

    const updated = await request(app).put(`/v1/policies/${tenantId}`).set(admin()).send({
      tokens_per_minute: 5000,
      daily_budget_usd: 2,
      monthly_budget_usd: 20,
      cache_enabled: false,
      cache_ttl_seconds: 30,
      default_model: "claude-haiku",
      routes: [
        {
          alias: "claude-haiku",
          targets: [{ provider: "bedrock", model: "anthropic.claude-3-haiku-20240307-v1:0", region: "us-west-2" }],
        },
      ],
    });
    expect(updated.status).toBe(200);
    expect(updated.body.data.tokens_per_minute).toBe(5000);

    const cached = JSON.parse((await redis.get(`llmgw:tenant:${tenantId}:policy`))!);
    expect(cached.default_model).toBe("claude-haiku");
    expect(cached.cache_enabled).toBe(false);

    const listed = await request(app).get("/v1/policies").set(admin());
    expect(listed.body.data[0].tenant_id).toBe(tenantId);
  });

  it("returns live usage metrics for a tenant", async () => {
    const tenant = await request(app).post("/v1/tenants").set(admin()).send({ name: "metrics-co" });
    const tenantId = tenant.body.data.id;

    await redis.set(`llmgw:usage:${tenantId}:requests`, 9);
    await redis.set(`llmgw:usage:${tenantId}:allowed`, 7);
    await redis.set(`llmgw:usage:${tenantId}:limited`, 2);
    await redis.set(`llmgw:usage:${tenantId}:cache_hits`, 3);
    await redis.set(`llmgw:usage:${tenantId}:fallbacks`, 1);
    await redis.set(`llmgw:usage:${tenantId}:prompt_tokens`, 100);
    await redis.set(`llmgw:usage:${tenantId}:completion_tokens`, 40);
    await redis.set(`llmgw:usage:${tenantId}:cost_micros`, 2500);
    await redis.set(`llmgw:usage:${tenantId}:latency_ms_sum`, 80);
    await redis.set(`llmgw:usage:${tenantId}:latency_count`, 4);

    const res = await request(app).get(`/v1/tenants/${tenantId}/metrics`).set(admin());
    expect(res.status).toBe(200);
    expect(res.body.data.requests).toBe(9);
    expect(res.body.data.cache_hits).toBe(3);
    expect(res.body.data.cost_usd).toBe(0.0025);
    expect(res.body.data.avg_latency_ms).toBe(20);
  });
});
