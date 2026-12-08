// SPDX-License-Identifier: Apache-2.0

//go:build !clepsydradebug

package clepsydra

type tokenDebug struct{}

func newTokenDebug() tokenDebug { return tokenDebug{} }

func (tokenDebug) markDone() {}
