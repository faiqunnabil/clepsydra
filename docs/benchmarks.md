# Benchmarks

All numbers on this page are measured, not targets, and are published as they came out, including where Clepsydra misses a target or loses to another library. The raw `go test` output is in [bench/results](../bench/results).

## Machine

| | |
|---|---|
| CPU | Intel Core i5-13420H (8 cores, 12 threads), laptop |
| Memory | 16 GB |
| OS | Windows 11 Home, vendor power plan, on AC power |
| Go | 1.26.0, `GOMAXPROCS` 12 |
| Redis | `redis:8-alpine` in Docker Desktop 29.9 on the same machine |
| Date | 2026-12-08 |

A laptop under Windows is a noisy environment: turbo boost, background processes and the power plan move results by 10–30% between runs, and the `±` columns show it. The i5-13420H mixes performance and efficiency cores, and a single run can land on an efficiency core and take three times as long; before-and-after comparisons on this page therefore alternate the two test binaries run by run, so both see the same conditions. The PRD targets assume Linux on a modern x86-64 server; treat these numbers as an upper bound. The nightly workflow reruns everything on a GitHub-hosted Linux runner and keeps the output as an artifact.

## Reproduce

```sh
make bench                      # core micro benchmarks and comparisons, -count 10
docker run -d -p 6379:6379 redis:8-alpine
CLEPSYDRA_BENCH_REDIS=localhost:6379 make bench BENCHCOUNT=6
go run golang.org/x/perf/cmd/benchstat@v0.0.0-20261208171149-96dec0409c4f results.txt
```

## Micro benchmarks (PRD §16.1)

`go test -run '^$' -bench . -benchmem -count 6` in the core module, summarized with `benchstat`.

