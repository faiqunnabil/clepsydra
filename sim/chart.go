// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
)

var palette = []string{"#6b7280", "#2563eb", "#d97706", "#059669", "#dc2626", "#7c3aed"}

// series is one config's per-second data in a scenario.
type series struct {
	config string
	secs   []second
	ticks  []tick
}

const (
	chartWidth  = 760
	panelHeight = 200
	marginLeft  = 64
	marginRight = 16
	panelGap    = 48
)

// writeChart draws goodput and accepted p99 over time, one line per config,
// as a self-contained SVG.
func writeChart(w io.Writer, sc scenario, capacity float64, all []series) error {
	var b strings.Builder
	height := 64 + 3*panelHeight + 2*panelGap + 60
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" font-family="sans-serif" font-size="12">`+"\n", chartWidth, height)
	fmt.Fprintf(&b, `<rect width="100%%" height="100%%" fill="#ffffff"/>`+"\n")
	fmt.Fprintf(&b, `<text x="%d" y="24" font-size="15" font-weight="bold">%s: %s</text>`+"\n", marginLeft, sc.id, escape(sc.desc))

	seconds := 0
	for _, s := range all {
		seconds = max(seconds, len(s.secs))
	}
	maxGood := capacity * 1.1
	maxP99, minP99 := 1.0, math.Inf(1)
	maxLimit := 1.0
	for _, s := range all {
		for i, sec := range s.secs {
			maxGood = max(maxGood, float64(sec.good))
			maxP99 = max(maxP99, ms64(sec.p99))
			if sec.p99 > 0 {
				minP99 = min(minP99, ms64(sec.p99))
			}
			if i < len(s.ticks) {
				maxLimit = max(maxLimit, float64(s.ticks[i].limit))
			}
		}
	}

	top := 64
	panel(&b, top, "Goodput (req/s, 200 under SLO)", seconds, 0, maxGood, false, all, func(s series, i int) (float64, bool) {
		return float64(s.secs[i].good), true
	})
	fmt.Fprintf(&b, `<line x1="%d" x2="%d" y1="%.1f" y2="%.1f" stroke="#111827" stroke-dasharray="4 4"/>`+"\n",
		marginLeft, chartWidth-marginRight, yLinear(top, capacity, 0, maxGood), yLinear(top, capacity, 0, maxGood))
	fmt.Fprintf(&b, `<text x="%d" y="%.1f" text-anchor="end" fill="#111827">capacity</text>`+"\n",
		chartWidth-marginRight-4, yLinear(top, capacity, 0, maxGood)-4)

	top += panelHeight + panelGap
	loP99 := 1.0
	if !math.IsInf(minP99, 1) {
		loP99 = math.Pow(10, math.Floor(math.Log10(minP99)))
	}
	panel(&b, top, "Accepted p99 (ms, log scale)", seconds, loP99, max(maxP99, loP99*10), true, all, func(s series, i int) (float64, bool) {
		v := ms64(s.secs[i].p99)
		return v, v > 0
	})

	top += panelHeight + panelGap
	panel(&b, top, "Shedder limit (concurrent requests)", seconds, 0, maxLimit*1.1, false, all, func(s series, i int) (float64, bool) {
		if i >= len(s.ticks) || s.ticks[i].limit == 0 {
			return 0, false
		}
		return float64(s.ticks[i].limit), true
	})

	legendY := top + panelHeight + 40
	for i, s := range all {
		x := marginLeft + i*130
		fmt.Fprintf(&b, `<line x1="%d" x2="%d" y1="%d" y2="%d" stroke="%s" stroke-width="3"/>`+"\n", x, x+20, legendY, legendY, palette[i%len(palette)])
		fmt.Fprintf(&b, `<text x="%d" y="%d">%s</text>`+"\n", x+26, legendY+4, escape(s.config))
	}
	b.WriteString("</svg>\n")
	_, err := io.WriteString(w, b.String())
	return err
}

