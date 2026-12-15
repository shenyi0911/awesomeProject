// Package metrics implements a minimal Prometheus text exposition endpoint.
// It avoids an external client dependency so the demo stays lightweight while still exposing
// scrapeable counters and histograms.
package metrics

import (
	"fmt"
	"hash/fnv"
	"net/http"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Invoke phases. Together they explain where time is spent for one algorithm call.
const (
	PhaseGate        = "gate"
	PhaseMeta        = "meta"
	PhaseSession     = "session"
	PhaseDaprCall    = "dapr_call"
	PhaseForward     = "forward"
	PhaseAlgorithm   = "algorithm"
	PhasePostprocess = "postprocess"
	PhasePlatform    = "platform"
	PhaseTotal       = "total"
)

// maxSeriesPerMetric bounds label cardinality per metric name. Series beyond the limit collapse
// into a single overflow series so user-controlled labels cannot grow memory without bound.
const maxSeriesPerMetric = 5000

// metricShards is the number of independent counter/histogram buckets. Requests are spread across
// shards by name+labels so high request rates do not serialize on one global lock.
const metricShards = 16

// durationBuckets covers sub-millisecond platform work up to one-minute algorithm calls.
var durationBuckets = []float64{
	0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60,
}

type seriesKey struct {
	name   string
	labels string
}

type histogram struct {
	counts []uint64
	sum    float64
	count  uint64
}

// metricsShard holds one slice of counters and histograms behind its own mutex.
type metricsShard struct {
	mu         sync.Mutex
	counters   map[seriesKey]float64
	histograms map[seriesKey]*histogram
}

// Metrics collects counters and histograms and renders them in Prometheus text format.
type Metrics struct {
	started time.Time

	// Series-existence bookkeeping for the cardinality cap stays global.
	mu          sync.Mutex
	series      map[seriesKey]struct{}
	seriesCount map[string]int

	shards [metricShards]metricsShard
}

// New creates an empty metrics collector.
func New() *Metrics {
	m := &Metrics{
		started:     time.Now(),
		series:      map[seriesKey]struct{}{},
		seriesCount: map[string]int{},
	}
	for i := range m.shards {
		m.shards[i] = metricsShard{
			counters:   map[seriesKey]float64{},
			histograms: map[seriesKey]*histogram{},
		}
	}
	return m
}

// shardIndex maps a name+labels pair onto a shard.
func shardIndex(name, labels string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(name))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(labels))
	return int(h.Sum32() % metricShards)
}

// boundedLabelsLocked returns labels unchanged until the metric reaches its series cap, after
// which a single overflow series is used. Callers must hold m.mu.
func (m *Metrics) boundedLabelsLocked(name, labels string) string {
	key := seriesKey{name, labels}
	if _, ok := m.series[key]; ok {
		return labels
	}
	if m.seriesCount[name] >= maxSeriesPerMetric {
		return `overflow="true"`
	}
	m.series[key] = struct{}{}
	m.seriesCount[name]++
	return labels
}

// ObserveHTTP records one HTTP request by route template, method and status.
func (m *Metrics) ObserveHTTP(method, route string, status int, d time.Duration) {
	if m == nil {
		return
	}
	labels := encodeLabels(
		"method", method,
		"route", route,
		"status", strconv.Itoa(status),
	)
	m.mu.Lock()
	labels = m.boundedLabelsLocked("awesome_http_requests_total", labels)
	m.mu.Unlock()
	sh := &m.shards[shardIndex("awesome_http_requests_total", labels)]
	sh.mu.Lock()
	sh.counters[seriesKey{"awesome_http_requests_total", labels}]++
	sh.mu.Unlock()

	m.mu.Lock()
	labels = m.boundedLabelsLocked("awesome_http_request_duration_seconds", labels)
	m.mu.Unlock()
	sh = &m.shards[shardIndex("awesome_http_request_duration_seconds", labels)]
	sh.mu.Lock()
	m.observeLocked(sh.histograms, "awesome_http_request_duration_seconds", labels, d)
	sh.mu.Unlock()
}

// ObserveInvokePhase records one phase of an algorithm invocation for a code/method pair.
func (m *Metrics) ObserveInvokePhase(code, method, phase string, d time.Duration) {
	if m == nil {
		return
	}
	labels := encodeLabels("code", code, "method", method, "phase", phase)
	m.mu.Lock()
	labels = m.boundedLabelsLocked("awesome_invoke_phase_duration_seconds", labels)
	m.mu.Unlock()
	sh := &m.shards[shardIndex("awesome_invoke_phase_duration_seconds", labels)]
	sh.mu.Lock()
	m.observeLocked(sh.histograms, "awesome_invoke_phase_duration_seconds", labels, d)
	sh.mu.Unlock()
}

