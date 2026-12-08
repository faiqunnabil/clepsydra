// SPDX-License-Identifier: Apache-2.0

package grpcgate

import (
	"context"
	"net/http"
	"net/netip"
	"strings"

	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"

	"github.com/faiqunnabil/clepsydra/httpgate"
)

// IPConfig configures PeerIP. It mirrors httpgate.IPConfig.
type IPConfig struct {
	// TrustedProxies are the proxies whose forwarding metadata is
	// believed. Empty trusts nobody: the key is always the peer address.
	TrustedProxies []netip.Prefix
	// Header is the metadata key carrying the client address set by
	// trusted proxies: "x-forwarded-for" (default), "forwarded",
	// "x-real-ip" or "cf-connecting-ip".
	Header string
	// IPv4Prefix and IPv6Prefix group addresses into one key. Defaults 32
	// and 64.
	IPv4Prefix, IPv6Prefix int
}

// PeerIP returns a KeyFunc keyed by the caller's address prefix, applying
// the same trusted proxy rules as httpgate.ClientIP to the forwarding
// metadata. The key is always present.
func PeerIP(cfg IPConfig) (KeyFunc, error) {
	header := cfg.Header
	if header == "" {
		header = "x-forwarded-for"
	}
	fn, err := httpgate.ClientIP(httpgate.IPConfig{
		TrustedProxies: cfg.TrustedProxies,
		Header:         header,
		IPv4Prefix:     cfg.IPv4Prefix,
		IPv6Prefix:     cfg.IPv6Prefix,
	})
	if err != nil {
		return nil, err
	}
	canonical := http.CanonicalHeaderKey(header)
	mdKey := strings.ToLower(header)
	return func(ctx context.Context, _ string) (string, bool) {
		r := &http.Request{Header: http.Header{}}
		if p, ok := peer.FromContext(ctx); ok && p.Addr != nil {
			r.RemoteAddr = p.Addr.String()
		}
		if md, ok := metadata.FromIncomingContext(ctx); ok {
			if v := md.Get(mdKey); len(v) > 0 {
				r.Header[canonical] = v
			}
		}
		return fn(r)
	}, nil
}

// Metadata returns a KeyFunc keyed by the first value of the incoming
// metadata key name. The rule is skipped when it is absent or empty.
func Metadata(name string) KeyFunc {
	name = strings.ToLower(name)
	return func(ctx context.Context, _ string) (string, bool) {
		md, _ := metadata.FromIncomingContext(ctx)
		if v := md.Get(name); len(v) > 0 && v[0] != "" {
			return v[0], true
		}
		return "", false
	}
}

// Method returns a KeyFunc keyed by the full method name, for per-method
// limits.
func Method() KeyFunc {
	return func(_ context.Context, fullMethod string) (string, bool) { return fullMethod, true }
}
