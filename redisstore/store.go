// SPDX-License-Identifier: Apache-2.0

// Package redisstore is a clepsydra.Store backed by Redis or Valkey.
//
// Each decision runs one Lua script on one key, so it is atomic on a
// standalone server, behind Sentinel and in Redis Cluster. Time comes
// from the server's TIME command in microseconds, so application
// instances never disagree because of clock skew. Keys expire exactly when
// their bucket is full again. The emission interval is truncated to whole
// microseconds; quotas whose interval is only a few microseconds run
// noticeably faster than configured.
//
// Supported servers are Redis 6.2 or newer and Valkey 7.2 or newer.
package redisstore

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/faiqunnabil/clepsydra"
)

//go:embed gcra.lua
var gcraSource string

// maxTauMicros keeps every value the script computes below 2^53, where
// Lua doubles stop representing integers exactly.
const maxTauMicros = 1 << 51

const maxPlainKeyLen = 128

// TimeSource selects where the current time comes from.
type TimeSource uint8

const (
	// TimeServer uses the TIME command of the Redis node holding the key.
	// Use it in production.
	TimeServer TimeSource = iota
	// TimeClient sends the application's clock. Use it only for tests
	// and single-instance deployments.
	TimeClient
)

// KeyHashing selects when keys are replaced by a SHA-256 digest.
type KeyHashing uint8

const (
	// HashLong hashes keys longer than 128 bytes or containing bytes
	// outside printable ASCII, so hostile keys cannot bloat Redis memory
	// or inject odd characters.
	HashLong KeyHashing = iota
	// HashAlways hashes every key.
	HashAlways
	// HashNever stores keys verbatim.
	HashNever
)

// Store is a clepsydra.Store backed by Redis or Valkey. It is safe for
// concurrent use.
type Store struct {
	client  redis.Scripter
	script  *redis.Script
	prefix  string
	time    TimeSource
	hashing KeyHashing
	now     func() int64
}

type config struct {
	prefix  string
	time    TimeSource
	hashing KeyHashing
}

// Option configures a Store.
type Option func(*config)

// WithPrefix sets the prefix of every Redis key. Default "clepsydra:".
func WithPrefix(p string) Option { return func(c *config) { c.prefix = p } }

// WithTimeSource selects the clock. Default TimeServer.
func WithTimeSource(ts TimeSource) Option { return func(c *config) { c.time = ts } }

// WithKeyHashing selects when keys are hashed. Default HashLong.
func WithKeyHashing(m KeyHashing) Option { return func(c *config) { c.hashing = m } }

// New returns a Store using client. *redis.Client, *redis.ClusterClient,
// *redis.Ring and redis.UniversalClient all satisfy redis.Scripter.
//
// go-redis ignores context deadlines unless ContextTimeoutEnabled is set,
// which would silently disable the Limiter's store timeout and fail
// policy. New therefore rejects a *redis.Client, *redis.ClusterClient or
// *redis.Ring whose options leave ContextTimeoutEnabled false.
func New(client redis.Scripter, opts ...Option) (*Store, error) {
	if client == nil {
		return nil, errors.New("clepsydra: redisstore: client must not be nil")
	}
	if !contextTimeoutEnabled(client) {
		return nil, errors.New("clepsydra: redisstore: set ContextTimeoutEnabled: true in the go-redis options so store timeouts apply")
	}
	cfg := config{prefix: "clepsydra:"}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.time > TimeClient {
		return nil, fmt.Errorf("clepsydra: redisstore: unknown time source %d", cfg.time)
	}
	if cfg.hashing > HashNever {
		return nil, fmt.Errorf("clepsydra: redisstore: unknown key hashing mode %d", cfg.hashing)
	}
	return &Store{
		client:  client,
		script:  redis.NewScript(gcraSource),
		prefix:  cfg.prefix,
		time:    cfg.time,
		hashing: cfg.hashing,
		now:     func() int64 { return time.Now().UnixMicro() },
	}, nil
}

