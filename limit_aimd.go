// SPDX-License-Identifier: Apache-2.0

package clepsydra

import (
	"errors"
	"time"
)

// AIMDConfig configures AIMD. Zero fields take their defaults.
type AIMDConfig struct {
	// Initial, Min and Max bound the limit. Defaults 20, 10 and 500.
	Initial, Min, Max int
	// Backoff multiplies the limit after an overloaded window. Default 0.9.
	Backoff float64
	// Timeout treats a window whose average RTT exceeds it as overloaded.
	// Default 0, which ignores latency.
	Timeout time.Duration
}

type aimd struct{ cfg AIMDConfig }

// AIMD returns an additive-increase, multiplicative-decrease Limit. A
// window with drops, or slower than Timeout on average, multiplies the
// limit by Backoff; a window that used at least 90% of the limit without
// drops raises it by one.
func AIMD(cfg AIMDConfig) (Limit, error) {
	cfg.Initial = orDefault(cfg.Initial, 20)
	cfg.Min = orDefault(cfg.Min, 10)
	cfg.Max = orDefault(cfg.Max, 500)
	if cfg.Backoff == 0 {
		cfg.Backoff = 0.9
	}
	switch {
	case cfg.Min < 1 || cfg.Max < cfg.Min || cfg.Initial < cfg.Min || cfg.Initial > cfg.Max:
		return nil, errors.New("clepsydra: AIMD needs 1 <= Min <= Initial <= Max")
	case !(cfg.Backoff > 0 && cfg.Backoff < 1):
		return nil, errors.New("clepsydra: AIMD backoff must be in (0, 1)")
	case cfg.Timeout < 0:
		return nil, errors.New("clepsydra: AIMD timeout must not be negative")
	}
	return &aimd{cfg: cfg}, nil
}

func (a *aimd) InitialLimit() int { return a.cfg.Initial }

func (a *aimd) Update(w Window) int {
	limit := min(max(w.Limit, a.cfg.Min), a.cfg.Max)
	switch {
	case w.Dropped > 0 || a.cfg.Timeout > 0 && w.Samples > 0 && w.AvgRTT > a.cfg.Timeout:
		return max(a.cfg.Min, int(float64(limit)*a.cfg.Backoff))
	case float64(w.MaxInFlight) >= float64(limit)*0.9:
		return min(a.cfg.Max, limit+1)
	default:
		return limit
	}
}

func orDefault(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}
