# Load simulation

The [`sim`](../sim) module drives a simulated server with open-loop traffic and compares five protections across five scenarios. Its purpose is to test the claims of the adaptive shedder against measurements, and to publish the result either way.

## Model

**Server.** A `net/http` handler with `C` workers standing in for CPU. A request waits for a free worker, as goroutines pile up in a real server, then holds it for a lognormal service time (median 20 ms, σ 0.4, mean 21.7 ms). With 32 workers the capacity is about 1,475 requests per second.

**Load.** Open-loop Poisson arrivals at a rate set by the scenario, as a fraction of capacity. Latency is measured from each request's **scheduled** send time, not from when the generator got to it, so a generator that falls behind cannot hide queueing (coordinated omission). Requests are 10% critical, 60% default and 30% sheddable. Normal traffic comes from 100 clients.

**Protections.**

| Config | Description |
|---|---|
| `none` | No protection |
| `static` | `Fixed(C)`: a concurrency limit tuned to the worker count |
| `static-2x` | `Fixed(2C)`: the same limit set twice too high |
| `gradient2` | `Gradient2` with default parameters, every request at default priority |
| `gradient2-priority` | `Gradient2` with default parameters and the request's priority |

In S5 every config except `none` adds a per-client rate limit of five times a normal client's share.

**Metrics.** Goodput is 200 responses within the 200 ms SLO, per second. Percentiles are over accepted (200) requests only, computed exactly from every sample. Recovery is the time from the end of a disturbance until the first second whose goodput is within 90% of the pre-disturbance average and whose p99 is at most twice the pre-disturbance p99.

## Deviations from the PRD

- **In-process instead of two machines.** The generator calls the handler, middleware included, directly with `httptest` instead of over a network, on one machine. The "CPU" is simulated by workers and sleeps, so the generator's real CPU use does not compete with it, but scheduler and timer noise from one process does. The results show control behavior, not network-level latency.
- **Exact percentiles instead of an HDR histogram.** A run holds at most a few hundred thousand samples, so the simulator sorts them all. That is exact, needs no dependency, and has no bucketing error.

## Reproduce

```sh
make sim SCENARIO=S2          # one scenario, all configs
make sim                      # all scenarios, about 40 minutes
cd sim && go run . -help      # workers, service time, scale and output flags
```

Each run writes `sim/results/<scenario>.csv` (per-second offered, accepted, good and rejected counts, p50 and p99, shedder limit and in-flight) `sim/results/<scenario>.md` (the tables below) and `sim/results/<scenario>.svg` (the charts). `-replot` redraws the charts from the CSV files without rerunning.

## Results

