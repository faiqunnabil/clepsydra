// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/faiqunnabil/clepsydra"
)

// slo is the latency under which a successful request counts as goodput.
const slo = 200 * time.Millisecond

// percentile returns the p-th percentile (0 < p ≤ 1) of sorted durations
// by the nearest-rank method, or 0 for no samples.
func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	i := int(float64(len(sorted))*p+0.999999) - 1
	return sorted[max(0, min(i, len(sorted)-1))]
}

func good(s sample) bool { return s.status == http.StatusOK && s.latency <= slo }

// second aggregates the samples scheduled within one scenario second.
type second struct {
	offered, ok, good, rejected int
	p50, p99                    time.Duration
}

func perSecond(samples []sample, seconds int) []second {
	lat := make([][]time.Duration, seconds)
	out := make([]second, seconds)
	for _, s := range samples {
		i := min(int(s.at/time.Second), seconds-1)
		out[i].offered++
		if s.status != http.StatusOK {
			out[i].rejected++
			continue
		}
		out[i].ok++
		lat[i] = append(lat[i], s.latency)
		if good(s) {
			out[i].good++
		}
	}
	for i := range out {
		slices.Sort(lat[i])
		out[i].p50, out[i].p99 = percentile(lat[i], 0.5), percentile(lat[i], 0.99)
	}
	return out
}

// summary is one row of a scenario's result table.
type summary struct {
	config                 string
	goodput                float64
	p50, p99, p999         time.Duration
	rejected               map[clepsydra.Priority]float64
	recovery               time.Duration
	recovered              bool
	normalGoodput, abuser  float64
	hasRecovery, hasAbuser bool
}

func summarize(config string, sc scenario, scale float64, samples []sample, secs []second) summary {
	sum := summary{config: config, rejected: map[clepsydra.Priority]float64{}}
	var accepted []time.Duration
	offered := map[clepsydra.Priority]int{}
	rejected := map[clepsydra.Priority]int{}
	var goodCount, normal, normalGood, abuse, abuseOK int
	for _, s := range samples {
		offered[s.priority]++
		if s.status == http.StatusOK {
			accepted = append(accepted, s.latency)
		} else {
			rejected[s.priority]++
		}
		if good(s) {
			goodCount++
		}
		if s.abuser {
			abuse++
			if s.status == http.StatusOK {
				abuseOK++
			}
		} else {
			normal++
			if good(s) {
				normalGood++
			}
		}
	}
	slices.Sort(accepted)
	sum.goodput = float64(goodCount) / (sc.duration.Seconds() * scale)
	sum.p50, sum.p99, sum.p999 = percentile(accepted, 0.5), percentile(accepted, 0.99), percentile(accepted, 0.999)
	for p, n := range offered {
		sum.rejected[p] = float64(rejected[p]) / float64(n)
	}
	if sc.abuse {
		sum.hasAbuser = true
		sum.normalGoodput = ratio(normalGood, normal)
		sum.abuser = ratio(abuseOK, abuse)
	}
	if sc.disturbEnd > 0 {
		sum.hasRecovery = true
		sum.recovery, sum.recovered = recovery(secs, sc)
	}
	return sum
}

func ratio(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return float64(a) / float64(b)
}

// recovery is the time from the end of the disturbance until the first
// second whose goodput is within 90% of the pre-disturbance average and
// whose p99 is at most twice the pre-disturbance p99.
func recovery(secs []second, sc scenario) (time.Duration, bool) {
	start, end := int(sc.disturbStart/time.Second), int(sc.disturbEnd/time.Second)
	// The first 5 seconds are warm-up and excluded from the baseline.
	var baseGood float64
	var baseP99 time.Duration
	n := 0
	for _, s := range secs[min(5, start):start] {
		baseGood += float64(s.good)
		baseP99 = max(baseP99, s.p99)
		n++
	}
	if n == 0 {
		return 0, false
	}
	baseGood /= float64(n)
	for i := end; i < len(secs); i++ {
		if float64(secs[i].good) >= 0.9*baseGood && secs[i].p99 <= 2*baseP99 {
			return time.Duration(i-end) * time.Second, true
		}
	}
	return 0, false
}

func writeCSV(w io.Writer, config string, secs []second, ticks []tick, header bool) error {
	cw := csv.NewWriter(w)
	if header {
		if err := cw.Write([]string{"config", "second", "offered", "ok", "good", "rejected", "p50_ms", "p99_ms", "limit", "inflight"}); err != nil {
			return err
		}
	}
	for i, s := range secs {
		var t tick
		if i < len(ticks) {
			t = ticks[i]
		}
		if err := cw.Write([]string{
			config, strconv.Itoa(i), strconv.Itoa(s.offered), strconv.Itoa(s.ok), strconv.Itoa(s.good), strconv.Itoa(s.rejected),
			ms(s.p50), ms(s.p99), strconv.Itoa(t.limit), strconv.Itoa(t.inflight),
		}); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

func ms(d time.Duration) string {
	return strconv.FormatFloat(float64(d)/float64(time.Millisecond), 'f', 1, 64)
}

func pct(f float64) string { return strconv.FormatFloat(100*f, 'f', 1, 64) + "%" }

func writeTable(w io.Writer, sc scenario, capacity float64, rows []summary) error {
	var err error
	p := func(format string, a ...any) {
		if err == nil {
			_, err = fmt.Fprintf(w, format, a...)
		}
	}
	p("### %s: %s\n\nCapacity: %.0f req/s. Goodput counts 200 responses under %v.\n\n", sc.id, sc.desc, capacity, slo)
	p("| Config | Goodput req/s | Goodput / capacity | p50 | p99 | p99.9 | Rejected critical | Rejected default | Rejected sheddable |")
	if rows[0].hasRecovery {
		p(" Recovery |")
	}
	if rows[0].hasAbuser {
		p(" Normal clients good | Abuser admitted |")
	}
	p("\n|---|---|---|---|---|---|---|---|---|")
	if rows[0].hasRecovery {
		p("---|")
	}
	if rows[0].hasAbuser {
		p("---|---|")
	}
	p("\n")
	for _, r := range rows {
		p("| %s | %.0f | %s | %s ms | %s ms | %s ms | %s | %s | %s |", r.config, r.goodput, pct(r.goodput/capacity),
			ms(r.p50), ms(r.p99), ms(r.p999),
			pct(r.rejected[clepsydra.PriorityCritical]), pct(r.rejected[clepsydra.PriorityDefault]), pct(r.rejected[clepsydra.PrioritySheddable]))
		if r.hasRecovery {
			if r.recovered {
				p(" %v |", r.recovery)
			} else {
				p(" not recovered |")
			}
		}
		if r.hasAbuser {
			p(" %s | %s |", pct(r.normalGoodput), pct(r.abuser))
		}
		p("\n")
	}
	p("\n")
	return err
}
