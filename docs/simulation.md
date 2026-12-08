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

Measured on 2026-12-09, after the Gradient2 slowdown change described under S3, on the machine described in [benchmarks](benchmarks.md#machine), with the defaults above (32 workers, capacity 1,477 req/s). Every number below comes from that single run; the raw per-second data is in [sim/results](../sim/results). Latency columns are for accepted requests, so a protection that rejects more can look faster: read them together with goodput and the rejection columns.

### Hypothesis (PRD §16.3)

| Claim for S2 | Result | Verdict |
|---|---|---|
| Gradient2 keeps accepted p99 within 2× its S1 p99 | 65.9 ms against 51.8 ms (1.27×) | Holds |
| Gradient2 keeps goodput at or above 90% of capacity | 91.5% | Holds |
| Without protection, p99 grows beyond 10× | 61.5 s against 51.1 ms (over 1000×) | Holds |

### S1: steady at 70% of capacity

![S1 chart](../sim/results/S1.svg)

| Config | Goodput req/s | Goodput / capacity | p50 | p99 | p99.9 | Rejected critical | Rejected default | Rejected sheddable |
|---|---|---|---|---|---|---|---|---|
| none | 1031 | 69.8% | 20.8 ms | 51.1 ms | 68.6 ms | 0.0% | 0.0% | 0.0% |
| static | 987 | 66.8% | 20.8 ms | 51.6 ms | 68.9 ms | 5.1% | 5.0% | 4.9% |
| static-2x | 1037 | 70.2% | 20.9 ms | 51.7 ms | 69.9 ms | 0.0% | 0.0% | 0.0% |
| gradient2 | 994 | 67.3% | 20.8 ms | 51.8 ms | 69.4 ms | 3.2% | 3.4% | 3.3% |
| gradient2-priority | 986 | 66.8% | 20.8 ms | 51.4 ms | 68.6 ms | 0.0% | 1.6% | 12.9% |

Every protection keeps p99 near 52 ms. Gradient2 starts at its default `Initial` limit of 20, below the 32 workers, and rejects about 3.3% of requests during the first 15 seconds while the limit climbs by roughly one per one-second window. It then keeps climbing, slowly, until it is twice the peak in-flight count, where the application-limited check stops it (about 80 here). Under steady load that is harmless; set `Initial` near your known concurrency to avoid the warm-up rejections. With priorities, the warm-up rejections fall almost entirely on sheddable traffic (12.9%), and none on critical.

### S2: ramp to 200% of capacity

![S2 chart](../sim/results/S2.svg)

| Config | Goodput req/s | Goodput / capacity | p50 | p99 | p99.9 | Rejected critical | Rejected default | Rejected sheddable |
|---|---|---|---|---|---|---|---|---|
| none | 319 | 21.6% | 18798.3 ms | 61474.7 ms | 62287.7 ms | 0.0% | 0.0% | 0.0% |
| static | 1168 | 79.1% | 20.7 ms | 51.6 ms | 70.6 ms | 44.7% | 45.3% | 45.0% |
| static-2x | 1366 | 92.5% | 34.9 ms | 66.3 ms | 84.2 ms | 35.3% | 35.9% | 35.8% |
| gradient2 | 1352 | 91.5% | 34.1 ms | 65.9 ms | 83.3 ms | 36.5% | 36.2% | 36.3% |
| gradient2-priority | 1337 | 90.5% | 34.0 ms | 66.3 ms | 85.1 ms | 0.0% | 20.4% | 82.1% |

The unprotected server queues without bound: once arrivals exceed capacity, latency grows for the rest of the run and goodput collapses to 22%. A static limit at the worker count keeps latency lowest but wastes capacity: with no queue at all, a worker sits idle between one request finishing and the next arrival, so goodput tops out at 79%. Twice that limit and Gradient2 both keep a short queue, reach 91–92% of capacity, and keep p99 at 66 ms. Gradient2 found that operating point on its own; `static-2x` happens to be close to it for this server, and the right static value changes with the server. With priorities, critical traffic is never rejected and sheddable traffic absorbs 82% of its share in rejections.

### S3: dependency 3× slower for 60 seconds

![S3 chart](../sim/results/S3.svg)

| Config | Goodput req/s | Goodput / capacity | p50 | p99 | p99.9 | Rejected critical | Rejected default | Rejected sheddable | Recovery |
|---|---|---|---|---|---|---|---|---|---|
| none | 206 | 13.9% | 14917.4 ms | 31553.1 ms | 31888.7 ms | 0.0% | 0.0% | 0.0% | not recovered |
| static | 757 | 51.2% | 23.9 ms | 118.9 ms | 172.6 ms | 26.5% | 26.9% | 26.6% | 0s |
| static-2x | 815 | 55.2% | 24.5 ms | 171.3 ms | 226.1 ms | 20.6% | 20.8% | 21.0% | 0s |
| gradient2 | 797 | 54.0% | 24.5 ms | 157.1 ms | 209.6 ms | 22.2% | 22.7% | 22.5% | 0s |
| gradient2-priority | 794 | 53.8% | 24.5 ms | 156.2 ms | 207.3 ms | 0.0% | 16.4% | 45.3% | 0s |

A 3× slower dependency cuts capacity to a third, about 490 req/s, so the server is overloaded at 70% of its normal load and every protection has to shed. The right limit is still the worker count: below it, workers sit idle while requests are rejected.

Gradient2 sees the average RTT triple against its long-term baseline and starts shrinking. Above the worker count the RTT falls in step with the limit, because the queue drains. Once the limit drops below the workers, about 33 here, further cuts leave the RTT where it is: the higher latency is the slower dependency, not queueing. Gradient2 detects that over three consecutive reductions, takes the current RTT as its baseline, and grows back to a short queue above the workers, about 60, the same operating point it finds in S2. When the dependency recovers, latency falls far below the slowdown baseline and Gradient2 returns to the baseline it had before.

| Goodput during the slowdown (30–90 s) | req/s |
|---|---|
| static | 418 |
| static-2x | 483 |
| gradient2 | 483 |
| gradient2 before this change (v0.2.1) | 235 |

Gradient2 now matches the best static limit during the slowdown and needs no recovery time; v0.2.1 cut the limit to about 14 and took 11 seconds to recover. The cost is latency: with a short queue on top of a 3× slower service, the per-second p99 during the slowdown averages 186 ms, against 152 ms for `static`, which keeps no queue, and 207 ms for `static-2x`. `static` and `static-2x` do well here only because their limits happen to suit this server.

The unprotected server never recovers within the run: the backlog built during the slowdown keeps latency in the tens of seconds.

### S4: 5× spike for 10 seconds

![S4 chart](../sim/results/S4.svg)

| Config | Goodput req/s | Goodput / capacity | p50 | p99 | p99.9 | Rejected critical | Rejected default | Rejected sheddable | Recovery |
|---|---|---|---|---|---|---|---|---|---|
| none | 348 | 23.6% | 13829.5 ms | 25681.5 ms | 25884.5 ms | 0.0% | 0.0% | 0.0% | not recovered |
| static | 1011 | 68.4% | 20.8 ms | 51.7 ms | 71.1 ms | 32.8% | 32.1% | 32.5% | 0s |
| static-2x | 1090 | 73.8% | 22.7 ms | 58.2 ms | 75.1 ms | 26.5% | 27.5% | 27.5% | 0s |
| gradient2 | 1060 | 71.8% | 22.4 ms | 54.8 ms | 73.0 ms | 29.3% | 29.1% | 28.9% | 0s |
| gradient2-priority | 1046 | 70.8% | 22.4 ms | 54.7 ms | 73.6 ms | 0.1% | 28.0% | 44.7% | 0s |

During the spike every protection rejects the excess and keeps p99 within 52–58 ms; all of them are back to normal goodput in the first second after the spike. The unprotected server builds a backlog that lasts beyond the end of the run. Gradient2 had already climbed above the worker count before the spike, so it admitted more than `static`.

### S5: one client sends half of the traffic

![S5 chart](../sim/results/S5.svg)

| Config | Goodput req/s | Goodput / capacity | p50 | p99 | p99.9 | Rejected critical | Rejected default | Rejected sheddable | Normal clients good | Abuser admitted |
|---|---|---|---|---|---|---|---|---|---|---|
| none | 535 | 36.2% | 503.7 ms | 982.6 ms | 1008.0 ms | 0.0% | 0.0% | 0.0% | 36.2% | 100.0% |
| static | 772 | 52.3% | 20.7 ms | 51.6 ms | 67.8 ms | 47.3% | 47.7% | 48.2% | 99.6% | 4.9% |
| static-2x | 771 | 52.2% | 20.8 ms | 51.3 ms | 69.0 ms | 47.4% | 47.9% | 47.8% | 100.0% | 4.9% |
| gradient2 | 771 | 52.2% | 20.8 ms | 50.9 ms | 69.1 ms | 47.8% | 48.0% | 48.0% | 98.9% | 5.0% |
| gradient2-priority | 757 | 51.2% | 20.7 ms | 51.3 ms | 68.8 ms | 47.9% | 47.8% | 50.6% | 97.9% | 5.0% |

The per-client rule (about 36 req/s per client, five times a normal client's share) admits 4.9% of the abusive client's requests and lets the other 100 clients get 98–100% of their requests through within the SLO. Without protection, the abusive client takes half the server, the median latency of every client rises to 0.5 s, and only 36% of normal requests finish within the SLO. The per-priority rejection columns are dominated by the abusive client's rejections, which are spread over all priorities.
