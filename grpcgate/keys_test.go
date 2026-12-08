// SPDX-License-Identifier: Apache-2.0

package grpcgate_test

import (
	"context"
	"net"
	"net/netip"
	"testing"

	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"

	"github.com/faiqunnabil/clepsydra/grpcgate"
)

func callContext(remote string, md ...string) context.Context {
	c := context.Background()
	if remote != "" {
		addr, err := net.ResolveTCPAddr("tcp", remote)
		if err != nil {
			panic(err)
		}
		c = peer.NewContext(c, &peer.Peer{Addr: addr})
	}
	if len(md) > 0 {
		c = metadata.NewIncomingContext(c, metadata.Pairs(md...))
	}
	return c
}

func TestPeerIP(t *testing.T) {
	if _, err := grpcgate.PeerIP(grpcgate.IPConfig{IPv4Prefix: 40}); err == nil {
		t.Fatal("invalid prefix: want error")
	}
	proxies := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	xff, err := grpcgate.PeerIP(grpcgate.IPConfig{TrustedProxies: proxies})
	if err != nil {
		t.Fatal(err)
	}
	real, err := grpcgate.PeerIP(grpcgate.IPConfig{TrustedProxies: proxies, Header: "X-Real-IP", IPv6Prefix: 48})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		fn   grpcgate.KeyFunc
		ctx  context.Context
		want string
	}{
		{"peer only", xff, callContext("203.0.113.9:5000"), "203.0.113.9/32"},
		{"untrusted peer ignores metadata", xff, callContext("203.0.113.9:5000", "x-forwarded-for", "1.1.1.1"), "203.0.113.9/32"},
		{"trusted proxy chain", xff, callContext("10.0.0.1:5000", "x-forwarded-for", "6.6.6.6, 198.51.100.7, 10.0.0.2"), "198.51.100.7/32"},
		{"x-real-ip", real, callContext("10.0.0.1:5000", "x-real-ip", "2001:db8:1:2::1"), "2001:db8:1::/48"},
		{"no peer", xff, callContext(""), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := tt.fn(tt.ctx, "/svc/M")
			if !ok || got != tt.want {
				t.Fatalf("got %q %v, want %q", got, ok, tt.want)
			}
		})
	}
}

func TestMetadataAndMethod(t *testing.T) {
	fn := grpcgate.Metadata("X-Api-Key")
	if k, ok := fn(callContext("", "x-api-key", "k1"), "/svc/M"); !ok || k != "k1" {
		t.Fatalf("got %q %v", k, ok)
	}
	if _, ok := fn(callContext("", "x-api-key", ""), "/svc/M"); ok {
		t.Fatal("empty value must skip the rule")
	}
	if _, ok := fn(context.Background(), "/svc/M"); ok {
		t.Fatal("missing metadata must skip the rule")
	}
	if k, ok := grpcgate.Method()(context.Background(), "/svc/M"); !ok || k != "/svc/M" {
		t.Fatalf("got %q %v", k, ok)
	}
}
