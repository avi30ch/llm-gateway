-- Reserve tokens-per-minute capacity and dollar budget before a provider call.
-- KEYS[1] TPM token bucket hash
-- KEYS[2] daily spend key
-- KEYS[3] monthly spend key
-- ARGV[1] tokens to reserve
-- ARGV[2] cost to reserve, in microdollars
-- ARGV[3] tokens per minute (0 = unlimited)
-- ARGV[4] daily budget microdollars (0 = unlimited)
-- ARGV[5] monthly budget microdollars (0 = unlimited)
--
-- Returns: {allowed, reason, tpm_remaining, daily_remaining, monthly_remaining, retry_after}
-- reason: 0 ok, 1 tpm, 2 daily, 3 monthly

local bucket_key = KEYS[1]
local daily_key = KEYS[2]
local monthly_key = KEYS[3]

local tokens_needed = tonumber(ARGV[1])
local cost_needed = tonumber(ARGV[2])
local tpm = tonumber(ARGV[3])
local daily_limit = tonumber(ARGV[4])
local monthly_limit = tonumber(ARGV[5])

if tokens_needed < 1 then
  tokens_needed = 1
end
if cost_needed < 0 then
  cost_needed = 0
end

local t = redis.call('TIME')
local now_ms = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
local now_unix = tonumber(t[1])

local tpm_remaining = tpm
local retry_after = 0

if tpm > 0 then
  local rate = tpm / 60.0
  local burst = tpm
  local data = redis.call('HMGET', bucket_key, 'tokens', 'ts')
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

  if tokens < tokens_needed then
    local deficit = tokens_needed - tokens
    retry_after = math.ceil(deficit / rate)
    if retry_after < 1 then
      retry_after = 1
    end
    tpm_remaining = math.floor(tokens)
    if tpm_remaining < 0 then
      tpm_remaining = 0
    end
    return {0, 1, tpm_remaining, daily_limit, monthly_limit, retry_after}
  end

  tokens = tokens - tokens_needed
  redis.call('HSET', bucket_key, 'tokens', tokens, 'ts', now_ms)
  local ttl_ms = math.ceil((burst / rate) * 1000) + 5000
  redis.call('PEXPIRE', bucket_key, ttl_ms)
  tpm_remaining = math.floor(tokens)
  if tpm_remaining < 0 then
    tpm_remaining = 0
  end
end

local daily_spent = tonumber(redis.call('GET', daily_key) or '0')
local monthly_spent = tonumber(redis.call('GET', monthly_key) or '0')

if daily_limit > 0 and (daily_spent + cost_needed) > daily_limit then
  -- Refund TPM reservation because the request will not run.
  if tpm > 0 then
    local data = redis.call('HMGET', bucket_key, 'tokens', 'ts')
    local tokens = tonumber(data[1]) or 0
    tokens = math.min(tpm, tokens + tokens_needed)
    redis.call('HSET', bucket_key, 'tokens', tokens, 'ts', now_ms)
  end
  local remaining = daily_limit - daily_spent
  if remaining < 0 then
    remaining = 0
  end
  return {0, 2, tpm_remaining, remaining, monthly_limit - monthly_spent, 60}
end

if monthly_limit > 0 and (monthly_spent + cost_needed) > monthly_limit then
  if tpm > 0 then
    local data = redis.call('HMGET', bucket_key, 'tokens', 'ts')
    local tokens = tonumber(data[1]) or 0
    tokens = math.min(tpm, tokens + tokens_needed)
    redis.call('HSET', bucket_key, 'tokens', tokens, 'ts', now_ms)
  end
  local remaining = monthly_limit - monthly_spent
  if remaining < 0 then
    remaining = 0
  end
  return {0, 3, tpm_remaining, daily_limit - daily_spent, remaining, 60}
end

daily_spent = tonumber(redis.call('INCRBY', daily_key, cost_needed))
monthly_spent = tonumber(redis.call('INCRBY', monthly_key, cost_needed))
redis.call('EXPIRE', daily_key, 172800)
redis.call('EXPIRE', monthly_key, 3456000)

local daily_remaining = daily_limit
if daily_limit > 0 then
  daily_remaining = daily_limit - daily_spent
  if daily_remaining < 0 then
    daily_remaining = 0
  end
end
local monthly_remaining = monthly_limit
if monthly_limit > 0 then
  monthly_remaining = monthly_limit - monthly_spent
  if monthly_remaining < 0 then
    monthly_remaining = 0
  end
end

return {1, 0, tpm_remaining, daily_remaining, monthly_remaining, 0}
