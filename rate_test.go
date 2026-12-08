// SPDX-License-Identifier: Apache-2.0

package clepsydra_test

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/faiqunnabil/clepsydra"
)

func TestRateConstructors(t *testing.T) {
	tests := []struct {
		name string
		got  clepsydra.Rate
		want clepsydra.Rate
	}{
		{"PerSecond", clepsydra.PerSecond(10), clepsydra.Rate{Count: 10, Period: time.Second}},
		{"PerMinute", clepsydra.PerMinute(100), clepsydra.Rate{Count: 100, Period: time.Minute}},
		{"PerHour", clepsydra.PerHour(1000), clepsydra.Rate{Count: 1000, Period: time.Hour}},
		{"Every", clepsydra.Every(250 * time.Millisecond), clepsydra.Rate{Count: 1, Period: 250 * time.Millisecond}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Fatalf("got %+v, want %+v", tt.got, tt.want)
			}
		})
	}
}

func TestQuotaEmissionInterval(t *testing.T) {
	tests := []struct {
		name string
		q    clepsydra.Quota
		want time.Duration
	}{
		{"per second", clepsydra.Quota{Rate: clepsydra.PerSecond(10), Burst: 1}, 100 * time.Millisecond},
		{"per minute", clepsydra.Quota{Rate: clepsydra.PerMinute(100), Burst: 20}, 600 * time.Millisecond},
		{"every", clepsydra.Quota{Rate: clepsydra.Every(3 * time.Second), Burst: 1}, 3 * time.Second},
		{"truncates", clepsydra.Quota{Rate: clepsydra.PerSecond(3), Burst: 1}, 333333333 * time.Nanosecond},
		{"zero count", clepsydra.Quota{Rate: clepsydra.Rate{Period: time.Second}, Burst: 1}, 0},
		{"negative count", clepsydra.Quota{Rate: clepsydra.Rate{Count: -1, Period: time.Second}, Burst: 1}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.q.EmissionInterval(); got != tt.want {
				t.Fatalf("EmissionInterval() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestQuotaValidate(t *testing.T) {
	tests := []struct {
		name    string
		q       clepsydra.Quota
		wantErr bool
	}{
		{"valid", clepsydra.Quota{Rate: clepsydra.PerMinute(100), Burst: 20}, false},
		{"burst of one", clepsydra.Quota{Rate: clepsydra.PerSecond(1), Burst: 1}, false},
		{"interval exactly 1µs", clepsydra.Quota{Rate: clepsydra.PerSecond(1_000_000), Burst: 1}, false},
		{"max burst without overflow", clepsydra.Quota{Rate: clepsydra.Every(time.Microsecond), Burst: math.MaxInt64 / int64(time.Microsecond)}, false},
		{"zero count", clepsydra.Quota{Rate: clepsydra.Rate{Period: time.Second}, Burst: 1}, true},
		{"negative count", clepsydra.Quota{Rate: clepsydra.Rate{Count: -5, Period: time.Second}, Burst: 1}, true},
		{"zero period", clepsydra.Quota{Rate: clepsydra.Rate{Count: 1}, Burst: 1}, true},
		{"negative period", clepsydra.Quota{Rate: clepsydra.Rate{Count: 1, Period: -time.Second}, Burst: 1}, true},
		{"zero burst", clepsydra.Quota{Rate: clepsydra.PerSecond(1)}, true},
		{"negative burst", clepsydra.Quota{Rate: clepsydra.PerSecond(1), Burst: -1}, true},
		{"interval below 1µs", clepsydra.Quota{Rate: clepsydra.PerSecond(1_000_001), Burst: 1}, true},
		{"interval truncates to zero", clepsydra.Quota{Rate: clepsydra.Rate{Count: 2, Period: time.Nanosecond}, Burst: 1}, true},
		{"burst window overflows", clepsydra.Quota{Rate: clepsydra.Every(time.Microsecond), Burst: math.MaxInt64/int64(time.Microsecond) + 1}, true},
		{"max values overflow", clepsydra.Quota{Rate: clepsydra.Every(time.Hour), Burst: math.MaxInt64}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.q.Validate()
			if !tt.wantErr {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, clepsydra.ErrInvalidQuota) {
				t.Fatalf("Validate() = %v, want error wrapping ErrInvalidQuota", err)
			}
		})
	}
}
