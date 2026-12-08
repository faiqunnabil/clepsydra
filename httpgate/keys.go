// SPDX-License-Identifier: Apache-2.0

package httpgate

import (
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
)

// IPConfig configures ClientIP.
type IPConfig struct {
	// TrustedProxies are the proxies whose forwarding header is believed.
	// Empty trusts nobody: the key is always the connection's address.
	TrustedProxies []netip.Prefix
	// Header carries the client address set by trusted proxies:
	// "X-Forwarded-For" (default), "Forwarded", "X-Real-IP" or
	// "CF-Connecting-IP".
	Header string
	// IPv4Prefix and IPv6Prefix group addresses into one key. Defaults 32
	// and 64: an IPv6 customer usually owns a whole /64 and can rotate
	// addresses inside it freely.
	IPv4Prefix, IPv6Prefix int
}

type headerKind uint8

const (
	kindXFF headerKind = iota
	kindForwarded
	kindSingle
)

type ipKeyer struct {
	trusted []netip.Prefix
	header  string
	kind    headerKind
	bits4   int
	bits6   int
}

// ClientIP returns a KeyFunc keyed by the client's address prefix, such as
// "203.0.113.9/32" or "2001:db8:1:2::/64". A forwarding header is used
// only when the connection comes from a trusted proxy, and a chain is
// walked from the right so clients cannot spoof it by prepending
// addresses. The key is always present.
func ClientIP(cfg IPConfig) (KeyFunc, error) {
	k := ipKeyer{bits4: cfg.IPv4Prefix, bits6: cfg.IPv6Prefix}
	if k.bits4 == 0 {
		k.bits4 = 32
	}
	if k.bits6 == 0 {
		k.bits6 = 64
	}
	if k.bits4 < 1 || k.bits4 > 32 || k.bits6 < 1 || k.bits6 > 128 {
		return nil, fmt.Errorf("httpgate: IPv4Prefix must be in [1, 32] and IPv6Prefix in [1, 128], got %d and %d", k.bits4, k.bits6)
	}
	switch h := http.CanonicalHeaderKey(cfg.Header); h {
	case "", "X-Forwarded-For":
		k.header, k.kind = "X-Forwarded-For", kindXFF
	case "Forwarded":
		k.header, k.kind = h, kindForwarded
	case "X-Real-Ip", "Cf-Connecting-Ip":
		k.header, k.kind = h, kindSingle
	default:
		return nil, fmt.Errorf("httpgate: unsupported client IP header %q", cfg.Header)
	}
	for _, p := range cfg.TrustedProxies {
		if !p.IsValid() {
			return nil, errors.New("httpgate: invalid trusted proxy prefix")
		}
		k.trusted = append(k.trusted, netip.PrefixFrom(p.Addr().Unmap(), unmappedBits(p)).Masked())
	}
	return k.key, nil
}

func unmappedBits(p netip.Prefix) int {
	if p.Addr().Is4In6() {
		return max(p.Bits()-96, 0)
	}
	return p.Bits()
}

func (k ipKeyer) key(r *http.Request) (string, bool) {
	remote, ok := parseHost(r.RemoteAddr)
	if !ok {
		return r.RemoteAddr, true
	}
	return k.mask(k.resolve(r, remote)), true
}

func (k ipKeyer) resolve(r *http.Request, remote netip.Addr) netip.Addr {
	if !k.isTrusted(remote) {
		return remote
	}
	values := r.Header[k.header]
	if k.kind == kindSingle {
		if len(values) == 1 {
			if ip, ok := parseHost(strings.TrimSpace(values[0])); ok {
				return ip
			}
		}
		return remote
	}
	last := remote
	for i := len(values) - 1; i >= 0; i-- {
		v := values[i]
		for v != "" {
			var hop string
			if j := strings.LastIndexByte(v, ','); j >= 0 {
				hop, v = v[j+1:], v[:j]
			} else {
				hop, v = v, ""
			}
			hop = strings.TrimSpace(hop)
			if k.kind == kindForwarded {
				hop = forwardedFor(hop)
			}
			ip, ok := parseHost(hop)
			if !ok {
				return last
			}
			if !k.isTrusted(ip) {
				return ip
			}
			last = ip
		}
	}
	return last
}

// forwardedFor returns the for= value of one RFC 7239 element, unquoted.
// shortcut: elements are split on commas without honoring quoted commas,
// which never occur in node identifiers that parse as addresses.
func forwardedFor(element string) string {
	for element != "" {
		var pair string
		if i := strings.IndexByte(element, ';'); i >= 0 {
			pair, element = element[:i], element[i+1:]
		} else {
			pair, element = element, ""
		}
		name, value, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if ok && strings.EqualFold(name, "for") {
			return strings.Trim(value, `"`)
		}
	}
	return ""
}

// parseHost parses an address with an optional port, as found in
// RemoteAddr and forwarding headers. Obfuscated and unknown identifiers
// are rejected.
func parseHost(s string) (netip.Addr, bool) {
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap(), true
	}
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	ip, err := netip.ParseAddr(s)
	if err != nil || ip.Zone() != "" {
		return netip.Addr{}, false
	}
	return ip.Unmap(), true
}

func (k ipKeyer) isTrusted(ip netip.Addr) bool {
	for _, p := range k.trusted {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func (k ipKeyer) mask(ip netip.Addr) string {
	bits := k.bits6
	if ip.Is4() {
		bits = k.bits4
	}
	return netip.PrefixFrom(ip, bits).Masked().String()
}

// Header returns a KeyFunc keyed by the first value of header name. The
// rule is skipped when the header is absent or empty.
//
// Unauthenticated headers can be rotated by an attacker to get fresh
// buckets; key on verified identities with ContextValue instead.
func Header(name string) KeyFunc {
	name = http.CanonicalHeaderKey(name)
	return func(r *http.Request) (string, bool) {
		v := r.Header[name]
		if len(v) == 0 || v[0] == "" {
			return "", false
		}
		return v[0], true
	}
}

// ContextValue returns a KeyFunc keyed by the request context value for
// key, which must be a non-empty string or a fmt.Stringer. Otherwise the
// rule is skipped. Use it after authentication middleware has stored a
// verified identity.
func ContextValue(key any) KeyFunc {
	return func(r *http.Request) (string, bool) {
		var s string
		switch v := r.Context().Value(key).(type) {
		case string:
			s = v
		case fmt.Stringer:
			s = v.String()
		}
		return s, s != ""
	}
}

// Static returns a KeyFunc with the same key for every request, for a
// global limit.
func Static(key string) KeyFunc {
	return func(*http.Request) (string, bool) { return key, true }
}

// Compose returns a KeyFunc joining the keys of fns with sep. The rule is
// skipped when any of them is.
func Compose(sep string, fns ...KeyFunc) KeyFunc {
	return func(r *http.Request) (string, bool) {
		var b strings.Builder
		for i, fn := range fns {
			k, ok := fn(r)
			if !ok {
				return "", false
			}
			if i > 0 {
				b.WriteString(sep)
			}
			b.WriteString(k)
		}
		return b.String(), true
	}
}
