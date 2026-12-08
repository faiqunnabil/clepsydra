// SPDX-License-Identifier: Apache-2.0

package httpgate

import (
	"net/http"
	"strconv"
	"time"

	"github.com/faiqunnabil/clepsydra"
)

// HeaderFormat selects which rate limit headers are written.
type HeaderFormat uint8

const (
	// HeaderIETF writes RateLimit-Policy and RateLimit as defined by
	// draft-ietf-httpapi-ratelimit-headers-12.
	HeaderIETF HeaderFormat = iota
	// HeaderLegacy writes X-RateLimit-Limit, X-RateLimit-Remaining and
	// X-RateLimit-Reset, with Reset in seconds from now.
	HeaderLegacy
	// HeaderBoth writes both formats.
	HeaderBoth
	// HeaderNone writes no rate limit headers. Retry-After is still sent
	// on denied requests.
	HeaderNone
)

const (
	headerPolicy     = "Ratelimit-Policy"
	headerRateLimit  = "Ratelimit"
	headerRetryAfter = "Retry-After"
	headerLimit      = "X-Ratelimit-Limit"
	headerRemaining  = "X-Ratelimit-Remaining"
	headerReset      = "X-Ratelimit-Reset"
)

// WriteRateLimitHeaders writes the rate limit headers for one policy and
// its decision in format f, so adapters for other frameworks produce the
// same headers as the middleware. An empty policy uses d.Rule. It does not
// write Retry-After.
func WriteRateLimitHeaders(h http.Header, policy string, d clepsydra.Decision, f HeaderFormat) {
	if policy == "" {
		policy = d.Rule
	}
	var buf [256]byte
	b := appendPolicy(buf[:0], policy, d.Limit, d.Window)
	writeHeaders(h, b, policy, d, f)
}

// writeHeaders sets RateLimit-Policy to the already serialized policies
// and the remaining headers from the decision of rule.
func writeHeaders(h http.Header, policies []byte, rule string, d clepsydra.Decision, f HeaderFormat) {
	if f == HeaderIETF || f == HeaderBoth {
		n := len(policies)
		b := appendRateLimit(policies, rule, d)
		s := string(b)
		vals := make([]string, 2)
		vals[0], vals[1] = s[:n], s[n:]
		h[headerPolicy] = vals[0:1:1]
		h[headerRateLimit] = vals[1:2:2]
	}
	if f == HeaderLegacy || f == HeaderBoth {
		remaining := d.Remaining
		if !d.OK() {
			remaining = 0
		}
		h[headerLimit] = []string{strconv.FormatInt(d.Limit, 10)}
		h[headerRemaining] = []string{strconv.FormatInt(remaining, 10)}
		h[headerReset] = []string{strconv.FormatInt(ceilSeconds(d.ResetAfter), 10)}
	}
}

// appendPolicy appends one RateLimit-Policy list member.
func appendPolicy(b []byte, name string, limit int64, window time.Duration) []byte {
	b = appendString(b, name)
	b = append(b, ";q="...)
	b = strconv.AppendInt(b, limit, 10)
	b = append(b, ";w="...)
	return strconv.AppendInt(b, max(1, ceilSeconds(window)), 10)
}

// appendRateLimit appends the RateLimit item for the decision of rule.
func appendRateLimit(b []byte, rule string, d clepsydra.Decision) []byte {
	available, w := d.Remaining, max(1, ceilSeconds(d.NextUnit))
	if !d.OK() {
		available, w = 0, retryAfterSeconds(d.RetryAfter)
	}
	b = appendString(b, rule)
	b = append(b, ";a="...)
	b = strconv.AppendInt(b, available, 10)
	b = append(b, ";w="...)
	return strconv.AppendInt(b, w, 10)
}

// appendString appends s as an RFC 9651 sf-string. Bytes the format
// cannot carry, controls and non-ASCII, are replaced with '?'.
func appendString(b []byte, s string) []byte {
	b = append(b, '"')
	for i := range len(s) {
		switch c := s[i]; {
		case c == '"' || c == '\\':
			b = append(b, '\\', c)
		case c < 0x20 || c > 0x7e:
			b = append(b, '?')
		default:
			b = append(b, c)
		}
	}
	return append(b, '"')
}

func ceilSeconds(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	return int64((d + time.Second - 1) / time.Second)
}

func retryAfterSeconds(d time.Duration) int64 { return max(1, ceilSeconds(d)) }
