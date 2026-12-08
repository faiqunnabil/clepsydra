// SPDX-License-Identifier: Apache-2.0

package redisstore

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/faiqunnabil/clepsydra"
)

func TestNewValidation(t *testing.T) {
	client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:0", ContextTimeoutEnabled: true})
	defer func() { _ = client.Close() }()
	if _, err := New(nil); err == nil {
		t.Error("nil client: want error")
	}
	plain := redis.NewClient(&redis.Options{Addr: "127.0.0.1:0"})
	defer func() { _ = plain.Close() }()
	cluster := redis.NewClusterClient(&redis.ClusterOptions{Addrs: []string{"127.0.0.1:0"}})
	defer func() { _ = cluster.Close() }()
	ring := redis.NewRing(&redis.RingOptions{Addrs: map[string]string{"a": "127.0.0.1:0"}})
	defer func() { _ = ring.Close() }()
	for _, c := range []redis.Scripter{plain, cluster, ring} {
		if _, err := New(c); err == nil {
			t.Errorf("%T without ContextTimeoutEnabled: want error", c)
		}
	}
	okCluster := redis.NewClusterClient(&redis.ClusterOptions{Addrs: []string{"127.0.0.1:0"}, ContextTimeoutEnabled: true})
	defer func() { _ = okCluster.Close() }()
	okRing := redis.NewRing(&redis.RingOptions{Addrs: map[string]string{"a": "127.0.0.1:0"}, ContextTimeoutEnabled: true})
	defer func() { _ = okRing.Close() }()
	for _, c := range []redis.Scripter{okCluster, okRing, scripterOnly{client}} {
		if _, err := New(c); err != nil {
			t.Errorf("%T: %v", c, err)
		}
	}
	if _, err := New(client, WithTimeSource(9)); err == nil {
		t.Error("unknown time source: want error")
	}
	if _, err := New(client, WithKeyHashing(9)); err == nil {
		t.Error("unknown hashing mode: want error")
	}
	s, err := New(client, WithPrefix("app:"), WithTimeSource(TimeClient), WithKeyHashing(HashNever))
	if err != nil {
		t.Fatal(err)
	}
	if s.prefix != "app:" || s.time != TimeClient || s.hashing != HashNever {
		t.Fatalf("options not applied: %+v", s)
	}
}

type scripterOnly struct{ redis.Scripter }

func TestRedisKey(t *testing.T) {
	long := strings.Repeat("a", maxPlainKeyLen+1)
	digest := func(k string) string {
		s := &Store{prefix: "p:", hashing: HashAlways}
		return s.redisKey(k)
	}
	tests := []struct {
		name    string
		hashing KeyHashing
		key     string
		want    string
	}{
		{"plain", HashLong, "api:1.2.3.4", "p:api:1.2.3.4"},
		{"exactly 128 bytes", HashLong, long[:maxPlainKeyLen], "p:" + long[:maxPlainKeyLen]},
		{"long", HashLong, long, digest(long)},
		{"control byte", HashLong, "api:\nkey", digest("api:\nkey")},
		{"non-ascii", HashLong, "api:ключ", digest("api:ключ")},
		{"always", HashAlways, "api:k", digest("api:k")},
		{"never", HashNever, long, "p:" + long},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &Store{prefix: "p:", hashing: tt.hashing}
			if got := s.redisKey(tt.key); got != tt.want {
				t.Fatalf("redisKey() = %q, want %q", got, tt.want)
			}
		})
	}
	if got := digest("x"); !strings.HasPrefix(got, "p:h:") || len(got) != len("p:h:")+32 {
		t.Fatalf("digest format %q", got)
	}
}

func TestParams(t *testing.T) {
	interval, tau, err := params(clepsydra.Quota{Rate: clepsydra.PerSecond(10), Burst: 5}, 1)
	if err != nil || interval != 100_000 || tau != 500_000 {
		t.Fatalf("params = %d, %d, %v", interval, tau, err)
	}
	if _, _, err := params(clepsydra.Quota{}, 1); !errors.Is(err, clepsydra.ErrInvalidQuota) {
		t.Errorf("invalid quota: %v", err)
	}
	if _, _, err := params(clepsydra.Quota{Rate: clepsydra.PerSecond(1), Burst: 1}, -1); err == nil {
		t.Error("negative cost: want error")
	}
	huge := clepsydra.Quota{Rate: clepsydra.Every(time.Hour), Burst: 1_000_000}
	if _, _, err := params(huge, 1); !errors.Is(err, clepsydra.ErrInvalidQuota) {
		t.Errorf("window beyond Lua precision: %v", err)
	}
}
