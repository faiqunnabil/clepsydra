# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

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

[Unreleased]: https://github.com/faiqunnabil/clepsydra/commits/main
