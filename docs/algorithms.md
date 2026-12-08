# Algorithms

Clepsydra makes two independent decisions for each request. A per-key **rate limit** asks whether this caller has quota left. A process-wide **concurrency limit** asks whether this server has capacity left. This page explains how each one works and why it was chosen.

## Rate limiting: GCRA

### The model

A `Quota` is a rate and a burst: `Quota{Rate: PerMinute(60), Burst: 20}` means one unit per second on average, with up to 20 units at once. Clepsydra stores one number per key, the *theoretical arrival time* (TAT). TAT is the moment the key's bucket would be full again if no more requests came.

With emission interval `T = Period / Count` and tolerance `τ = T × Burst`, a request costing `n` units at time `now` is decided as follows:

```
tat     = max(stored TAT, now)
newTAT  = tat + n × T
allowed = newTAT − now ≤ τ
```

- If the request is allowed, the key stores `newTAT`.
- If it is denied, nothing changes. `RetryAfter = newTAT − τ − now` is the earliest moment the same request would pass.
- `Remaining = floor((τ − (newTAT − now)) / T)`.
- `ResetAfter = newTAT − now` is when the bucket is full again.

A Redis key expires exactly at `ResetAfter`, so idle keys cost nothing.

`Peek` is a cost-0 take. `Refund` moves TAT back by `n × T`, but never before `now`, so a refund cannot create more than a full bucket.

### Why GCRA rather than a token bucket

GCRA admits exactly the same requests as a token bucket with the same rate and burst; Clepsydra's differential test checks this against an exact `big.Rat` token bucket over 10⁵ random sequences. The differences are operational:

| | GCRA | Token bucket |
|---|---|---|
| State per key | one `int64` | tokens plus last refill time |
| Update | one comparison, one addition | refill computation, then decrement |
| Redis script | reads and writes one value | two fields, or a hash |
| Exactness | integer nanoseconds (memory) or microseconds (Redis) | floating point refill in most implementations |

Sliding-window counters were rejected because they approximate, and need more state for less precision. Fixed windows allow twice the quota across a window boundary.

### Precision and limits

- memstore keeps nanoseconds on the process's monotonic clock, so wall clock jumps do not affect it.
- redisstore uses microseconds from the Redis `TIME` command, so instances never disagree because of clock skew. Lua numbers are doubles, so every value must stay below 2⁵³: quotas whose burst window exceeds 2⁵¹ µs (about 71 years) are rejected. The emission interval is truncated to whole microseconds, so a quota of 1,000,000 per second runs at exactly that rate, but one of 600,000 per second runs at 1,000,000 per second.
- `Quota.Validate` rejects intervals below one microsecond and windows that overflow `int64` nanoseconds.

## Load shedding: adaptive concurrency limits

### The model

A server has a capacity `C`: the number of requests it can process at once before they start queueing. Below `C`, latency is flat. Above `C`, requests wait for a worker, so latency grows linearly with the number in flight. That is Little's law with a fixed service rate.

A `Shedder` keeps an in-flight count and a limit `L`. A request is admitted when `inflight < floor(L × share)`:

| Priority | Share |
|---|---|
| `PriorityCritical` | 1.0 |
| `PriorityDefault` | 0.9 |
| `PrioritySheddable` | 0.75 |

So sheddable traffic is rejected first, and critical traffic always has headroom. A request is always admitted when nothing is in flight, so a limit that collapsed to 1 can still recover.

Finished requests report a signal:

- `Success` records a round-trip time.
- `Dropped` means the request failed because of overload: a timeout, a 503 from downstream, or a panic.
- `Ignored` records nothing. Use it for client cancellations, for requests rejected later by a rate limit, and for streams.

Samples are aggregated into windows. A window closes when it is at least `minDuration` old and has `minSamples` successes, or at least `maxDuration` old with any sample at all. Defaults are 1s, 5s and 10. The `Limit` algorithm then computes the next limit from the window. `Limit.Update` is never called concurrently.

### Gradient2 (default)

Gradient2 follows Netflix's concurrency-limits design. It compares the window's average RTT (`short`) with a long-term baseline (`long`):

```
long      = average of the first 10 windows, then an EMA over LongWindow windows
gradient  = clamp(Tolerance × long / short, 0.5, 1.0)
candidate = L × gradient + QueueSize
L'        = round(L × (1 − Smoothing) + candidate × Smoothing), clamped to [Min, Max]
```

- When latency matches the baseline, the gradient is 1 and the limit grows by up to `QueueSize` per window.
- When latency rises beyond `Tolerance × long`, the gradient drops below 1 and the limit shrinks. One window can shrink it by at most half, before smoothing.
- If the baseline is more than twice the current latency (for example after a slow start), it decays by 5% per window, so a stale baseline cannot pin the limit high.
- A window that used less than half the limit leaves the limit unchanged, so idle periods do not inflate it.

**A slower service is not overload.** Below the capacity `C`, nothing queues behind the limit and the RTT does not depend on `L`; above it, `short ≈ base × L / C`, so cutting `L` lowers the RTT in proportion. Gradient2 uses that difference. It keeps the last three consecutive reductions of the limit in windows that used at least half of it, and when they lowered the limit by at least 10% but the RTT by less than half as much, the higher RTT is not queueing (a slower dependency, a slower disk): shrinking further would only idle workers. It then sets `long = short`, so the gradient is 1 again and the limit settles at `Tolerance × C + QueueSize` around the new latency, and remembers the old baseline. When a later window's RTT is more than `Tolerance` times below the baseline, the slowdown has ended and the old baseline returns.

**Where it settles.** Above capacity, `short ≈ long × L / C`. The limit stops moving when `L = L × Tolerance × C / L + QueueSize`, that is:

```
L* = Tolerance × C + QueueSize
```

With the default `Tolerance = 1.5`, Gradient2 deliberately runs about 50% above true capacity plus `QueueSize`. That trades some queueing latency for throughput: a short queue keeps workers busy. Set `Tolerance` closer to 1 to keep latency near the unloaded baseline at the cost of some throughput. `TestGradient2Convergence` simulates `C = 30` workers with `Tolerance = 1` and checks that the limit settles within 25% of 30. The test also triples service time and checks that the limit stays near 30 rather than collapsing, then that it settles near 30 again after recovery. `TestGradient2RidesOutSlowerService` checks the same on the `short ≈ base × max(1, L / C)` model against a run without a slowdown.

### AIMD

`AIMD` is the classic TCP-style controller:

- A window with drops, or with an average RTT above `Timeout`, multiplies the limit by `Backoff` (default 0.9).
- A window that used at least 90% of the limit without drops adds 1.

It reacts only to explicit failure signals, so it is a good choice when latency is noisy but timeouts are meaningful.

### Fixed

`Fixed(n)` never changes. Use it for long-lived streams, whose duration says nothing about capacity. It is also a tuned static baseline, and the fallback if an adaptive limit misbehaves.

## Composition: Gate

`Gate.Admit` runs the shedder first: it is a local atomic operation, while rules may call Redis, so an overloaded process stops work before adding load to a shared store. The rules then run in order:

- If a later rule denies, units taken by earlier rules are refunded (`WithRefundOnDeny`, on by default), so a rejected request costs the caller nothing.
- Decisions made by the fail policy without reaching the store are not refunded.
- The shedder slot is released on any denial.

For an admitted request the Gate returns the strictest rule, the one with the lowest `Remaining / Limit`. That is the rule protocol headers report.
