export const defaultRoutes = [
  {
    alias: "gpt-4o-mini",
    targets: [
      { provider: "openai", model: "gpt-4o-mini" },
      { provider: "bedrock", model: "anthropic.claude-3-haiku-20240307-v1:0", region: "us-east-1" },
    ],
  },
  {
    alias: "claude-haiku",
    targets: [
      { provider: "bedrock", model: "anthropic.claude-3-haiku-20240307-v1:0", region: "us-east-1" },
      { provider: "openai", model: "gpt-4o-mini" },
    ],
  },
];

export const defaultPolicy = {
  tokens_per_minute: 100000,
  daily_budget_usd: 25,
  monthly_budget_usd: 250,
  cache_enabled: true,
  cache_ttl_seconds: 300,
  default_model: "gpt-4o-mini",
  routes: defaultRoutes,
};