// Take implements clepsydra.Store.
func (s *Store) Take(ctx context.Context, key string, q clepsydra.Quota, cost int64) (clepsydra.Result, error) {
	interval, tau, err := params(q, cost)
	if err != nil {
		return clepsydra.Result{}, err
	}
	v, err := s.run(ctx, key, interval, tau, cost, "take")
	if err != nil {
		return clepsydra.Result{}, err
	}
	return clepsydra.Result{
		Allowed:    v[0] == 1,
		Remaining:  min(max(v[1], 0), q.Burst),
		RetryAfter: time.Duration(v[2]) * time.Microsecond,
		ResetAfter: time.Duration(v[3]) * time.Microsecond,
	}, nil
}

// Refund implements clepsydra.Refunder.
func (s *Store) Refund(ctx context.Context, key string, q clepsydra.Quota, cost int64) error {
	interval, tau, err := params(q, cost)
	if err != nil {
		return err
	}
	_, err = s.run(ctx, key, interval, tau, cost, "refund")
	return err
}

// Reset implements clepsydra.Resetter.
func (s *Store) Reset(ctx context.Context, key string) error {
	_, err := s.run(ctx, key, 1, 1, 0, "reset")
	return err
}

// Preload loads the script on the server, or on every master of a
// cluster, so the first decisions skip the EVAL fallback. It is optional.
func (s *Store) Preload(ctx context.Context) error {
	if err := s.script.Load(ctx, s.client).Err(); err != nil {
		return fmt.Errorf("clepsydra: redisstore: preload script: %w", err)
	}
	return nil
}

func (s *Store) run(ctx context.Context, key string, interval, tau, cost int64, mode string) ([]int64, error) {
	now := ""
	if s.time == TimeClient {
		now = strconv.FormatInt(s.now(), 10)
	}
	v, err := s.script.Run(ctx, s.client, []string{s.redisKey(key)}, interval, tau, cost, now, mode).Int64Slice()
	if err != nil {
		return nil, fmt.Errorf("clepsydra: redisstore: %w", err)
	}
	if len(v) != 4 {
		return nil, fmt.Errorf("clepsydra: redisstore: script returned %d values, want 4", len(v))
	}
	return v, nil
}

func contextTimeoutEnabled(client redis.Scripter) bool {
	switch c := client.(type) {
	case *redis.Client:
		return c.Options().ContextTimeoutEnabled
	case *redis.ClusterClient:
		return c.Options().ContextTimeoutEnabled
	case *redis.Ring:
		return c.Options().ContextTimeoutEnabled
	default:
		return true
	}
}

func params(q clepsydra.Quota, cost int64) (interval, tau int64, err error) {
	if err := q.Validate(); err != nil {
		return 0, 0, err
	}
	if cost < 0 {
		return 0, 0, errors.New("clepsydra: redisstore: negative cost")
	}
	interval = int64(q.EmissionInterval() / time.Microsecond)
	if q.Burst > maxTauMicros/interval || cost > maxTauMicros/interval {
		return 0, 0, fmt.Errorf("%w: redisstore: burst window exceeds %d µs", clepsydra.ErrInvalidQuota, int64(maxTauMicros))
	}
	return interval, interval * q.Burst, nil
}

func (s *Store) redisKey(key string) string {
	switch s.hashing {
	case HashAlways:
		return s.hashed(key)
	case HashLong:
		if len(key) > maxPlainKeyLen || !printable(key) {
			return s.hashed(key)
		}
	}
	return s.prefix + key
}

func (s *Store) hashed(key string) string {
	sum := sha256.Sum256([]byte(key))
	return s.prefix + "h:" + hex.EncodeToString(sum[:16])
}

func printable(key string) bool {
	for i := range len(key) {
		if key[i] < 0x20 || key[i] > 0x7e {
			return false
		}
	}
	return true
}
