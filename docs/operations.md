# Operations

## Metrics

Register the `prom` collector, pass its hooks to every limiter, shedder and gate, and watch shedders and memstores:

```go
metrics := prom.New()
prometheus.MustRegister(metrics)

limiter, _ := clepsydra.NewLimiter("per-key", store, quota, clepsydra.WithLimiterHooks(metrics.Hooks()))
shedder, _ := clepsydra.NewShedder(limit, clepsydra.WithShedderName("api"), clepsydra.WithShedderHooks(metrics.Hooks()))
gate, _ := clepsydra.NewGate(clepsydra.WithShedder(shedder), clepsydra.WithGateHooks(metrics.Hooks()))
metrics.WatchShedder(shedder)
metrics.WatchMemstore(localStore)
```

| Metric | Type | Labels |
|---|---|---|
| `clepsydra_decisions_total` | counter | `rule`, `outcome`, `degraded` |
| `clepsydra_store_duration_seconds` | histogram | `rule`, `result` (`ok`, `error`, `timeout`) |
| `clepsydra_breaker_state` | gauge: 0 closed, 1 half-open, 2 open | `rule` |
| `clepsydra_deny_cache_hits_total` | counter | `rule` |
| `clepsydra_shedder_limit` | gauge | `shedder` |
| `clepsydra_shedder_inflight` | gauge | `shedder` |
| `clepsydra_shedder_rejected_total` | counter | `shedder`, `priority` |
| `clepsydra_shedder_rtt_seconds` | gauge | `shedder`, `kind` (`short`, `min`) |
| `clepsydra_memstore_keys` | gauge | none |
| `clepsydra_memstore_evictions_total` | counter | `reason` (`expired`, `pressure`) |

Labels never contain keys, IP addresses or paths. Shed requests appear in `clepsydra_decisions_total` with an empty `rule` and outcome `overloaded`.

The long-term RTT baseline is internal to `Gradient2` and is not exported; `short` and `min` come from each closed window.

## Suggested alerts

| Alert | Expression | Meaning |
|---|---|---|
| Limiter degraded | `sum(rate(clepsydra_decisions_total{degraded="true"}[5m])) / sum(rate(clepsydra_decisions_total[5m])) > 0.01` | The store is failing and the fail policy decides |
| Breaker open | `max_over_time(clepsydra_breaker_state[1m]) == 2` for 1m | The store has been unreachable for a minute |
| Shedding | `sum(rate(clepsydra_decisions_total{outcome="overloaded"}[5m])) / sum(rate(clepsydra_decisions_total[5m])) > 0.05` | More than 5% of traffic is shed |
| Store slow | `histogram_quantile(0.99, sum by (le, rule) (rate(clepsydra_store_duration_seconds_bucket[5m]))) > 0.025` | Redis p99 approaching the store timeout |
| Key pressure | `rate(clepsydra_memstore_evictions_total{reason="pressure"}[15m]) > 0` | The memstore key cap is too small |

## Reading the shedder graphs

Plot `clepsydra_shedder_limit`, `clepsydra_shedder_inflight` and `clepsydra_shedder_rtt_seconds{kind="short"}` on one panel:

- **Healthy**: in-flight well below the limit; the limit drifts up slowly and plateaus.
- **At capacity**: in-flight touches the limit, sheddable rejections appear, and RTT rises above the plateau until the limit settles. That is the shedder working.
- **Dependency slowdown**: RTT jumps, the limit falls within a few windows, and rejections rise. When RTT recovers, the limit climbs back by `QueueSize` per window.
- **Oscillation**: the limit swings by more than ~30% between windows. Lower `Smoothing`, raise `minSamples`, or lengthen windows.
- **Limit pinned at Max**: either the service is far from capacity (fine) or `Max` is too low to observe saturation. Raise `Max` above the expected capacity.
- **Limit pinned at Min while idle**: windows are closing without samples. Check that handlers report `SignalSuccess`.

## Logging

`WithLimiterLogger(*slog.Logger)` logs at `Warn` every time the store circuit breaker changes state, and when a store error hands the decision to the fail policy, at most once per rule every 10 seconds. Nothing is logged by default.

## Runbook: Redis is down

1. **Symptoms**: `clepsydra_store_duration_seconds{result!="ok"}` rises, the breaker goes to 2, and decisions are `degraded="true"`.
2. **Impact by policy**:
   - `FailOpen`: requests pass unlimited. The shedder still protects the process, so the risk is abuse, not overload.
   - `FailClosed`: rule-protected endpoints answer 503 with `Retry-After: 1`.
   - `FailLocal`: each instance enforces its scaled quota from memory; the effective fleet quota is approximately preserved.
3. **While Redis is down**, the breaker probes once every `OpenFor` (default 2s); no request waits for the store timeout.
4. **Recovery** is automatic: the first successful probe closes the breaker. Keys whose TTL expired during the outage restart with a full bucket.
5. **After recovery**, check for clients that took advantage of `FailOpen` in your access logs. Consider `FailLocal` if that is a recurring risk.

## Runbook: shedding in production

1. Confirm it is real overload: is RTT up, and is in-flight at the limit?
2. Find the cause: a traffic spike (`rate(clepsydra_decisions_total[1m])` up) or a slow dependency (RTT up while traffic is flat).
3. If the limit is lower than you know the service sustains, raise `Min`, or raise `Tolerance` slightly.
4. If critical traffic is rejected, review priorities. Only critical traffic may use the top 10% of the limit.
5. As an emergency fallback, a `Fixed` limit at the known safe concurrency replaces Gradient2 with a one-line change.
