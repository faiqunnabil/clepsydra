# Clepsydra

> Per-key rate limiting and adaptive load shedding for Go servers, in one decision per request.

[![CI](https://github.com/faiqunnabil/clepsydra/actions/workflows/ci.yml/badge.svg)](https://github.com/faiqunnabil/clepsydra/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/faiqunnabil/clepsydra.svg)](https://pkg.go.dev/github.com/faiqunnabil/clepsydra)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

> [!WARNING]
> Clepsydra is under active development toward v0.1.0. The API is not usable yet and will change.

Clepsydra decides whether a request may enter your server based on two signals:

1. **Per-key quota** (per IP, user, tenant or API key) using GCRA, with state in local memory or Redis/Valkey.
2. **Current server capacity** using an adaptive concurrency limit (Gradient2-style) that tracks latency and respects request priority.

Both are combined in one `Gate` that produces one `Decision`, translated consistently to HTTP (429/503, IETF `RateLimit` and `RateLimit-Policy` headers, `Retry-After`) and gRPC (`RESOURCE_EXHAUSTED`/`UNAVAILABLE` with `RetryInfo`).

## Planned for v0.1

| Area | Scope |
|---|---|
| Core | `Rate`, `Quota`, `Decision`, `Limiter`, `Shedder`, `Gate`, `Hooks`; zero external dependencies |
| Stores | In-memory (sharded, monotonic clock) and Redis/Valkey (atomic Lua, server time, Cluster) |
| Failure handling | Fail-open, fail-closed, local fallback, circuit breaker, per-call timeout |
| Adapters | `net/http` (works with chi, gorilla and `http.ServeMux`), gRPC interceptors, Prometheus metrics |
| Proof | Differential tests against an exact model, store conformance suite, zero-allocation hot path enforced by tests, open-loop load simulation |

## Requirements

Go 1.26 or newer. Clepsydra supports the two most recent Go releases.

## Why the name

A clepsydra (Greek *klepsydra*, "water thief") is a water clock: a vessel that lets water drip out through a narrow hole at a steady rate. Athenian courts used it around 430 BC to ration speaking time, giving both sides of a case the same amount of water. Orators called their allotted time "my water".

That is rate limiting: a steady emission interval, a quota sized per case, equal shares per party, and a court officer who stops the clock. Pronounced *KLEP-sih-druh*.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Report security issues privately as described in [SECURITY.md](SECURITY.md).

## License

[Apache-2.0](LICENSE)
