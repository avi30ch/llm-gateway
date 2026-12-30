# Benchmarks

Measured on this machine with the Docker Compose stack and mock providers. The mock OpenAI server was configured with `MOCK_LATENCY_MS=5`. The demo tenant limits were raised so the run measured gateway overhead rather than `429`s.

Reproduce with `make up` and `make bench`.

## Go load tool

400 requests, 20 concurrent clients.

| Path | Throughput | p50 | p95 | p99 |
| --- | --- | --- | --- | --- |
| Mock OpenAI provider directly | 1322.2 req/s | 11.007 ms | 33.851 ms | 38.729 ms |
| Gateway, unique prompts (cache miss) | 335.4 req/s | 43.648 ms | 183.848 ms | 207.821 ms |
| Gateway, identical prompts (cache hit) | 1034.5 req/s | 18.277 ms | 36.342 ms | 46.062 ms |

Cache hits were about 3.1x the cache-miss throughput and cut p50 latency from 43.6 ms to 18.3 ms. All recorded requests returned HTTP 200.

## k6

20 VUs for 10s against the gateway with unique prompts:

| Path | Throughput | p50 | p95 |
| --- | --- | --- | --- |
| Gateway, cache miss | 427.6 req/s | 42.3 ms | 87.15 ms |

All 4283 k6 requests returned HTTP 200.

These numbers include localhost hops, JSON access logs, Redis budget scripts, and the mock provider. They are a local baseline, not a production capacity claim.
