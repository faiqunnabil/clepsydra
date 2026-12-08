# Clepsydra

> Per-key rate limiting and adaptive load shedding for Go servers, in one decision per request.

[![CI](https://github.com/gopolis/clepsydra/actions/workflows/ci.yml/badge.svg)](https://github.com/gopolis/clepsydra/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/gopolis/clepsydra.svg)](https://pkg.go.dev/github.com/gopolis/clepsydra)
[![Release](https://img.shields.io/github/v/release/gopolis/clepsydra)](https://github.com/gopolis/clepsydra/releases/latest)
[![OpenSSF Scorecard](https://api.securityscorecards.dev/projects/github.com/gopolis/clepsydra/badge)](https://scorecard.dev/viewer/?uri=github.com/gopolis/clepsydra)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

> [!WARNING]
> Clepsydra is pre-1.0. The API may change in minor releases until v1.0.0.

Clepsydra decides whether a request may enter your server based on two signals:

1. **Per-key quota** (per IP, user, tenant or API key) using GCRA, with state in local memory or Redis/Valkey.
2. **Current server capacity** using an adaptive concurrency limit (Gradient2-style) that tracks latency and respects request priority.

Both are combined in one `Gate` that produces one `Decision`, translated consistently to HTTP (429/503, IETF `RateLimit` and `RateLimit-Policy` headers, `Retry-After`) and gRPC (`RESOURCE_EXHAUSTED`/`UNAVAILABLE` with `RetryInfo`).

## How it compares

| | Clepsydra | `x/time/rate` | `ulule/limiter` | `sethvargo/go-limiter` | `redis_rate` | `failsafe-go` |
|---|---|---|---|---|---|---|
| Algorithm | GCRA | Token bucket | Fixed window | Token bucket | GCRA | Token bucket, adaptive |
| Per-key limits | Yes | No, one bucket | Yes | Yes | Yes | No |
| Shared state in Redis | Yes, Cluster | No | Yes | No | Yes | No |
| Behavior when Redis fails | Open, closed or local fallback, circuit breaker | n/a | Returns an error | n/a | Returns an error | n/a |
| Adaptive load shedding | Yes, with priorities | No | No | No | No | Yes |
| HTTP middleware | IETF draft headers, problem+json | No | `X-RateLimit-*` | `X-RateLimit-*` | No | No |
| gRPC interceptors | Yes | No | No | No | No | No |
| Core dependencies | None | None | Several | None | go-redis | None |

Pick `x/time/rate` for one in-process bucket, `redis_rate` if you only need a GCRA call against Redis, and `failsafe-go` for general resilience policies (retries, circuit breakers, timeouts). Clepsydra is for the admission decision at a server's front door. Features of other projects change; check their documentation.

## Install

```sh
go get github.com/gopolis/clepsydra
go get github.com/gopolis/clepsydra/redisstore  # Redis or Valkey store
go get github.com/gopolis/clepsydra/grpcgate    # gRPC interceptors
go get github.com/gopolis/clepsydra/prom        # Prometheus metrics
```

`memstore` and `httpgate` ship with the core module.

Coming from v0.1.0? The module moved from `github.com/faiqunnabil/clepsydra` to `github.com/gopolis/clepsydra` in v0.2.0, with no other API change. Replace the import path in your code and `go.mod`, then run `go mod tidy`.

## Quick start

A `net/http` server with a per-IP limit of 60 requests a minute (bursts of 20) and adaptive load shedding. The full program is [examples/stdlib](examples/stdlib/main.go).

```go
perIP, err := clepsydra.NewLimiter("per-ip", memstore.New(),
	clepsydra.Quota{Rate: clepsydra.PerMinute(60), Burst: 20})
if err != nil {
	return nil, err
}
limit, err := clepsydra.Gradient2(clepsydra.Gradient2Config{})
if err != nil {
	return nil, err
}
shedder, err := clepsydra.NewShedder(limit)
if err != nil {
	return nil, err
}
gate, err := clepsydra.NewGate(clepsydra.WithShedder(shedder))
if err != nil {
	return nil, err
}
clientIP, err := httpgate.ClientIP(httpgate.IPConfig{
	TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
})
if err != nil {
	return nil, err
}

mw := httpgate.Middleware(gate,
	httpgate.WithRules(httpgate.Rule{Limiter: perIP, Key: clientIP}),
	httpgate.WithExempt(func(r *http.Request) bool { return r.URL.Path == "/healthz" }),
)
handler := mw(mux)
```

### Per-user limits after authentication (chi)

Limit per IP before authentication, and per user after it, so an invalid credential never creates a bucket. See [examples/chi](examples/chi/main.go).

```go
r.Use(httpgate.Middleware(gate, httpgate.WithRules(httpgate.Rule{Limiter: perIP, Key: clientIP})))
r.Group(func(r chi.Router) {
	r.Use(authenticate)
	r.Use(httpgate.Middleware(gate, httpgate.WithRules(
		httpgate.Rule{Limiter: perUser, Key: httpgate.ContextValue(userKey{})},
	)))
	r.Get("/orders", listOrders)
})
```

### gRPC

See [examples/grpc](examples/grpc/main.go). Health checks and reflection are always exempt.

```go
rules := grpcgate.WithRules(grpcgate.Rule{Limiter: perCaller, Key: callerIP})
srv := grpc.NewServer(
	grpc.UnaryInterceptor(grpcgate.UnaryServerInterceptor(gate, rules)),
	grpc.StreamInterceptor(grpcgate.StreamServerInterceptor(streams, rules)),
)
```

### Redis with a local fallback

See [examples/redis](examples/redis/main.go). If Redis is unreachable, each of four instances enforces a quarter of the quota from memory.

```go
store, err := redisstore.New(client)
if err != nil {
	return nil, err
}
perKey, err := clepsydra.NewLimiter("per-key", store,
	clepsydra.Quota{Rate: clepsydra.PerMinute(1000), Burst: 100},
	clepsydra.WithFailPolicy(clepsydra.FailLocal(memstore.New(), 0.25)),
	clepsydra.WithStoreTimeout(50*time.Millisecond))
```

## Concepts

- **`Quota`**: a `Rate` (count per period) and a `Burst`. GCRA enforces it with one timestamp per key and no background work.
- **`Limiter`**: one named rule over a `Store`, with a fail policy, a store timeout, a circuit breaker and an optional deny cache.
- **`Store`**: where GCRA state lives. `memstore` is sharded and in-process; `redisstore` runs one atomic Lua script per call using Redis server time.
- **`Shedder`**: an adaptive concurrency limit. `Gradient2` lowers the limit when latency rises; `AIMD` and `Fixed` are simpler alternatives. Sheddable requests are rejected first, critical ones last.
- **`Gate`**: runs the shedder, then every rule in order, refunds earlier rules when a later one denies, and returns one `Decision`.
- **`Hooks`**: callbacks for decisions, store calls, limit changes, shedding and breaker state. The `prom` module turns them into Prometheus metrics.

## Responses

| Situation | HTTP | gRPC |
|---|---|---|
| Quota exceeded | `429`, `Retry-After`, problem type `quota-exceeded` | `RESOURCE_EXHAUSTED`, `QuotaFailure`, `RetryInfo` |
| Server overloaded | `503`, `Retry-After` 1–2s with jitter, problem type `temporary-reduced-capacity` | `UNAVAILABLE`, `RetryInfo`, `grpc-retry-pushback-ms` |
| Store failed, fail-closed | `503`, `Retry-After: 1` | `UNAVAILABLE`, `RetryInfo` |

Allowed and denied HTTP responses carry the [IETF RateLimit headers](https://datatracker.ietf.org/doc/draft-ietf-httpapi-ratelimit-headers/) (draft 12) by default:

```http
HTTP/1.1 429 Too Many Requests
Content-Type: application/problem+json
Ratelimit: "per-user";a=0;w=1
Ratelimit-Policy: "per-ip";q=100;w=100, "per-user";q=1;w=1
Retry-After: 1
```

`WithHeaderFormat` switches to the legacy `X-RateLimit-*` headers or none.

## Security

Keys must come from something the client cannot rotate freely: the connection's address behind correctly configured trusted proxies, or an identity your authentication verified. IPv6 clients are grouped per /64. Metrics, hooks and logs never contain keys. Read [docs/security.md](docs/security.md) before exposing a limiter to the internet.

## Documentation

- [Algorithms](docs/algorithms.md): GCRA, Gradient2, AIMD and how the gate combines them
- [Tuning](docs/tuning.md): choosing quotas, stores, fail policies and shedder parameters
- [Operations](docs/operations.md): metrics, alerts and runbooks
- [Security](docs/security.md): keys, proxies and hostile traffic
- [Benchmarks](docs/benchmarks.md): measured costs and comparisons with other libraries
- [Simulation](docs/simulation.md): load scenarios comparing no protection, static limits and Gradient2
- [API reference](https://pkg.go.dev/github.com/gopolis/clepsydra)

## Requirements

Go 1.26 or newer. Clepsydra supports the two most recent Go releases.

## Why the name

A clepsydra (Greek *klepsydra*, "water thief") is a water clock: a vessel that lets water drip out through a narrow hole at a steady rate. Athenian courts used it around 430 BC to ration speaking time, giving both sides of a case the same amount of water. Orators called their allotted time "my water".

That is rate limiting: a steady emission interval, a quota sized per case, equal shares per party, and a court officer who stops the clock. Pronounced *KLEP-sih-druh*.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Report security issues privately as described in [SECURITY.md](SECURITY.md).

## License

[Apache-2.0](LICENSE)
