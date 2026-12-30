-- Reconcile a reservation with actual usage after the provider returns.
-- KEYS[1] TPM token bucket hash
-- KEYS[2] daily spend key
-- KEYS[3] monthly spend key
-- ARGV[1] token delta (actual - reserved). Negative refunds tokens.
-- ARGV[2] cost delta microdollars (actual - reserved). Negative refunds spend.
-- ARGV[3] tokens per minute (0 = unlimited)

local bucket_key = KEYS[1]
local daily_key = KEYS[2]
local monthly_key = KEYS[3]
local token_delta = tonumber(ARGV[1])
local cost_delta = tonumber(ARGV[2])
local tpm = tonumber(ARGV[3])

local t = redis.call('TIME')
local now_ms = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)

if tpm > 0 and token_delta ~= 0 then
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
  -- Negative delta refunds unused reservation. Positive delta charges extra.
  tokens = tokens - token_delta
  if tokens > burst then
    tokens = burst
  end
  redis.call('HSET', bucket_key, 'tokens', tokens, 'ts', now_ms)
  local ttl_ms = math.ceil((burst / rate) * 1000) + 5000
  redis.call('PEXPIRE', bucket_key, ttl_ms)
end

if cost_delta ~= 0 then
  redis.call('INCRBY', daily_key, cost_delta)
  redis.call('INCRBY', monthly_key, cost_delta)
  redis.call('EXPIRE', daily_key, 172800)
  redis.call('EXPIRE', monthly_key, 3456000)
end

return {1}
