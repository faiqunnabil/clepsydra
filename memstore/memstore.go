// SPDX-License-Identifier: Apache-2.0

// Package memstore is an in-memory clepsydra.Store for a single process.
//
// State is sharded by key and timed with the monotonic clock, so wall
// clock jumps do not affect decisions and tests can use testing/synctest.
// Expired entries are equivalent to missing ones and are cleaned up on
// writes; no background goroutine is started.
package memstore

import (
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"math/bits"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gopolis/clepsydra"
	"github.com/gopolis/clepsydra/internal/gcra"
)

const (
	defaultMaxKeys = 1 << 20
	defaultShards  = 256
	evictionSample = 8
	// Batched because starting a map iteration is costly; two entries per write keep up with one-off keys.
	cleanupEvery  = 16
	cleanupSample = 2 * cleanupEvery
)

// Store is an in-memory clepsydra.Store. The zero value is not usable;
// create one with New.
type Store struct {
	base     time.Time
	seed     maphash.Seed
	shards   []shard
	mask     uint64
	perShard int

	expired  atomic.Uint64
	pressure atomic.Uint64
}

// entry is held by pointer so updates never assign to the map: assigning
// to an existing string key replaces the stored key with the caller's,
// which may alias a reused buffer.
type entry struct{ tat int64 }

type shard struct {
	mu      sync.Mutex
	entries map[string]*entry
	writes  uint32
	_       [44]byte
}

type config struct {
	maxKeys int
	shards  int
}

// Option configures a Store.
type Option func(*config)

// WithMaxKeys caps the number of keys held. When a shard is full, expired
// entries are dropped first; otherwise the entry closest to expiry is
// evicted, which grants that key extra quota. Default 1<<20; 0 means
// unlimited, which is not recommended for keys derived from requests.
func WithMaxKeys(n int) Option { return func(c *config) { c.maxKeys = n } }

// WithShards sets the number of shards, rounded up to a power of two.
// Default 256.
func WithShards(n int) Option { return func(c *config) { c.shards = n } }

// New returns an empty Store.
func New(opts ...Option) *Store {
	cfg := config{maxKeys: defaultMaxKeys, shards: defaultShards}
	for _, opt := range opts {
		opt(&cfg)
	}
	n := 1
	if cfg.shards > 1 {
		n = 1 << bits.Len(uint(cfg.shards-1))
	}
	s := &Store{
		base:   time.Now(),
		seed:   maphash.MakeSeed(),
		shards: make([]shard, n),
		mask:   uint64(n - 1),
	}
	if cfg.maxKeys > 0 {
		s.perShard = max(1, (cfg.maxKeys+n-1)/n)
	}
	for i := range s.shards {
		s.shards[i].entries = make(map[string]*entry)
	}
	return s
}

// NonBlocking marks the store as never waiting on I/O, so a Limiter does
// not wrap its calls in a timeout context.
func (s *Store) NonBlocking() {}

// Take implements clepsydra.Store.
func (s *Store) Take(ctx context.Context, key string, q clepsydra.Quota, cost int64) (clepsydra.Result, error) {
	if err := s.check(ctx, q, cost); err != nil {
		return clepsydra.Result{}, err
	}
	interval := int64(q.EmissionInterval())
	tau := interval * q.Burst
	sh := s.shard(key)
	now := s.now()

	sh.mu.Lock()
	defer sh.mu.Unlock()
	e, exists := sh.entries[key]
	tat := now
	if exists {
		tat = e.tat
	}
	newTAT, r, ok := gcra.Take(tat, now, interval, tau, cost)
	if !ok {
		return clepsydra.Result{}, fmt.Errorf("%w: memstore: TAT overflow", clepsydra.ErrCostExceedsBurst)
	}
	if r.Allowed && cost > 0 {
		if exists {
			e.tat = newTAT
		} else {
			s.insert(sh, key, newTAT, now)
		}
		s.cleanup(sh, key, now)
	}
	return clepsydra.Result{
		Allowed:    r.Allowed,
		Remaining:  r.Remaining,
		RetryAfter: time.Duration(r.RetryAfter),
		ResetAfter: time.Duration(r.ResetAfter),
	}, nil
}

// Refund implements clepsydra.Refunder.
func (s *Store) Refund(ctx context.Context, key string, q clepsydra.Quota, cost int64) error {
	if err := s.check(ctx, q, cost); err != nil {
		return err
	}
	sh := s.shard(key)
	now := s.now()
	sh.mu.Lock()
	defer sh.mu.Unlock()
	e, ok := sh.entries[key]
	if !ok {
		return nil
	}
	if e.tat = gcra.Refund(e.tat, now, int64(q.EmissionInterval()), cost); e.tat <= now {
		delete(sh.entries, key)
	}
	return nil
}

// Reset implements clepsydra.Resetter.
func (s *Store) Reset(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("clepsydra: memstore: %w", err)
	}
	sh := s.shard(key)
	sh.mu.Lock()
	delete(sh.entries, key)
	sh.mu.Unlock()
	return nil
}

// Len returns the number of keys held, including expired entries not yet
// cleaned up.
func (s *Store) Len() int {
	n := 0
	for i := range s.shards {
		sh := &s.shards[i]
		sh.mu.Lock()
		n += len(sh.entries)
		sh.mu.Unlock()
	}
	return n
}

// Evictions returns how many entries were removed because they had
// expired and how many were evicted under key pressure before expiring.
func (s *Store) Evictions() (expired, pressure uint64) {
	return s.expired.Load(), s.pressure.Load()
}

func (s *Store) check(ctx context.Context, q clepsydra.Quota, cost int64) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("clepsydra: memstore: %w", err)
	}
	if err := q.Validate(); err != nil {
		return err
	}
	if cost < 0 {
		return errors.New("clepsydra: memstore: negative cost")
	}
	return nil
}

func (s *Store) now() int64 { return int64(time.Since(s.base)) }

func (s *Store) shard(key string) *shard {
	return &s.shards[maphash.String(s.seed, key)&s.mask]
}

func (s *Store) insert(sh *shard, key string, tat, now int64) {
	if s.perShard > 0 && len(sh.entries) >= s.perShard {
		s.evict(sh, now)
	}
	sh.entries[strings.Clone(key)] = &entry{tat: tat}
}

// evict drops expired entries from a random sample, or the entry closest
// to expiry when none has expired.
func (s *Store) evict(sh *shard, now int64) {
	var victim string
	var soonest int64
	seen, removed, found := 0, false, false
	for k, e := range sh.entries {
		if e.tat <= now {
			delete(sh.entries, k)
			s.expired.Add(1)
			removed = true
		} else if !found || e.tat < soonest {
			victim, soonest, found = k, e.tat, true
		}
		if seen++; seen == evictionSample {
			break
		}
	}
	if !removed && found {
		delete(sh.entries, victim)
		s.pressure.Add(1)
	}
}

// cleanup periodically inspects random entries and drops expired ones,
// bounding memory without a background goroutine.
func (s *Store) cleanup(sh *shard, keep string, now int64) {
	if sh.writes++; sh.writes%cleanupEvery != 0 {
		return
	}
	seen := 0
	for k, e := range sh.entries {
		if e.tat <= now && k != keep {
			delete(sh.entries, k)
			s.expired.Add(1)
		}
		if seen++; seen == cleanupSample {
			return
		}
	}
}
