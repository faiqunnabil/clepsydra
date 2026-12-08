// SPDX-License-Identifier: Apache-2.0

package clepsydra

import (
	"math"
	"testing"
	"time"
)

func TestScaleQuota(t *testing.T) {
	tests := []struct {
		name  string
		q     Quota
		scale float64
		want  Quota
	}{
		{"half", Quota{Rate: PerSecond(10), Burst: 3}, 0.5, Quota{Rate: Rate{Count: 10, Period: 2 * time.Second}, Burst: 2}},
		{"identity", Quota{Rate: PerMinute(60), Burst: 20}, 1, Quota{Rate: PerMinute(60), Burst: 20}},
		{"period clamps", Quota{Rate: PerHour(1), Burst: 1}, 1e-300, Quota{Rate: Rate{Count: 1, Period: math.MaxInt64}, Burst: 1}},
		{
			"burst overflow falls back to one",
			Quota{Rate: Every(time.Microsecond), Burst: math.MaxInt64 / int64(time.Microsecond)},
			0.5,
			Quota{Rate: Rate{Count: 1, Period: 2 * time.Microsecond}, Burst: 1},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := scaleQuota(tt.q, tt.scale)
			if got != tt.want {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
			if err := got.Validate(); err != nil {
				t.Fatalf("scaled quota invalid: %v", err)
			}
		})
	}
}
