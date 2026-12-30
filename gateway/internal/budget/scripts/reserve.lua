-- Reserve estimated tokens and cost before calling a provider.
-- KEYS[1] token bucket hash
-- KEYS[2] daily cost key
-- KEYS[3] monthly cost key
-- ARGV[1] tokens per minute (bucket capacity and refill over 60s)
-- ARGV[2] tokens requested
-- ARGV[3] cost micros requested
-- ARGV[4] daily budget micros (0 = unlimited)
-- ARGV[5] monthly budget micros (0 = unlimited)
-- ARGV[6] daily key ttl seconds
-- ARGV[7] monthly key ttl seconds
--
-- Returns: {allowed, remaining_tokens, retry_after, reset_unix, tpm_limit, daily_spent, monthly_spent, reason}
-- reason: 0 ok, 1 tokens, 2 daily budget, 3 monthly budget

local bucket = KEYS[1]
local daily_key = KEYS[2]
local monthly_key = KEYS[3]

local tpm = tonumber(ARGV[1])
local requested = tonumber(ARGV[2])
local cost = tonumber(ARGV[3])
local daily_budget = tonumber(ARGV[4])
local monthly_budget = tonumber(ARGV[5])
local daily_ttl = tonumber(ARGV[6])
local monthly_ttl = tonumber(ARGV[7])

if tpm < 1 then
  tpm = 1
end
if requested < 1 then
  requested = 1
end

local rate = tpm / 60.0
local burst = tpm

local t = redis.call('TIME')
local now_ms = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)

local data = redis.call('HMGET', bucket, 'tokens', 'ts')
local tokens = tonumber(data[1])
local ts = tonumber(data[2])
if tokens == nil or ts == nil then
  tokens = burst
  ts = now_ms
end

local elapsed_ms = now_ms - ts
if elapsed_ms < 0 then
  elapsed_ms = 0
end
tokens = math.min(burst, tokens + (elapsed_ms / 1000.0) * rate)

local daily_spent = tonumber(redis.call('GET', daily_key) or '0')
local monthly_spent = tonumber(redis.call('GET', monthly_key) or '0')

local allowed = 0
local retry_after = 0
local reason = 0

if daily_budget > 0 and (daily_spent + cost) > daily_budget then
  reason = 2
  retry_after = 60
elseif monthly_budget > 0 and (monthly_spent + cost) > monthly_budget then
  reason = 3
  retry_after = 60
elseif tokens >= requested then
  allowed = 1
  tokens = tokens - requested
  daily_spent = daily_spent + cost
  monthly_spent = monthly_spent + cost
  redis.call('SET', daily_key, daily_spent)
  redis.call('EXPIRE', daily_key, daily_ttl)
  redis.call('SET', monthly_key, monthly_spent)
  redis.call('EXPIRE', monthly_key, monthly_ttl)
else
  reason = 1
  local deficit = requested - tokens
  if rate > 0 then
    retry_after = math.ceil(deficit / rate)
  else
    retry_after = 1
  end
  if retry_after < 1 then
    retry_after = 1
  end
end

redis.call('HSET', bucket, 'tokens', tokens, 'ts', now_ms)
local ttl_ms = math.ceil((burst / rate) * 1000) + 5000
redis.call('PEXPIRE', bucket, ttl_ms)

local remaining = math.floor(tokens)
if remaining < 0 then
  remaining = 0
end

local reset_unix = tonumber(t[1])
if rate > 0 and tokens < burst then
  reset_unix = reset_unix + math.ceil((burst - tokens) / rate)
end

return {allowed, remaining, retry_after, reset_unix, math.floor(tpm), daily_spent, monthly_spent, reason}
