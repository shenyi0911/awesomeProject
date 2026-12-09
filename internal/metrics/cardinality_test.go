package metrics_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"algorithm-platform/internal/metrics"
)

func TestInvokeSeriesCardinalityIsBounded(t *testing.T) {
	m := metrics.New()
	for i := 0; i < 6000; i++ {
		m.ObserveInvokePhase("demo", fmt.Sprintf("method_%d", i), metrics.PhaseTotal, time.Millisecond)
	}

	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()

	if !strings.Contains(body, `overflow="true"`) {
		t.Fatal("metrics output has no overflow series")
	}

	seen := map[string]struct{}{}
	for _, match := range regexp.MustCompile(`method="([^"]+)"`).FindAllStringSubmatch(body, -1) {
		seen[match[1]] = struct{}{}
	}
	if len(seen) > 5000 {
		t.Fatalf("distinct method labels = %d, want <= 5000", len(seen))
	}
}