Measured on 2026-12-08 on the machine described in [benchmarks](benchmarks.md#machine), with the defaults above (32 workers, capacity 1,477 req/s). Every number below comes from that single run; the raw per-second data is in [sim/results](../sim/results). Latency columns are for accepted requests, so a protection that rejects more can look faster: read them together with goodput and the rejection columns.

### Hypothesis (PRD §16.3)

| Claim for S2 | Result | Verdict |
|---|---|---|
| Gradient2 keeps accepted p99 within 2× its S1 p99 | 66.3 ms against 52.3 ms (1.27×) | Holds |
| Gradient2 keeps goodput at or above 90% of capacity | 91.3% | Holds |
| Without protection, p99 grows beyond 10× | 62.7 s against 59.8 ms (over 1000×) | Holds |

### S1: steady at 70% of capacity

![S1 chart](../sim/results/S1.svg)

| Config | Goodput req/s | Goodput / capacity | p50 | p99 | p99.9 | Rejected critical | Rejected default | Rejected sheddable |
|---|---|---|---|---|---|---|---|---|
| none | 1029 | 69.7% | 21.2 ms | 59.8 ms | 113.7 ms | 0.0% | 0.0% | 0.0% |
| static | 984 | 66.7% | 20.9 ms | 52.2 ms | 71.5 ms | 5.4% | 5.0% | 5.2% |
| static-2x | 1041 | 70.5% | 21.0 ms | 52.6 ms | 69.9 ms | 0.0% | 0.0% | 0.0% |
| gradient2 | 1000 | 67.7% | 20.9 ms | 52.3 ms | 70.0 ms | 3.4% | 3.6% | 3.7% |
| gradient2-priority | 974 | 66.0% | 20.9 ms | 52.5 ms | 68.7 ms | 0.0% | 1.6% | 12.7% |

Every protection keeps p99 near 52 ms. Gradient2 starts at its default `Initial` limit of 20, below the 32 workers, and rejects about 3.5% of requests during the first 15 seconds while the limit climbs by roughly one per one-second window. It then keeps climbing, slowly, until it is twice the peak in-flight count, where the application-limited check stops it (about 80 here). Under steady load that is harmless; set `Initial` near your known concurrency to avoid the warm-up rejections. With priorities, the warm-up rejections fall almost entirely on sheddable traffic (12.7%), and none on critical.

### S2: ramp to 200% of capacity

![S2 chart](../sim/results/S2.svg)

| Config | Goodput req/s | Goodput / capacity | p50 | p99 | p99.9 | Rejected critical | Rejected default | Rejected sheddable |
|---|---|---|---|---|---|---|---|---|
| none | 311 | 21.1% | 19132.4 ms | 62741.8 ms | 63569.8 ms | 0.0% | 0.0% | 0.0% |
| static | 1160 | 78.6% | 20.9 ms | 52.2 ms | 71.5 ms | 45.7% | 45.3% | 45.3% |
| static-2x | 1364 | 92.3% | 35.0 ms | 67.4 ms | 86.0 ms | 35.8% | 35.6% | 35.8% |
| gradient2 | 1349 | 91.3% | 34.1 ms | 66.3 ms | 84.6 ms | 37.1% | 36.6% | 37.1% |
| gradient2-priority | 1335 | 90.4% | 34.1 ms | 66.8 ms | 84.9 ms | 0.0% | 20.7% | 82.2% |

The unprotected server queues without bound: once arrivals exceed capacity, latency grows for the rest of the run and goodput collapses to 21%. A static limit at the worker count keeps latency lowest but wastes capacity: with no queue at all, a worker sits idle between one request finishing and the next arrival, so goodput tops out at 79%. Twice that limit and Gradient2 both keep a short queue, reach 91–92% of capacity, and keep p99 at 66–67 ms. Gradient2 found that operating point on its own; `static-2x` happens to be close to it for this server, and the right static value changes with the server. With priorities, critical traffic is never rejected and sheddable traffic absorbs 82% of its share in rejections.

### S3: dependency 3× slower for 60 seconds

![S3 chart](../sim/results/S3.svg)

| Config | Goodput req/s | Goodput / capacity | p50 | p99 | p99.9 | Rejected critical | Rejected default | Rejected sheddable | Recovery |
|---|---|---|---|---|---|---|---|---|---|
| none | 210 | 14.2% | 14348.0 ms | 31071.8 ms | 31394.6 ms | 0.0% | 0.0% | 0.0% | not recovered |
| static | 755 | 51.1% | 24.1 ms | 119.2 ms | 173.9 ms | 27.2% | 26.6% | 26.7% | 0s |
| static-2x | 813 | 55.1% | 24.7 ms | 170.9 ms | 224.9 ms | 20.7% | 21.0% | 20.8% | 0s |
| gradient2 | 668 | 45.2% | 22.7 ms | 112.2 ms | 162.5 ms | 35.1% | 35.4% | 35.6% | 11s |
| gradient2-priority | 670 | 45.3% | 22.8 ms | 112.3 ms | 161.8 ms | 3.4% | 32.1% | 52.3% | 11s |

**Gradient2 does worse than a static limit here, and this is the result to read most carefully.** A 3× slower dependency lowers capacity to a third without any queueing in the server. Gradient2 sees the average RTT triple against a long-term baseline that adapts over 600 windows, so it reads the slowdown as congestion and cuts the limit to about 15, below the 32 workers. Workers then sit idle while requests are rejected: goodput during the slowdown is about 200 req/s against about 420 for `static`. After the dependency recovers, the limit climbs back by about one per window and goodput needs 11 seconds to return.

The unprotected server never recovers within the run: the backlog built during the slowdown keeps latency in the tens of seconds. `static` and `static-2x` recover immediately because their limits never moved.

What this means in practice: Gradient2 protects latency when the server itself is saturated (S2, S4), but it also sheds when a dependency slows down and the server is not saturated, which costs goodput. A `Min` limit at the expected worker count bounds the damage; a shorter `LongWindow` lets the baseline follow a lasting slowdown sooner. Distinguishing "slower" from "overloaded", for example by correlating RTT with in-flight count, is a candidate for a later release.

### S4: 5× spike for 10 seconds

![S4 chart](../sim/results/S4.svg)

| Config | Goodput req/s | Goodput / capacity | p50 | p99 | p99.9 | Rejected critical | Rejected default | Rejected sheddable | Recovery |
|---|---|---|---|---|---|---|---|---|---|
| none | 348 | 23.6% | 13731.3 ms | 25288.0 ms | 25490.4 ms | 0.0% | 0.0% | 0.0% | not recovered |
| static | 996 | 67.5% | 21.9 ms | 54.5 ms | 74.6 ms | 33.5% | 32.9% | 33.0% | 0s |
| static-2x | 1073 | 72.7% | 23.3 ms | 60.3 ms | 79.1 ms | 28.3% | 28.0% | 28.0% | 0s |
| gradient2 | 1051 | 71.1% | 23.0 ms | 56.7 ms | 77.6 ms | 29.9% | 29.8% | 29.7% | 0s |
| gradient2-priority | 1039 | 70.3% | 22.5 ms | 55.2 ms | 74.3 ms | 0.1% | 27.8% | 45.2% | 0s |

During the spike every protection rejects the excess and keeps p99 within 55–60 ms; all of them are back to normal goodput in the first second after the spike. The unprotected server builds a backlog that lasts beyond the end of the run. Gradient2 had already climbed above the worker count before the spike, so it admitted more than `static` and lost no goodput to the shrinking that S3 shows.

### S5: one client sends half of the traffic

![S5 chart](../sim/results/S5.svg)

| Config | Goodput req/s | Goodput / capacity | p50 | p99 | p99.9 | Rejected critical | Rejected default | Rejected sheddable | Normal clients good | Abuser admitted |
|---|---|---|---|---|---|---|---|---|---|---|
| none | 270 | 18.3% | 665.9 ms | 1562.1 ms | 1586.3 ms | 0.0% | 0.0% | 0.0% | 18.3% | 100.0% |
| static | 773 | 52.3% | 20.9 ms | 51.6 ms | 68.9 ms | 47.7% | 48.3% | 47.6% | 99.6% | 4.9% |
| static-2x | 780 | 52.8% | 20.9 ms | 51.6 ms | 68.7 ms | 48.0% | 47.3% | 47.9% | 100.0% | 4.9% |
| gradient2 | 759 | 51.4% | 20.7 ms | 51.4 ms | 70.3 ms | 49.0% | 48.3% | 48.5% | 98.7% | 4.9% |
| gradient2-priority | 762 | 51.6% | 20.7 ms | 52.0 ms | 71.0 ms | 47.7% | 47.6% | 50.5% | 97.9% | 5.0% |

The per-client rule (about 36 req/s per client, five times a normal client's share) admits 4.9% of the abusive client's requests and lets the other 100 clients get 98–100% of their requests through within the SLO. Without protection, the abusive client takes half the server, the median latency of every client rises to 0.7 s, and only 18% of normal requests finish within the SLO. The per-priority rejection columns are dominated by the abusive client's rejections, which are spread over all priorities.
