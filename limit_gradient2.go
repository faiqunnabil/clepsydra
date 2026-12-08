// SPDX-License-Identifier: Apache-2.0

package clepsydra

import (
	"errors"
	"math"
)

// warmupWindows are averaged plainly before the long-term RTT switches to
// an exponential moving average.
const warmupWindows = 10

// probeWindows is how many consecutive limit reductions are compared to
// tell queueing behind the limit from a slower service.
const probeWindows = 3

// Gradient2Config configures Gradient2. Zero fields take their defaults.
type Gradient2Config struct {
	// Initial, Min and Max bound the limit. Defaults 20, 10 and 500.
	Initial, Min, Max int
	// Tolerance is how much the short-term RTT may exceed the long-term
	// RTT before the limit shrinks. Default 1.5.
	Tolerance float64
	// Smoothing weighs each new estimate against the current limit.
	// Default 0.2.
	Smoothing float64
	// LongWindow is the number of windows in the long-term RTT average.
	// Default 600.
	LongWindow int
	// QueueSize is the headroom added on top of the estimate so the limit
	// can grow. Default 4.
	QueueSize int
}

type gradient2 struct {
	cfg     Gradient2Config
	alpha   float64
	long    float64
	windows int

	// shrinking holds the latest windows bound by the limit while it kept
	// falling, oldest first.
	shrinking [probeWindows + 1]rttPoint
	n         int
	// saved is the long-term RTT from before a slowdown replaced it, or 0.
	saved float64
}

type rttPoint struct {
	limit int
	rtt   float64
}

// Gradient2 returns a Limit in the style of Netflix's Gradient2. It
// compares each window's average RTT with a long-term baseline: when
// latency rises beyond Tolerance the limit shrinks towards
// limit × long/short, otherwise it grows by up to QueueSize, smoothed by
// Smoothing and clamped to [Min, Max].
//
// Queueing behind the limit makes the RTT fall as the limit falls. When
// several reductions leave the RTT where it was, the service itself got
// slower, for example a dependency, and shrinking further would only leave
// workers idle: Gradient2 then takes the current RTT as its baseline, and
// returns to the earlier one once latency falls well below it.
func Gradient2(cfg Gradient2Config) (Limit, error) {
	cfg.Initial = orDefault(cfg.Initial, 20)
	cfg.Min = orDefault(cfg.Min, 10)
	cfg.Max = orDefault(cfg.Max, 500)
	cfg.LongWindow = orDefault(cfg.LongWindow, 600)
	cfg.QueueSize = orDefault(cfg.QueueSize, 4)
	if cfg.Tolerance == 0 {
		cfg.Tolerance = 1.5
	}
	if cfg.Smoothing == 0 {
		cfg.Smoothing = 0.2
	}
	switch {
	case cfg.Min < 1 || cfg.Max < cfg.Min || cfg.Initial < cfg.Min || cfg.Initial > cfg.Max:
		return nil, errors.New("clepsydra: Gradient2 needs 1 <= Min <= Initial <= Max")
	case cfg.Tolerance < 1:
		return nil, errors.New("clepsydra: Gradient2 tolerance must be at least 1")
	case !(cfg.Smoothing > 0 && cfg.Smoothing <= 1):
		return nil, errors.New("clepsydra: Gradient2 smoothing must be in (0, 1]")
	case cfg.LongWindow < 1 || cfg.QueueSize < 0:
		return nil, errors.New("clepsydra: Gradient2 needs LongWindow >= 1 and QueueSize >= 0")
	}
	return &gradient2{cfg: cfg, alpha: 2 / float64(cfg.LongWindow+1)}, nil
}

func (g *gradient2) InitialLimit() int { return g.cfg.Initial }

func (g *gradient2) Update(w Window) int {
	limit := min(max(w.Limit, g.cfg.Min), g.cfg.Max)
	if w.Samples == 0 || w.AvgRTT <= 0 {
		g.n = 0
		if w.Dropped > 0 {
			return max(g.cfg.Min, int(float64(limit)*0.9))
		}
		return limit
	}

	short := float64(w.AvgRTT)
	g.windows++
	if g.windows <= warmupWindows {
		g.long += (short - g.long) / float64(g.windows)
	} else {
		g.long += (short - g.long) * g.alpha
	}
	if g.long/short > 2 {
		g.long *= 0.95
	}
	if g.saved > 0 && short*g.cfg.Tolerance < g.long {
		g.long, g.saved = min(g.long, g.saved), 0
	}
	if w.MaxInFlight < limit/2 {
		g.n = 0
		return limit
	}
	if g.slowerNotQueued(limit, short) {
		if g.saved == 0 {
			g.saved = g.long
		}
		g.long, g.n = short, 0
	}

	gradient := min(max(g.cfg.Tolerance*g.long/short, 0.5), 1.0)
	candidate := float64(limit)*gradient + float64(g.cfg.QueueSize)
	next := float64(limit)*(1-g.cfg.Smoothing) + candidate*g.cfg.Smoothing
	return min(max(int(math.Round(next)), g.cfg.Min), g.cfg.Max)
}

// slowerNotQueued records a window bound by the limit and reports whether
// the last probeWindows reductions, together at least 10%, lowered the RTT
// by less than half as much as the limit.
func (g *gradient2) slowerNotQueued(limit int, rtt float64) bool {
	if g.n > 0 && limit >= g.shrinking[g.n-1].limit {
		g.n = 0
	}
	if g.n == len(g.shrinking) {
		copy(g.shrinking[:], g.shrinking[1:])
		g.n--
	}
	g.shrinking[g.n] = rttPoint{limit: limit, rtt: rtt}
	g.n++
	if g.n < len(g.shrinking) {
		return false
	}
	old := g.shrinking[0]
	drop := 1 - float64(limit)/float64(old.limit)
	return drop >= 0.1 && 1-rtt/old.rtt < drop/2
}
