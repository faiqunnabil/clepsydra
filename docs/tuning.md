# Tuning

Start with the defaults, measure, then adjust one setting at a time. The metrics from the `prom` module show the effect of each change.

## Choosing a quota

A quota answers two questions: how much sustained traffic a caller may send (`Rate`), and how large a burst is fine (`Burst`).

- **Rate** is the long-run average you are willing to serve per key. Derive it from capacity, not from what clients currently send. If 10,000 users share a service that handles 2,000 requests per second, a per-user rate of 1 per second already allows five times capacity in the worst case. That is fine, because the shedder covers it.
- **Burst** is how many requests a key may send at once after being idle. Page loads, retries and batch jobs are bursty. A burst of 10 to 30 times the per-second rate is typical for interactive APIs. A burst of 1 makes the limit a strict spacing between requests, which is rarely what you want for HTTP.
- **Window** in the headers is `Burst × T`, the time an empty bucket takes to refill. Clients see it in `RateLimit-Policy`.

Costs let one quota cover operations of different weight: `Cost` returns 5 for a search and 1 for a read. A cost above `Burst` can never succeed and returns `ErrCostExceedsBurst`.

Per-request quotas (`httpgate.Rule.Quota`, `Check.Quota`) implement plans: look up the tenant's plan and return its quota. The key's state is shared across quotas, so upgrading a tenant takes effect on the next request without resetting them.

## Layering rules

Put cheap, broad rules first and narrow, expensive ones last:

1. **Per IP, before authentication**, in memory: stops floods and credential stuffing before they cost anything.
2. **Per verified identity, after authentication**, in Redis: the business quota, shared across instances.
3. **Global (`Static`)**, if a downstream dependency has a hard limit.

When a later rule denies, the Gate refunds earlier ones, so layering never charges a caller for a rejected request.

## Choosing a store

| | memstore | redisstore |
|---|---|---|
| Scope | one process | all instances |
| Latency | ~50 ns | one round trip |
| Failure modes | none | timeouts, outages |
| Use for | per-IP floods, single-instance services, fallback | business quotas across a fleet |

A memstore per instance with a quota divided by the instance count is a reasonable approximation when exactness does not matter and Redis is unwanted.

`memstore.WithMaxKeys` (default 2²⁰) bounds memory. When a shard is full, expired keys go first, then the key closest to expiry. `Evictions()` reports both kinds; frequent pressure evictions mean the cap is too small for the key space.

## Fail policy and timeouts

- `WithStoreTimeout` (default 50ms) bounds each store call. Set it at about three times your Redis p99, so normal tail latency never trips it.
- `FailOpen` (default) admits requests when the store fails: an outage of the limiter does not become an outage of your API.
- `FailClosed` rejects with 503 and is for quotas that protect money or abuse-sensitive operations.
- `FailLocal(memstore.New(), 1/instances)` keeps limiting per instance with a scaled quota. It is the best of both when you know roughly how many instances run.
- `WithBreaker` (5 failures, open 2s) stops calling a dead store, so requests do not each wait for the timeout. A canceled request does not count as a store failure.
- `WithDenyCache(n)` remembers denied keys until their `RetryAfter`, so an abusive client hammering a denied key costs no Redis calls.

## Choosing a concurrency limit

| Situation | Limit |
|---|---|
| Request/response services with stable latency | `Gradient2` (default) |
| Latency is noisy, but timeouts are meaningful | `AIMD` with `Timeout` |
| Long-lived streams, WebSockets | `Fixed`, in its own shedder and Gate |
| You measured capacity and want no adaptation | `Fixed` |

### Gradient2

- **Min / Max** (default 10 and 500) bound the limit. Set `Min` to the concurrency you can always afford, so a latency spike cannot starve the server. Set `Max` a little above the worker count or connection pool size of your slowest dependency.
- **Tolerance** (default 1.5) sets where the limit settles: about `Tolerance × capacity + QueueSize` (see [algorithms](algorithms.md)). Lower it toward 1.0 for latency-sensitive services. Raise it if the limit drops on normal latency jitter.
- **Smoothing** (default 0.2) is how much of each new estimate is applied per window. Lower values react more slowly but oscillate less.
- **QueueSize** (default 4) is the growth per window and the headroom above capacity.
- **LongWindow** (default 600 windows) is the memory of the latency baseline. With 1s windows the baseline follows a 10-minute average, so a deploy that changes latency permanently is adopted within minutes.
- **Initial** (default 20) is the limit before the first window closes. The limit grows by about one per window, so set `Initial` near your expected concurrency to avoid rejections in the first seconds after start.

A slower dependency and an overloaded server both raise RTT. Gradient2 tells them apart by how the RTT responds to its own cuts: queueing behind the limit drains as the limit falls, a slower service does not. When three consecutive reductions leave the RTT where it was, Gradient2 adopts the current RTT as its baseline instead of shrinking further, and restores the earlier baseline once latency falls back (scenario S3 in the [simulation](simulation.md#s3-dependency-3-slower-for-60-seconds)). It takes those three windows to notice, so the limit can briefly dip below your worker count; a `Min` at the worker count removes that dip.

### Windows

`WithWindow(min, max, samples)` (default 1s, 5s, 10) trades reaction time for noise. Services under 50 requests per second should raise `maxDuration`, so each window holds enough samples to mean something.

### Priorities

Mark health checks and control traffic `PriorityCritical`, ordinary traffic `PriorityDefault`, and batch jobs, prefetches and retries `PrioritySheddable`. `WithPriorityShares` moves the thresholds; the defaults reserve the top 25% of the limit from sheddable traffic and the top 10% from default traffic.

## Signals

The classifier decides what the limit learns. With the defaults:

- A 503 or 504 from your handler, and a panic, count as overload (`Dropped`).
- A client that went away counts as nothing (`Ignored`).
- Everything else, including 4xx and 500, records a latency sample.

If your handler returns 500 when a dependency times out, provide a classifier that maps that case to `SignalDropped`. Otherwise the limit only sees fast failures and grows.
