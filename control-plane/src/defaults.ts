export const defaultRoutes = {
  "gpt-4o-mini": [
    { provider: "openai", model: "gpt-4o-mini", region: "global" },
    { provider: "bedrock", model: "anthropic.claude-3-haiku-20240307-v1:0", region: "us-east-1" },
  ],
  "claude-3-haiku": [
    { provider: "bedrock", model: "anthropic.claude-3-haiku-20240307-v1:0", region: "us-east-1" },
    { provider: "openai", model: "gpt-4o-mini", region: "global" },
  ],
};

export const defaultPolicy = {
  tokens_per_minute: 20000,
  daily_budget_usd: 5,
  monthly_budget_usd: 50,
  cache_ttl_seconds: 120,
  default_model: "gpt-4o-mini",
  routes: defaultRoutes,
};
