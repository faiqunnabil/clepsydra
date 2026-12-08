// SPDX-License-Identifier: Apache-2.0

//go:build integration

package redisstore

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/faiqunnabil/clepsydra"
	"github.com/faiqunnabil/clepsydra/clepsydratest"
)

const clusterImage = "grokzen/redis-cluster:7.2.5"

// startCluster runs three masters and three replicas in one container.
// Nodes announce container addresses, so the client dialer maps each node
// port to its published host port.
func startCluster(t *testing.T) *redis.ClusterClient {
	t.Helper()
	if os.Getenv("CLEPSYDRA_REDIS_CLUSTER") == "" {
		t.Skip("set CLEPSYDRA_REDIS_CLUSTER=1 to run Redis Cluster tests")
	}
	ctx := context.Background()
	ports := []string{"7000/tcp", "7001/tcp", "7002/tcp", "7003/tcp", "7004/tcp", "7005/tcp"}
	c, err := testcontainers.Run(ctx, clusterImage,
		testcontainers.WithExposedPorts(ports...),
		// The image's default locale is not generated, and Redis 7.2 exits on it.
		testcontainers.WithEnv(map[string]string{"LC_ALL": "C", "LANG": "C"}),
		testcontainers.WithWaitStrategy(wait.ForExec([]string{"redis-cli", "-p", "7000", "cluster", "info"}).
			WithResponseMatcher(func(body io.Reader) bool {
				b, err := io.ReadAll(body)
				return err == nil && strings.Contains(string(b), "cluster_state:ok")
			}).
			WithStartupTimeout(2*time.Minute)))
	testcontainers.CleanupContainer(t, c)
	if err != nil {
		t.Fatalf("start %s: %v", clusterImage, err)
	}
	host, err := c.Host(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mapped := map[string]string{}
	for _, p := range ports {
		mp, err := c.MappedPort(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		mapped[strings.TrimSuffix(p, "/tcp")] = mp.Port()
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	client := redis.NewClusterClient(&redis.ClusterOptions{
		Addrs:                 []string{net.JoinHostPort(host, mapped["7000"])},
		ContextTimeoutEnabled: true,
		Dialer: func(ctx context.Context, network, addr string) (net.Conn, error) {
			_, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if hp, ok := mapped[port]; ok {
				addr = net.JoinHostPort(host, hp)
			}
			return dialer.DialContext(ctx, network, addr)
		},
	})
	t.Cleanup(func() { _ = client.Close() })

	deadline := time.Now().Add(time.Minute)
	for {
		err := clusterReady(ctx, client)
		if err == nil {
			return client
		}
		if time.Now().After(deadline) {
			t.Fatalf("cluster not ready: %v", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func TestIntegrationCluster(t *testing.T) {
	client := startCluster(t)
	s := mustNew(t, client)
	if err := s.Preload(context.Background()); err != nil {
		t.Fatal(err)
	}
	clepsydratest.StoreConformance(t, func(*testing.T) clepsydra.Store { return s })
}

// clusterReady reports whether every node sees a healthy cluster and a
// key in each master's slots can be written, so slot ownership has
// propagated to all nodes.
func clusterReady(ctx context.Context, client *redis.ClusterClient) error {
	client.ReloadState(ctx)
	err := client.ForEachShard(ctx, func(ctx context.Context, node *redis.Client) error {
		info, err := node.ClusterInfo(ctx).Result()
		if err != nil {
			return err
		}
		if !strings.Contains(info, "cluster_state:ok") {
			return errors.New("cluster_state not ok")
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, k := range []string{"a", "b", "c", "d", "e", "f"} {
		if err := client.Set(ctx, "ready:"+k, 1, time.Second).Err(); err != nil {
			return err
		}
	}
	return nil
}
