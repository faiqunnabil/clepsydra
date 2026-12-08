// SPDX-License-Identifier: Apache-2.0

package clepsydra_test

import (
	"testing"

	"github.com/faiqunnabil/clepsydra"
)

func TestOutcomeString(t *testing.T) {
	tests := []struct {
		o    clepsydra.Outcome
		want string
	}{
		{clepsydra.OutcomeAllowed, "allowed"},
		{clepsydra.OutcomeRateLimited, "rate_limited"},
		{clepsydra.OutcomeOverloaded, "overloaded"},
		{clepsydra.OutcomeStoreUnavailable, "store_unavailable"},
		{clepsydra.Outcome(200), "Outcome(200)"},
	}
	for _, tt := range tests {
		if got := tt.o.String(); got != tt.want {
			t.Errorf("Outcome(%d).String() = %q, want %q", uint8(tt.o), got, tt.want)
		}
	}
}

func TestDecisionOK(t *testing.T) {
	tests := []struct {
		o    clepsydra.Outcome
		want bool
	}{
		{clepsydra.OutcomeAllowed, true},
		{clepsydra.OutcomeRateLimited, false},
		{clepsydra.OutcomeOverloaded, false},
		{clepsydra.OutcomeStoreUnavailable, false},
	}
	for _, tt := range tests {
		if got := (clepsydra.Decision{Outcome: tt.o}).OK(); got != tt.want {
			t.Errorf("Decision{Outcome: %v}.OK() = %v, want %v", tt.o, got, tt.want)
		}
	}
}
