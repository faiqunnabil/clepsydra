# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [redisstore/0.2.1] - 2026-12-09

`redisstore` only. No API change.

### Security

- Raises the minimum `github.com/klauspost/compress` to v1.20.2 (GO-2026-6865) and `golang.org/x/crypto` to v0.60.0 (GO-2026-5932). `redisstore` does not use the affected packages; the bump clears vulnerability scanner reports in projects that depend on it.

## [grpcgate/0.2.1] - 2026-12-09

`grpcgate` only. No API change.

### Security

- Raises the minimum `golang.org/x/net` to v0.62.0 (GO-2026-6860, GO-2026-6866). `grpcgate` does not use the affected `x/net/html` package; the bump clears vulnerability scanner reports in projects that depend on it.

## [0.3.0] - 2026-12-09

Core module only; `redisstore`, `grpcgate` and `prom` stay at v0.2.0 and work with it. No API change, but the default `Gradient2` behaves differently under a slower dependency, hence the minor version.

### Changed

- `Gradient2` no longer shrinks the limit below the point where cuts stop lowering latency. When three consecutive reductions leave the RTT where it was, as with a slower dependency, it takes the current RTT as its baseline and restores the earlier one once latency falls back. In the simulated 3× dependency slowdown (S3), goodput during the slowdown rose from 235 to 483 req/s and recovery time fell from 11 s to 0, with no change in the other scenarios.

## [0.2.1] - 2026-12-08

Core module only; `redisstore`, `grpcgate` and `prom` stay at v0.2.0 and work with it. No API change. Figures compare v0.2.0 and v0.2.1 in alternated benchmark runs on an i5-13420H.

### Changed

- `Shedder` records window samples in per-shard atomic counters and takes its mutex only when a window may close. An acquire and release cycle costs 60% less on 12 threads and 40% less on 4; single-threaded cost is unchanged.
- `memstore` cleans up expired keys in batches on every 16th write of a shard instead of on every write, at the same reclamation rate.
- Together, a `Gate` decision with a shedder and two memstore rules costs about 20% less.

## [0.2.0] - 2026-12-08

The core module and `redisstore`, `grpcgate` and `prom` are all tagged v0.2.0.

### Changed

- **Breaking:** the module path moved from `github.com/faiqunnabil/clepsydra` to `github.com/gopolis/clepsydra`, for the core and for `redisstore`, `grpcgate` and `prom`. Update imports and `go.mod` requires to the new path.

## [0.1.0] - 2026-12-08

First release of the core module and of `redisstore`, `grpcgate` and `prom`, all tagged v0.1.0.

### Added

- `Rate`, `Quota` and quota validation.
- `Decision`, `Outcome`, `Priority` and `Signal` types.
- Sentinel errors for invalid quotas, oversized costs, unsupported store operations, store timeouts and an open circuit breaker.
- `Store` SPI with optional `Resetter` and `Refunder` extensions.
- `Limiter` with `Allow`, `AllowN`, `AllowQuota`, `Peek`, `Reset` and atomic `SetQuota`.
- Fail policies `FailOpen` (default), `FailClosed` and `FailLocal`, a per-call store timeout, a store circuit breaker and a local deny cache.
- `Hooks` for decisions, store calls and breaker state changes; optional `slog` warnings.
- `memstore`: sharded in-memory store on the monotonic clock with a key cap and eviction, no background goroutines.
- `clepsydratest`: `StoreConformance` suite for third-party stores and a fault-injecting `FaultStore`.
- `Shedder`: adaptive concurrency limiting with Critical, Default and Sheddable priorities, windowed limit updates and zero-allocation tokens; the `clepsydradebug` build tag detects tokens finished twice.
- Concurrency limits `Fixed`, `AIMD` and `Gradient2`.
- `Gate`: one admission decision from a shedder and several rate limit rules, refunding earlier rules when a later one denies.
- `httpgate`: `net/http` middleware with 429 and 503 problem responses, IETF draft-12 `RateLimit-Policy` and `RateLimit` headers, optional legacy headers, `Retry-After` with jitter for overload, and a response writer that keeps flushing, hijacking and `http.ResponseController` working.
- `httpgate` key functions: `ClientIP` with trusted proxies, `X-Forwarded-For`, `Forwarded`, `X-Real-IP`, `CF-Connecting-IP` and IPv6 /64 grouping, plus `Header`, `ContextValue`, `Static` and `Compose`.
- `grpcgate`: unary and stream server interceptors answering `ResourceExhausted` with `QuotaFailure` and `RetryInfo`, `Unavailable` with `RetryInfo` and `grpc-retry-pushback-ms`, the same rate limit headers as `httpgate`, and `PeerIP`, `Metadata` and `Method` key functions; health and reflection are always exempt.
- `prom`: Prometheus collector for decisions, store latency, breaker state, deny cache hits, shedder limit, in-flight, rejections and RTT, and memstore keys and evictions, with no key-derived labels.
- `Shedder.Name`.
- `redisstore`: Redis and Valkey store running GCRA in one Lua script on the server clock, with key hashing, a configurable prefix and script preloading; tested against Redis 6.2 to 8, Valkey 7.2 to 9 and Redis Cluster.

[Unreleased]: https://github.com/gopolis/clepsydra/compare/v0.3.0...HEAD
[redisstore/0.2.1]: https://github.com/gopolis/clepsydra/compare/redisstore/v0.2.0...redisstore/v0.2.1
[grpcgate/0.2.1]: https://github.com/gopolis/clepsydra/compare/grpcgate/v0.2.0...grpcgate/v0.2.1
[0.3.0]: https://github.com/gopolis/clepsydra/compare/v0.2.1...v0.3.0
[0.2.1]: https://github.com/gopolis/clepsydra/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/gopolis/clepsydra/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/gopolis/clepsydra/releases/tag/v0.1.0
