// SPDX-License-Identifier: Apache-2.0

package httpgate_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/faiqunnabil/clepsydra/httpgate"
)

func mustClientIP(t testing.TB, cfg httpgate.IPConfig) httpgate.KeyFunc {
	t.Helper()
	fn, err := httpgate.ClientIP(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return fn
}

func request(remote string, header ...string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = remote
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Add(header[i], header[i+1])
	}
	return r
}

func TestClientIPValidation(t *testing.T) {
	for _, cfg := range []httpgate.IPConfig{
		{IPv4Prefix: 33},
		{IPv4Prefix: -1},
		{IPv6Prefix: 129},
		{Header: "X-Client"},
		{TrustedProxies: []netip.Prefix{{}}},
	} {
		if _, err := httpgate.ClientIP(cfg); err == nil {
			t.Errorf("%+v: want error", cfg)
		}
	}
}

func TestClientIP(t *testing.T) {
	proxies := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("::ffff:192.168.0.0/112")}
	xff := mustClientIP(t, httpgate.IPConfig{TrustedProxies: proxies})
	fwd := mustClientIP(t, httpgate.IPConfig{TrustedProxies: proxies, Header: "forwarded"})
	real := mustClientIP(t, httpgate.IPConfig{TrustedProxies: proxies, Header: "X-Real-IP"})
	cf := mustClientIP(t, httpgate.IPConfig{TrustedProxies: proxies, Header: "CF-Connecting-IP"})
	wide := mustClientIP(t, httpgate.IPConfig{IPv4Prefix: 24, IPv6Prefix: 48})
	none := mustClientIP(t, httpgate.IPConfig{})

	tests := []struct {
		name string
		fn   httpgate.KeyFunc
		r    *http.Request
		want string
	}{
		{"untrusted remote ignores header", xff, request("203.0.113.9:1234", "X-Forwarded-For", "1.1.1.1"), "203.0.113.9/32"},
		{"no proxies trusts nobody", none, request("10.1.1.1:1", "X-Forwarded-For", "1.1.1.1"), "10.1.1.1/32"},
		{"xff single hop", xff, request("10.0.0.1:80", "X-Forwarded-For", "198.51.100.7"), "198.51.100.7/32"},
		{"xff rightmost untrusted wins", xff, request("10.0.0.1:80", "X-Forwarded-For", "6.6.6.6, 198.51.100.7, 10.0.0.2"), "198.51.100.7/32"},
		{"xff across header lines", xff, request("10.0.0.1:80", "X-Forwarded-For", "6.6.6.6", "X-Forwarded-For", "198.51.100.7"), "198.51.100.7/32"},
		{"xff all trusted", xff, request("10.0.0.1:80", "X-Forwarded-For", "10.0.0.3, 10.0.0.2"), "10.0.0.3/32"},
		{"xff garbage uses last trusted hop", xff, request("10.0.0.1:80", "X-Forwarded-For", "1.1.1.1, garbage, 10.0.0.2"), "10.0.0.2/32"},
		{"xff missing uses remote", xff, request("10.0.0.1:80"), "10.0.0.1/32"},
		{"xff with port", xff, request("10.0.0.1:80", "X-Forwarded-For", "198.51.100.7:5555"), "198.51.100.7/32"},
		{"xff ipv6 masked to /64", xff, request("10.0.0.1:80", "X-Forwarded-For", "2001:db8:1:2:3:4:5:6"), "2001:db8:1:2::/64"},
		{"mapped remote is unmapped", xff, request("[::ffff:192.168.1.1]:80", "X-Forwarded-For", "198.51.100.7"), "198.51.100.7/32"},
		{"mapped hop is unmapped", xff, request("10.0.0.1:80", "X-Forwarded-For", "::ffff:198.51.100.7"), "198.51.100.7/32"},
		{"forwarded ipv4", fwd, request("10.0.0.1:80", "Forwarded", "for=198.51.100.7;proto=https"), "198.51.100.7/32"},
		{"forwarded quoted ipv6 with port", fwd, request("10.0.0.1:80", "Forwarded", `For="[2001:db8::1]:4711"`), "2001:db8::/64"},
		{"forwarded chain", fwd, request("10.0.0.1:80", "Forwarded", "for=6.6.6.6, for=198.51.100.7;by=10.0.0.1, for=10.0.0.2"), "198.51.100.7/32"},
		{"forwarded unknown", fwd, request("10.0.0.1:80", "Forwarded", "for=unknown"), "10.0.0.1/32"},
		{"forwarded obfuscated", fwd, request("10.0.0.1:80", "Forwarded", "for=_hidden, for=10.0.0.2"), "10.0.0.2/32"},
		{"forwarded without for", fwd, request("10.0.0.1:80", "Forwarded", "proto=https"), "10.0.0.1/32"},
		{"x-real-ip", real, request("10.0.0.1:80", "X-Real-IP", "198.51.100.7"), "198.51.100.7/32"},
		{"x-real-ip invalid", real, request("10.0.0.1:80", "X-Real-IP", "nope"), "10.0.0.1/32"},
		{"x-real-ip untrusted", real, request("203.0.113.9:80", "X-Real-IP", "198.51.100.7"), "203.0.113.9/32"},
		{"cf-connecting-ip", cf, request("10.0.0.1:80", "CF-Connecting-IP", "2001:db8::5"), "2001:db8::/64"},
		{"cf repeated header ignored", cf, request("10.0.0.1:80", "CF-Connecting-IP", "1.1.1.1", "CF-Connecting-IP", "2.2.2.2"), "10.0.0.1/32"},
		{"custom prefixes v4", wide, request("203.0.113.9:1"), "203.0.113.0/24"},
		{"custom prefixes v6", wide, request("[2001:db8:1:2::1]:1"), "2001:db8:1::/48"},
		{"bare remote address", none, request("203.0.113.9"), "203.0.113.9/32"},
		{"unparsable remote kept", none, request("@pipe"), "@pipe"},
		{"zoned hop rejected", xff, request("10.0.0.1:80", "X-Forwarded-For", "fe80::1%eth0"), "10.0.0.1/32"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := tt.fn(tt.r)
			if !ok || got != tt.want {
				t.Fatalf("got %q %v, want %q", got, ok, tt.want)
			}
		})
	}
}

