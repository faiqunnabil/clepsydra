// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/faiqunnabil/clepsydra"
)

func TestPercentile(t *testing.T) {
	sorted := []time.Duration{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	for _, c := range []struct {
		p    float64
		want time.Duration
	}{{0.5, 5}, {0.9, 9}, {0.99, 10}, {1, 10}, {0.01, 1}} {
		if got := percentile(sorted, c.p); got != c.want {
			t.Errorf("percentile(%v) = %v, want %v", c.p, got, c.want)
		}
	}
	if got := percentile(nil, 0.5); got != 0 {
		t.Errorf("percentile(nil) = %v, want 0", got)
	}
}

func TestPriorityMix(t *testing.T) {
	for u, want := range map[float64]clepsydra.Priority{
		0.05: clepsydra.PriorityCritical, 0.5: clepsydra.PriorityDefault, 0.9: clepsydra.PrioritySheddable,
	} {
		if got := priorityOf(u); got != want {
			t.Errorf("priorityOf(%v) = %v, want %v", u, got, want)
		}
	}
}

func TestRecovery(t *testing.T) {
	sc := scenario{disturbStart: 10 * time.Second, disturbEnd: 12 * time.Second}
	secs := make([]second, 20)
	for i := range secs {
		secs[i] = second{good: 100, p99: 30 * time.Millisecond}
	}
	secs[12] = second{good: 20, p99: time.Second}
	secs[13] = second{good: 95, p99: 90 * time.Millisecond}
	got, ok := recovery(secs, sc)
	if !ok || got != 2*time.Second {
		t.Fatalf("recovery = %v, %v; want 2s, true", got, ok)
	}
	for i := 12; i < 20; i++ {
		secs[i].good = 10
	}
	if _, ok := recovery(secs, sc); ok {
		t.Fatal("recovered without goodput")
	}
}

// TestOverloadIsShed runs a short overload and checks the property the
// simulator exists to show: unprotected latency grows, shedding keeps it low.
func TestOverloadIsShed(t *testing.T) {
	if testing.Short() {
		t.Skip("runs for several seconds")
	}
	sc := scenario{
		id: "test", duration: 3 * time.Second,
		profile: func(time.Duration) (float64, float64) { return 2, 1 },
	}
	p99 := map[string]time.Duration{}
	rejected := map[string]int{}
	for _, name := range []string{"none", "static"} {
		srv := newServer(8, 5*time.Millisecond, 0.2)
		h, shedder, err := protect(name, srv, 0)
		if err != nil {
			t.Fatal(err)
		}
		samples, _ := run(sc, srv, h, shedder, 1)
		if len(samples) == 0 {
			t.Fatal("no samples")
		}
		row := summarize(name, sc, 1, samples, perSecond(samples, 3))
		p99[name] = row.p99
		for _, s := range samples {
			if s.status != http.StatusOK {
				rejected[name]++
			}
		}
	}
	if rejected["none"] != 0 {
		t.Errorf("unprotected server rejected %d requests", rejected["none"])
	}
	if rejected["static"] == 0 {
		t.Error("static limit rejected nothing at 200% load")
	}
	if p99["static"]*3 > p99["none"] {
		t.Errorf("p99 static %v not well below unprotected %v", p99["static"], p99["none"])
	}
}

func TestRunMainWritesResults(t *testing.T) {
	if testing.Short() {
		t.Skip("runs for several seconds")
	}
	dir := t.TempDir()
	var out bytes.Buffer
	err := runMain([]string{
		"-scenario", "s5", "-config", "none,gradient2-priority", "-scale", "0.03",
		"-workers", "4", "-median", "2ms", "-out", dir,
	}, &out)
	if err != nil {
		t.Fatal(err)
	}
	csv, err := os.ReadFile(filepath.Join(dir, "S5.csv"))
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(string(csv), "\n"); lines != 1+2*60 {
		t.Errorf("CSV has %d lines, want header plus 60 seconds for each of 2 configs", lines)
	}
	for _, want := range []string{"### S5", "| none |", "| gradient2-priority |", "Abuser admitted"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("summary lacks %q:\n%s", want, out.String())
		}
	}
	svg, err := os.ReadFile(filepath.Join(dir, "S5.svg"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(svg), "<polyline"); n < 4 {
		t.Errorf("chart has %d lines, want goodput and p99 for each of 2 configs", n)
	}
	if err := os.Remove(filepath.Join(dir, "S5.svg")); err != nil {
		t.Fatal(err)
	}
	if err := runMain([]string{"-scenario", "S5", "-replot", "-workers", "4", "-median", "2ms", "-out", dir}, &out); err != nil {
		t.Fatal(err)
	}
	replotted, err := os.ReadFile(filepath.Join(dir, "S5.svg"))
	if err != nil {
		t.Fatal(err)
	}
	// The CSV rounds latencies to 0.1 ms, so compare structure, not bytes.
	if got, want := strings.Count(string(replotted), "<polyline"), strings.Count(string(svg), "<polyline"); got != want {
		t.Errorf("chart redrawn from CSV has %d lines, want %d", got, want)
	}
}

func TestRunMainRejectsBadFlags(t *testing.T) {
	for _, args := range [][]string{
		{"-scenario", "S9"},
		{"-workers", "0"},
		{"-config", "bogus", "-scenario", "S1", "-scale", "0.001"},
	} {
		if err := runMain(append(args, "-out", t.TempDir()), &bytes.Buffer{}); err == nil {
			t.Errorf("runMain(%v) succeeded", args)
		}
	}
}
