// SPDX-License-Identifier: Apache-2.0

package httpgate_test

import (
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/faiqunnabil/clepsydra"
	"github.com/faiqunnabil/clepsydra/httpgate"
	"github.com/faiqunnabil/clepsydra/memstore"
)

var update = flag.Bool("update", false, "rewrite golden files")

// dump renders the status, the headers clients act on, and the body.
func dump(rec *httptest.ResponseRecorder) string {
	var b strings.Builder
	b.WriteString(http.StatusText(rec.Code) + "\n")
	keys := make([]string, 0, len(rec.Header()))
	for k := range rec.Header() {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		b.WriteString(k + ": " + strings.Join(rec.Header()[k], ", ") + "\n")
	}
	b.WriteString("\n" + rec.Body.String())
	return b.String()
}

func TestGoldenResponses(t *testing.T) {
	quota := func(burst int64) clepsydra.Quota { return clepsydra.Quota{Rate: clepsydra.PerMinute(60), Burst: burst} }
	limiter := func(name string, burst int64) *clepsydra.Limiter {
		l, err := clepsydra.NewLimiter(name, memstore.New(), quota(burst))
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	rule := func(l *clepsydra.Limiter) httpgate.Rule { return httpgate.Rule{Limiter: l, Key: httpgate.Static("k")} }
	shedder := func() *clepsydra.Shedder {
		s := newShedder(t, 1)
		_, _ = s.Acquire(clepsydra.PriorityCritical)
		return s
	}

	tests := []struct {
		name  string
		gate  *clepsydra.Gate
		rules []httpgate.Rule
		warm  int
	}{
		{"429_one_rule", newGate(t), []httpgate.Rule{rule(limiter("per-user", 1))}, 1},
		{"429_two_rules", newGate(t), []httpgate.Rule{rule(limiter("per-ip", 100)), rule(limiter("per-user", 1))}, 1},
		{"429_escaped_name", newGate(t), []httpgate.Rule{rule(limiter(`tenant "a\b"`, 1))}, 1},
		{"503_overloaded", newGate(t, clepsydra.WithShedder(shedder())), []httpgate.Rule{rule(limiter("per-user", 5))}, 0},
		{"200_two_rules", newGate(t), []httpgate.Rule{rule(limiter("per-ip", 100)), rule(limiter("per-user", 3))}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := httpgate.Middleware(tt.gate, httpgate.WithRules(tt.rules...), httpgate.WithOverloadRetryAfter(2*time.Second, 0))(ok)
			for range tt.warm {
				serve(h, request("1.2.3.4:1"))
			}
			got := dump(serve(h, request("1.2.3.4:1")))
			path := filepath.Join("testdata", tt.name+".golden")
			if *update {
				if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Fatalf("response differs from %s:\n--- got\n%s\n--- want\n%s", path, got, want)
			}
		})
	}
}
