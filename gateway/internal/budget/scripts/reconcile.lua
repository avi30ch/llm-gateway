-- Adjust a reservation after the provider returns actual usage.
-- KEYS[1] token bucket hash
-- KEYS[2] daily cost key
-- KEYS[3] monthly cost key
-- ARGV[1] tokens per minute
-- ARGV[2] reserved tokens
-- ARGV[3] actual tokens
-- ARGV[4] reserved cost micros
-- ARGV[5] actual cost micros
-- ARGV[6] daily key ttl seconds
-- ARGV[7] monthly key ttl seconds
--
-- Returns: {remaining_tokens, daily_spent, monthly_spent}

local bucket = KEYS[1]
local daily_key = KEYS[2]
local monthly_key = KEYS[3]

local tpm = tonumber(ARGV[1])
local reserved_tokens = tonumber(ARGV[2])
local actual_tokens = tonumber(ARGV[3])
local reserved_cost = tonumber(ARGV[4])
local actual_cost = tonumber(ARGV[5])
local daily_ttl = tonumber(ARGV[6])
local monthly_ttl = tonumber(ARGV[7])

if tpm < 1 then
  tpm = 1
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

local delta_tokens = reserved_tokens - actual_tokens
tokens = tokens + delta_tokens
if tokens > burst then
  tokens = burst
end
if tokens < 0 then
  tokens = 0
end

local daily_spent = tonumber(redis.call('GET', daily_key) or '0')
local monthly_spent = tonumber(redis.call('GET', monthly_key) or '0')
local delta_cost = actual_cost - reserved_cost
daily_spent = daily_spent + delta_cost
monthly_spent = monthly_spent + delta_cost
if daily_spent < 0 then
  daily_spent = 0
end
if monthly_spent < 0 then
  monthly_spent = 0
end

redis.call('HSET', bucket, 'tokens', tokens, 'ts', now_ms)
local ttl_ms = math.ceil((burst / rate) * 1000) + 5000
redis.call('PEXPIRE', bucket, ttl_ms)

redis.call('SET', daily_key, daily_spent)
redis.call('EXPIRE', daily_key, daily_ttl)
redis.call('SET', monthly_key, monthly_spent)
redis.call('EXPIRE', monthly_key, monthly_ttl)

local remaining = math.floor(tokens)
if remaining < 0 then
  remaining = 0
end
return {remaining, daily_spent, monthly_spent}
