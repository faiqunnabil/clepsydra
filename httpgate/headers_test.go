// SPDX-License-Identifier: Apache-2.0

package httpgate

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/faiqunnabil/clepsydra"
)

func TestWriteRateLimitHeaders(t *testing.T) {
	allowed := clepsydra.Decision{
		Outcome: clepsydra.OutcomeAllowed, Rule: "per-user", Limit: 10, Window: 10 * time.Second,
		Remaining: 7, NextUnit: 300 * time.Millisecond, ResetAfter: 2500 * time.Millisecond,
	}
	denied := clepsydra.Decision{
		Outcome: clepsydra.OutcomeRateLimited, Rule: "per-user", Limit: 10, Window: 10 * time.Second,
		RetryAfter: 1200 * time.Millisecond, ResetAfter: 1200 * time.Millisecond,
	}
	tests := []struct {
		name   string
		policy string
		d      clepsydra.Decision
		f      HeaderFormat
		want   http.Header
	}{
		{"ietf allowed", "", allowed, HeaderIETF, http.Header{
			"Ratelimit-Policy": {`"per-user";q=10;w=10`},
			"Ratelimit":        {`"per-user";a=7;w=1`},
		}},
		{"ietf denied", "", denied, HeaderIETF, http.Header{
			"Ratelimit-Policy": {`"per-user";q=10;w=10`},
			"Ratelimit":        {`"per-user";a=0;w=2`},
		}},
		{"explicit policy", "api", allowed, HeaderIETF, http.Header{
			"Ratelimit-Policy": {`"api";q=10;w=10`},
			"Ratelimit":        {`"api";a=7;w=1`},
		}},
		{"legacy allowed", "", allowed, HeaderLegacy, http.Header{
			"X-Ratelimit-Limit": {"10"}, "X-Ratelimit-Remaining": {"7"}, "X-Ratelimit-Reset": {"3"},
		}},
		{"legacy denied", "", denied, HeaderLegacy, http.Header{
			"X-Ratelimit-Limit": {"10"}, "X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {"2"},
		}},
		{"both", "", allowed, HeaderBoth, http.Header{
			"Ratelimit-Policy":  {`"per-user";q=10;w=10`},
			"Ratelimit":         {`"per-user";a=7;w=1`},
			"X-Ratelimit-Limit": {"10"}, "X-Ratelimit-Remaining": {"7"}, "X-Ratelimit-Reset": {"3"},
		}},
		{"none", "", allowed, HeaderNone, http.Header{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := http.Header{}
			WriteRateLimitHeaders(h, tt.policy, tt.d, tt.f)
			assertHeaders(t, h, tt.want)
		})
	}
}

func assertHeaders(t *testing.T, got, want http.Header) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("headers %v, want %v", got, want)
	}
	for k, v := range want {
		if g := got[k]; len(g) != len(v) || len(g) > 0 && g[0] != v[0] {
			t.Errorf("%s = %q, want %q", k, g, v)
		}
	}
}

func TestAppendStringEscapes(t *testing.T) {
	tests := map[string]string{
		"plain":     `"plain"`,
		`a"b`:       `"a\"b"`,
		`a\b`:       `"a\\b"`,
		"tab\there": `"tab?here"`,
		"héllo":     `"h??llo"`,
		"":          `""`,
	}
	for in, want := range tests {
		if got := string(appendString(nil, in)); got != want {
			t.Errorf("appendString(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestCeilSeconds(t *testing.T) {
	for d, want := range map[time.Duration]int64{-time.Second: 0, 0: 0, 1: 1, time.Second: 1, time.Second + 1: 2} {
		if got := ceilSeconds(d); got != want {
			t.Errorf("ceilSeconds(%v) = %d, want %d", d, got, want)
		}
	}
}

// parseString is a minimal RFC 9651 sf-string parser. It returns the
// decoded string and the unparsed rest.
func parseString(s string) (string, string, error) {
	if s == "" || s[0] != '"' {
		return "", "", errors.New("missing opening quote")
	}
	var out []byte
	for i := 1; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\':
			i++
			if i == len(s) || s[i] != '"' && s[i] != '\\' {
				return "", "", errors.New("invalid escape")
			}
			out = append(out, s[i])
		case c == '"':
			return string(out), s[i+1:], nil
		case c < 0x20 || c > 0x7e:
			return "", "", errors.New("invalid character")
		default:
			out = append(out, c)
		}
	}
	return "", "", errors.New("missing closing quote")
}

func printableASCII(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func FuzzAppendString(f *testing.F) {
	for _, s := range []string{"", "per-user", `"`, `\`, `a\"b`, "\x00\xff", "héllo"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		enc := string(appendString(nil, s))
		dec, rest, err := parseString(enc)
		if err != nil || rest != "" {
			t.Fatalf("appendString(%q) = %s does not parse: %v, rest %q", s, enc, err, rest)
		}
		if len(dec) != len(s) {
			t.Fatalf("decoded length %d, want %d", len(dec), len(s))
		}
		if printableASCII(s) && dec != s {
			t.Fatalf("round trip of %q gave %q", s, dec)
		}
	})
}