| Benchmark | Target ns/op | Measured ns/op | Target allocs | Measured allocs | Verdict |
|---|---|---|---|---|---|
| `BenchmarkGCRA` (pure function) | ≤ 15 | 5.2 ± 29% | 0 | 0 | Met |
| `BenchmarkMemstoreTake/existing` | ≤ 60 | 38.3 ± 22% | 0 | 0 | Met |
| `BenchmarkMemstoreTakeParallel` (10k keys, 12 threads) | report scaling | 23.1 ± 2% | 0 | 0 | About 43M updates/s; see below |
| `BenchmarkLimiterAllow` (memstore) | ≤ 120 | 92.6 ± 7% | 0 | 0 | Met |
| `BenchmarkShedderAcquireDone` | ≤ 80 | 24.8 ± 3% | 0 | 0 | Met |
| `BenchmarkShedderParallel` | report contention | 71.8 ± 8% | 0 | 0 | 3× serial: the shared in-flight counter |
| `BenchmarkGateAdmit` (shedder and two memstore rules) | ≤ 300 | 213 ± 14% | 0 | 0 | Met |
| `BenchmarkHTTPMiddleware` (minus the empty handler, 3.3 ns) | ≤ 1500 | 428 ± 11% | ≤ 3 | 3 | Met |
| `BenchmarkRedisTake` (local container) | report p50/p99 | see [Redis](#redis) | report | 23 | Reported |

- `BenchmarkGateAdmit` is a shedder cycle plus two limiter calls, so it tracks those benchmarks. The first run measured 314 ns, 5% over target. After the shedder change below it measured 273 ns, within noise; batching the memstore cleanup then brought it to 213 ns, 19% below the same-session baseline of 264 ns (p = 0.002, alternated runs).
- The shedder rows were measured again after the window accumulator was sharded (see [Adaptive concurrency limiter](#adaptive-concurrency-limiter)); raw output in `bench/results/2026-12-08-windows-i5-13420H-shedder-{mutex,sharded}.txt`.
- `BenchmarkMemstoreTakeParallel` updates existing keys from 12 threads at about 43 million operations a second in total. A CPU profile showed a quarter of the time in the cleanup that sampled the shard for expired keys on every write, most of it in starting a map iteration. Cleanup now runs on every 16th write of a shard and inspects 32 entries, the same two per write as before, which drops its share of the profile from 26% to 15%. Two per write is the floor: at one per write a stream of one-off keys arrives as fast as it is reclaimed and the expired backlog grows without bound, which `TestCleanupBoundsExpiredKeys` guards against. Wall-clock results for this benchmark vary by ± 40–70% between alternated runs on this machine, too much to report a speedup; raw output in `bench/results/2026-12-08-windows-i5-13420H-memstore-cleanup-{before,after}.txt`. The first measurement of this benchmark started every goroutine at the same key and let keys expire between visits; it was fixed before these numbers were taken.
- The three allocations in the HTTP middleware are the `RateLimit` and `RateLimit-Policy` header values and the header slice; a deny with no rules allocates none.

## Comparison with other libraries (PRD §16.2)

The [`bench`](../bench/bench_test.go) module runs each library under the same conditions: 10,000 keys visited round-robin, the same long-run rate, and every library's constructor defaults otherwise. `serial` is one goroutine; `parallel` is `b.RunParallel` on 12 threads with each goroutine starting at a different key.

| Library | Version | Algorithm | Per-key state |
|---|---|---|---|
| Clepsydra `memstore` | this repository | GCRA | Sharded map with a key cap and eviction |
| `golang.org/x/time/rate` | v0.16.0 | Token bucket | `sync.Map` of `*rate.Limiter`, never evicted (the usual pattern) |
| `sethvargo/go-limiter` | v1.2.0 | Tokens per interval | Map with a background sweeper |
| `ulule/limiter/v3` | v3.11.2 | Fixed window counter | `memory` store with a background cleaner |
| `go-redis/redis_rate/v10` | v10.0.1 | GCRA in Lua | Redis |
| `failsafe-go` `adaptivelimiter` | v0.9.8 | Adaptive concurrency | n/a |

### Allowed request, existing key

| Library | serial ns/op | parallel ns/op | allocs/op |
|---|---|---|---|
| Clepsydra | 178 ± 14% | 33.8 ± 7% | 0 |
| `x/time/rate` | 63.3 ± 25% | 11.4 ± 9% | 0 |
| `sethvargo/go-limiter` | 65.4 ± 15% | 10.2 ± 25% | 0 |
| `ulule/limiter` | 144 ± 17% | 30.0 ± 8% | 2 |

### Denied request

| Library | ns/op | allocs/op |
|---|---|---|
| Clepsydra | 88.5 ± 16% | 0 |
| `x/time/rate` | 44.1 ± 38% | 0 |
| `sethvargo/go-limiter` | 36.6 ± 13% | 0 |
| `ulule/limiter` | 89.7 ± 13% | 2 |

**Clepsydra is slower than `x/time/rate` and `go-limiter` on the in-memory path**, by roughly 2.5–3× serially and 3× in parallel. The extra work is deliberate, and each piece has a cost:

- The `Limiter` is the same code path for every store: it prefixes the key with the rule name in a pooled buffer and calls the store through the `Store` interface. For `memstore` it skips the store timeout, and the circuit breaker is off unless configured.
- `memstore` hashes the key to pick a shard and takes the shard's mutex. `x/time/rate` in a `sync.Map` reads the map without locking.
- `memstore` bounds memory: a key cap with eviction, and each write also samples its shard to remove keys whose bucket is full again. The `sync.Map` pattern keeps every key forever, so a scan over many IPs grows it without limit.
- The decision returns the full quota state (remaining, reset, retry-after) needed for `RateLimit` headers; `x/time/rate`'s `Allow` returns a bool.

At under 200 ns per decision, the limiter is still far below the cost of handling an HTTP request, and it allocates nothing. If a single in-process bucket per key with no eviction is all you need, `x/time/rate` is faster.

When a key's bucket is full again it is removed, and the next request re-inserts it, which costs one allocation for the key copy. The benchmark avoids that path by revisiting every key before it refills; it is the path a client with sporadic requests takes.

### Redis

Clepsydra `redisstore` against `redis_rate`, both running GCRA in one Lua script per call, through the same `go-redis` client with a pool of 64 connections.

| Library | serial µs/op | parallel µs/op | serial p50 | serial p99 | allocs/op |
|---|---|---|---|---|---|
| Clepsydra `redisstore` | 314 ± 29% | 83.5 ± 20% | ≈ 0.5 ms | 1.42 ms | 23 |
| `redis_rate` | 327 ± 70% | 91.6 ± 20% | ≈ 0.4 ms | 1.26 ms | 20 |

Both are dominated by the round trip to Redis through Docker Desktop's virtual network, and the difference between them is within noise. Clepsydra allocates three more objects per call: its script returns the full quota state and goes through the timeout context. On Windows the monotonic clock ticks in steps of about 0.5 ms, so the p50 values are quantized; several runs reported 0 for p50. Measure percentiles on Linux.

### Adaptive concurrency limiter

One acquire and release cycle with the limit far above in-flight requests, so every request is admitted.

| Library | serial ns/op | parallel ns/op | allocs/op |
|---|---|---|---|
| Clepsydra `Shedder` with `Gradient2` | 30.4 ± 17% | 73.1 ± 5% | 0 |
| `failsafe-go` `adaptivelimiter` | 114 ± 5% | 220 ± 5% | 1 |

In v0.2.0 every `Done` took one mutex to add its sample to the window, and the in-flight counter shared a cache line with the limit that every `Acquire` reads; on 12 threads a cycle cost 160 ns, 6× the serial cost. Samples now go to per-shard atomic counters, chosen by the in-flight count each `Done` sees, and the mutex is taken only when a window may close. On 12 threads a cycle costs 72 ns (−55%); serial cost is unchanged within noise. A later comparison of v0.2.0 against v0.2.1 with alternated runs confirmed −60% on 12 threads and −40% on 4 (raw output in `bench/results/2026-12-08-windows-i5-13420H-v0.2.0-vs-v0.2.1-{before,after}.txt`). What remains is the in-flight counter, which every request must update to keep the limit exact. One shedder now handles about 14 million decisions a second.

The two limiters do not have the same algorithm: `failsafe-go` estimates a latency quantile with a t-digest and correlates in-flight with throughput, while `Gradient2` compares short and long average RTT. The comparison is of overhead, not of control quality; the [simulation](simulation.md) shows control quality.