func FuzzClientIP(f *testing.F) {
	f.Add("10.0.0.1:80", "1.1.1.1, 10.0.0.2", "for=1.1.1.1")
	f.Add("[::1]:1", "garbage", `for="[2001:db8::1]:1";proto=http`)
	f.Add("x", ",,,", "for=")
	proxies := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("::1/128")}
	xff := mustClientIP(f, httpgate.IPConfig{TrustedProxies: proxies})
	fwd := mustClientIP(f, httpgate.IPConfig{TrustedProxies: proxies, Header: "Forwarded"})
	f.Fuzz(func(t *testing.T, remote, xffValue, fwdValue string) {
		r := request(remote, "X-Forwarded-For", xffValue, "Forwarded", fwdValue)
		for _, fn := range []httpgate.KeyFunc{xff, fwd} {
			key, ok := fn(r)
			if !ok {
				t.Fatal("ClientIP must always produce a key")
			}
			if _, err := netip.ParseAddrPort(remote); err == nil {
				if _, err := netip.ParsePrefix(key); err != nil {
					t.Fatalf("key %q for valid remote %q is not a prefix", key, remote)
				}
			}
		}
	})
}

type userID int

func (u userID) String() string {
	if u == 0 {
		return ""
	}
	return "user-" + string(rune('0'+u))
}

type ctxKey struct{}

func TestKeyFuncs(t *testing.T) {
	r := request("1.2.3.4:5", "X-Api-Key", "k1")
	withCtx := func(v any) *http.Request { return r.WithContext(context.WithValue(r.Context(), ctxKey{}, v)) }

	tests := []struct {
		name   string
		fn     httpgate.KeyFunc
		r      *http.Request
		want   string
		wantOK bool
	}{
		{"header", httpgate.Header("x-api-key"), r, "k1", true},
		{"header missing", httpgate.Header("X-Other"), r, "", false},
		{"header empty", httpgate.Header("X-Empty"), request("1.2.3.4:5", "X-Empty", ""), "", false},
		{"context string", httpgate.ContextValue(ctxKey{}), withCtx("alice"), "alice", true},
		{"context stringer", httpgate.ContextValue(ctxKey{}), withCtx(userID(7)), "user-7", true},
		{"context empty stringer", httpgate.ContextValue(ctxKey{}), withCtx(userID(0)), "", false},
		{"context wrong type", httpgate.ContextValue(ctxKey{}), withCtx(42), "", false},
		{"context missing", httpgate.ContextValue(ctxKey{}), r, "", false},
		{"static", httpgate.Static("global"), r, "global", true},
		{"compose", httpgate.Compose("|", httpgate.Static("a"), httpgate.Header("X-Api-Key")), r, "a|k1", true},
		{"compose skips", httpgate.Compose("|", httpgate.Static("a"), httpgate.Header("X-Other")), r, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := tt.fn(tt.r)
			if got != tt.want || ok != tt.wantOK {
				t.Fatalf("got %q %v, want %q %v", got, ok, tt.want, tt.wantOK)
			}
		})
	}
}
