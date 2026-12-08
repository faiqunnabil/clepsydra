-- SPDX-License-Identifier: Apache-2.0
-- GCRA in integer microseconds. Returns {allowed, remaining, retry_after_us, reset_after_us}.
-- KEYS[1]: state key
-- ARGV[1]: emission interval in µs (>= 1)
-- ARGV[2]: tau = emission interval × burst in µs
-- ARGV[3]: cost (>= 0)
-- ARGV[4]: now in µs, or "" to use the server's TIME
-- ARGV[5]: "take", "refund" or "reset"
if ARGV[5] == "reset" then
  redis.call('DEL', KEYS[1])
  return {1, 0, 0, 0}
end

local e    = tonumber(ARGV[1])
local tau  = tonumber(ARGV[2])
local cost = tonumber(ARGV[3])
-- With client time, keys live 1s longer so clock drift between the client
-- and the server never expires state early. A stale key is harmless:
-- a TAT before now means a full bucket.
local slack = 0
local now
if ARGV[4] ~= "" then
  now = tonumber(ARGV[4])
  slack = 1000
else
  local t = redis.call('TIME')
  now = tonumber(t[1]) * 1000000 + tonumber(t[2])
end

local tat = tonumber(redis.call('GET', KEYS[1])) or now
if tat < now then tat = now end

if ARGV[5] == "refund" then
  local nt = tat - e * cost
  if nt <= now then
    redis.call('DEL', KEYS[1])
    return {1, 0, 0, 0}
  end
  redis.call('SET', KEYS[1], string.format('%d', nt), 'PX', math.ceil((nt - now) / 1000) + slack)
  return {1, 0, 0, nt - now}
end

local new_tat  = tat + e * cost
local allow_at = new_tat - tau
if now < allow_at then
  return {0, math.floor((now - (tat - tau)) / e), allow_at - now, tat - now}
end
if cost > 0 then
  redis.call('SET', KEYS[1], string.format('%d', new_tat), 'PX', math.ceil((new_tat - now) / 1000) + slack)
end
return {1, math.floor((now - (new_tat - tau)) / e), 0, new_tat - now}
