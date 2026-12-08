// SPDX-License-Identifier: Apache-2.0

//go:build clepsydradebug

package clepsydra

import "sync/atomic"

// tokenDebug detects a Token finished twice. It allocates, so it is only
// built with the clepsydradebug tag.
type tokenDebug struct{ done *atomic.Bool }

func newTokenDebug() tokenDebug { return tokenDebug{done: new(atomic.Bool)} }

func (d tokenDebug) markDone() {
	if d.done != nil && d.done.Swap(true) {
		panic("clepsydra: Token.Done called more than once")
	}
}
