# Benchmarks

Measured on this machine against the mock providers. The mock adds a fixed 20 ms delay so cache hits are easy to see. Tenant token and dollar limits were set to unlimited for the run, so the numbers measure gateway overhead rather than `429`s.

k6, 20 VUs for 12s:

| Path | Throughput | p50 | p95 |
| --- | --- | --- | --- |
| Mock provider directly, unique prompts | 729 req/s | 24.93 ms | 38.46 ms |
| Gateway, unique prompts (cache misses) | 311 req/s | 57.07 ms | 111.01 ms |
| Gateway, identical prompts (cache hits) | 601 req/s | 26.33 ms | 73.74 ms |

All recorded gateway requests returned HTTP 200.

What those numbers mean:

- A cache miss through the gateway added about 32 ms at p50 versus calling the mock directly (57.07 ms vs 24.93 ms). That extra time is auth, Redis budget reservation, cache lookup, and the provider hop.
- Cache hits ran at 601 req/s versus 311 req/s on misses, and p50 dropped from 57.07 ms to 26.33 ms. Hits skip the mock provider.
- A single sequential cache hit on the same process was about 4 ms, versus about 23 ms for a direct mock call. The k6 hit run is slower than that because 20 clients share one gateway and Redis.

Reproduce with the stack up:

```bash
make bench
```

These numbers include localhost hops, JSON access logs, Redis Lua, and the mock provider delay. They are a local baseline, not a production capacity claim.