// IncInvoke counts one invocation result. Status 0 means the call failed before reaching the algorithm.
func (m *Metrics) IncInvoke(code, method string, status int) {
	if m == nil {
		return
	}
	labels := encodeLabels("code", code, "method", method, "status", strconv.Itoa(status))
	m.mu.Lock()
	labels = m.boundedLabelsLocked("awesome_invoke_total", labels)
	m.mu.Unlock()
	sh := &m.shards[shardIndex("awesome_invoke_total", labels)]
	sh.mu.Lock()
	sh.counters[seriesKey{"awesome_invoke_total", labels}]++
	sh.mu.Unlock()
}

// Handler renders all metrics in Prometheus text exposition format.
func (m *Metrics) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")

		// Snapshot all shards in order; renders are rare (scrapes), so the merge cost is fine.
		counters := map[seriesKey]float64{}
		histograms := map[seriesKey]*histogram{}
		for i := range m.shards {
			sh := &m.shards[i]
			sh.mu.Lock()
			for k, v := range sh.counters {
				counters[k] = v
			}
			for k, v := range sh.histograms {
				histograms[k] = v
			}
			sh.mu.Unlock()
		}
		var b strings.Builder
		m.writeRuntime(&b)
		writeCounters(&b, counters)
		writeHistograms(&b, histograms)
		_, _ = w.Write([]byte(b.String()))
	})
}

func (m *Metrics) observeLocked(histograms map[seriesKey]*histogram, name, labels string, d time.Duration) {
	k := seriesKey{name, labels}
	h := histograms[k]
	if h == nil {
		h = &histogram{counts: make([]uint64, len(durationBuckets))}
		histograms[k] = h
	}
	seconds := d.Seconds()
	for i, bound := range durationBuckets {
		if seconds <= bound {
			h.counts[i]++
			break
		}
	}
	h.sum += seconds
	h.count++
}

func (m *Metrics) writeRuntime(b *strings.Builder) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	fmt.Fprintf(b, "# TYPE go_goroutines gauge\ngo_goroutines %d\n", runtime.NumGoroutine())
	fmt.Fprintf(b, "# TYPE go_memstats_alloc_bytes gauge\ngo_memstats_alloc_bytes %d\n", ms.Alloc)
	fmt.Fprintf(b, "# TYPE go_memstats_sys_bytes gauge\ngo_memstats_sys_bytes %d\n", ms.Sys)
	fmt.Fprintf(b, "# TYPE process_start_time_seconds gauge\nprocess_start_time_seconds %d\n", m.started.Unix())
}

func writeCounters(b *strings.Builder, counters map[seriesKey]float64) {
	keys := make([]seriesKey, 0, len(counters))
	for k := range counters {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].name != keys[j].name {
			return keys[i].name < keys[j].name
		}
		return keys[i].labels < keys[j].labels
	})
	lastName := ""
	for _, k := range keys {
		if k.name != lastName {
			fmt.Fprintf(b, "# TYPE %s counter\n", k.name)
			lastName = k.name
		}
		fmt.Fprintf(b, "%s %s\n", series(k.name, k.labels), formatFloat(counters[k]))
	}
}

func writeHistograms(b *strings.Builder, histograms map[seriesKey]*histogram) {
	keys := make([]seriesKey, 0, len(histograms))
	for k := range histograms {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].name != keys[j].name {
			return keys[i].name < keys[j].name
		}
		return keys[i].labels < keys[j].labels
	})
	lastName := ""
	for _, k := range keys {
		h := histograms[k]
		if k.name != lastName {
			fmt.Fprintf(b, "# TYPE %s histogram\n", k.name)
			lastName = k.name
		}
		var cumulative uint64
		for i, bound := range durationBuckets {
			cumulative += h.counts[i]
			fmt.Fprintf(b, "%s_bucket{%s} %d\n",
				k.name, withLabel(k.labels, "le", formatFloat(bound)), cumulative)
		}
		fmt.Fprintf(b, "%s_bucket{%s} %d\n", k.name, withLabel(k.labels, "le", "+Inf"), h.count)
		fmt.Fprintf(b, "%s_sum%s %s\n", k.name, braces(k.labels), formatFloat(h.sum))
		fmt.Fprintf(b, "%s_count%s %d\n", k.name, braces(k.labels), h.count)
	}
}

func encodeLabels(pairs ...string) string {
	var b strings.Builder
	for i := 0; i+1 < len(pairs); i += 2 {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(pairs[i])
		b.WriteString(`="`)
		b.WriteString(escapeLabel(pairs[i+1]))
		b.WriteString(`"`)
	}
	return b.String()
}

func withLabel(labels, name, value string) string {
	extra := name + `="` + escapeLabel(value) + `"`
	if labels == "" {
		return extra
	}
	return labels + "," + extra
}

func series(name, labels string) string {
	if labels == "" {
		return name
	}
	return name + "{" + labels + "}"
}

func braces(labels string) string {
	if labels == "" {
		return ""
	}
	return "{" + labels + "}"
}

func escapeLabel(v string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(v)
}

func formatFloat(v float64) string {
	return strconv.FormatFloat(v, 'g', -1, 64)
}
