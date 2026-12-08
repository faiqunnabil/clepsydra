// SPDX-License-Identifier: Apache-2.0

package clepsydra

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestDenyCacheKeepsLatestDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newDenyCache(10)
		c.add("k", time.Second)
		c.add("k", 100*time.Millisecond)
		c.add("ignored", 0)
		if wait := c.lookup("k"); wait != time.Second {
			t.Fatalf("lookup = %v, want 1s", wait)
		}
		if wait := c.lookup("ignored"); wait != 0 {
			t.Fatalf("zero retry cached for %v", wait)
		}
	})
}

func TestDenyCacheEvictsSoonestWhenFull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newDenyCache(2)
		c.add("short", time.Second)
		c.add("long", time.Hour)
		c.add("new", time.Minute)
		if c.lookup("short") != 0 || c.lookup("long") == 0 || c.lookup("new") == 0 {
			t.Fatalf("entries after eviction: %v", c.entries)
		}
	})
}
