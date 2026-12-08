// SPDX-License-Identifier: Apache-2.0

//go:build clepsydradebug

package clepsydra_test

import (
	"testing"

	"github.com/faiqunnabil/clepsydra"
)

const debugBuild = true

func TestTokenDoubleDonePanics(t *testing.T) {
	s := mustShedder(t, clepsydra.Fixed(10))
	tok, ok := s.Acquire(clepsydra.PriorityDefault)
	if !ok {
		t.Fatal("acquire failed")
	}
	tok.Done(clepsydra.SignalSuccess)
	defer func() {
		if recover() == nil {
			t.Fatal("second Done did not panic")
		}
	}()
	tok.Done(clepsydra.SignalSuccess)
}