func panel(b *strings.Builder, top int, title string, seconds int, lo, hi float64, logScale bool, all []series, value func(series, int) (float64, bool)) {
	left, right := float64(marginLeft), float64(chartWidth-marginRight)
	bottom := float64(top + panelHeight)
	fmt.Fprintf(b, `<text x="%d" y="%d" font-weight="bold">%s</text>`+"\n", marginLeft, top-8, escape(title))
	fmt.Fprintf(b, `<rect x="%.0f" y="%d" width="%.0f" height="%d" fill="none" stroke="#d1d5db"/>`+"\n", left, top, right-left, panelHeight)
	y := func(v float64) float64 {
		if logScale {
			return yLog(top, v, lo, hi)
		}
		return yLinear(top, v, lo, hi)
	}
	for _, t := range ticks(lo, hi, logScale) {
		fmt.Fprintf(b, `<line x1="%.0f" x2="%.0f" y1="%.1f" y2="%.1f" stroke="#f3f4f6"/>`+"\n", left, right, y(t), y(t))
		fmt.Fprintf(b, `<text x="%.0f" y="%.1f" text-anchor="end" fill="#4b5563">%s</text>`+"\n", left-6, y(t)+4, strconv.FormatFloat(t, 'f', -1, 64))
	}
	for s := 0; s <= seconds; s += xStep(seconds) {
		x := left + (right-left)*float64(s)/float64(max(seconds, 1))
		fmt.Fprintf(b, `<text x="%.1f" y="%.0f" text-anchor="middle" fill="#4b5563">%ds</text>`+"\n", x, bottom+16, s)
	}
	for k, s := range all {
		var pts []string
		for i := range s.secs {
			v, ok := value(s, i)
			if !ok {
				continue
			}
			x := left + (right-left)*(float64(i)+0.5)/float64(max(seconds, 1))
			pts = append(pts, fmt.Sprintf("%.1f,%.1f", x, y(v)))
		}
		if len(pts) > 1 {
			fmt.Fprintf(b, `<polyline fill="none" stroke="%s" stroke-width="1.6" points="%s"/>`+"\n", palette[k%len(palette)], strings.Join(pts, " "))
		}
	}
}

func yLinear(top int, v, lo, hi float64) float64 {
	return float64(top+panelHeight) - float64(panelHeight)*(min(max(v, lo), hi)-lo)/(hi-lo)
}

func yLog(top int, v, lo, hi float64) float64 {
	v = min(max(v, lo), hi)
	return float64(top+panelHeight) - float64(panelHeight)*math.Log10(v/lo)/math.Log10(hi/lo)
}

// ticks returns round axis values: powers of ten on a log axis, or about
// five steps of 1, 2 or 5 × 10ⁿ on a linear one.
func ticks(lo, hi float64, logScale bool) []float64 {
	var out []float64
	if logScale {
		for t := math.Pow(10, math.Ceil(math.Log10(lo))); t <= hi; t *= 10 {
			out = append(out, t)
		}
		return out
	}
	raw := (hi - lo) / 5
	mag := math.Pow(10, math.Floor(math.Log10(raw)))
	step := mag
	for _, m := range []float64{2, 5, 10} {
		if raw/mag > m/1.5 {
			step = m * mag
		}
	}
	for t := math.Ceil(lo/step) * step; t <= hi; t += step {
		out = append(out, t)
	}
	return out
}

func xStep(seconds int) int {
	for _, s := range []int{10, 15, 30, 60} {
		if seconds/s <= 10 {
			return s
		}
	}
	return 120
}

func ms64(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func escape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// readCSV parses a CSV written by writeCSV back into series, so charts can
// be redrawn without rerunning the simulation.
func readCSV(r io.Reader) ([]series, error) {
	rows, err := csv.NewReader(r).ReadAll()
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 || len(rows[0]) != 10 {
		return nil, fmt.Errorf("unexpected CSV header %v", rows[:min(1, len(rows))])
	}
	var out []series
	for _, row := range rows[1:] {
		n := make([]float64, 9)
		for i, f := range row[1:] {
			if n[i], err = strconv.ParseFloat(f, 64); err != nil {
				return nil, fmt.Errorf("row %v: %w", row, err)
			}
		}
		if len(out) == 0 || out[len(out)-1].config != row[0] {
			out = append(out, series{config: row[0]})
		}
		s := &out[len(out)-1]
		s.secs = append(s.secs, second{
			offered: int(n[1]), ok: int(n[2]), good: int(n[3]), rejected: int(n[4]),
			p50: time.Duration(n[5] * float64(time.Millisecond)), p99: time.Duration(n[6] * float64(time.Millisecond)),
		})
		s.ticks = append(s.ticks, tick{limit: int(n[7]), inflight: int(n[8])})
	}
	return out, nil
}
