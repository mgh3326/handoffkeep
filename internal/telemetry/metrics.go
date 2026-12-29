package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/felixge/httpsnoop"
)

// requestMetricBuckets are the histogram upper bounds of
// handoffkeep_http_request_duration_seconds, in seconds.
var requestMetricBuckets = [...]struct {
	bound float64
	label string
}{
	{0.05, "0.05"},
	{0.1, "0.1"},
	{0.25, "0.25"},
	{0.5, "0.5"},
	{1, "1"},
	{2.5, "2.5"},
	{5, "5"},
	{10, "10"},
}

const (
	requestMetricCodeLimit = 200
	requestMetricCodeNone  = "none"
	requestMetricCodeOther = "other"
	requestMetricBodyLimit = 4096
)

// unrecordedRequestPaths are not recorded: the probes and the metrics
// endpoint itself.
var unrecordedRequestPaths = map[string]bool{
	"/healthz": true,
	"/readyz":  true,
	"/metrics": true,
}

type requestMetricKey struct {
	method string
	route  string
	status int
}

type errorMetricKey struct {
	route  string
	status int
	code   string
}

type toolCallMetricKey struct {
	tool   string
	agent  string
	result string
}

type requestHistogram struct {
	buckets [len(requestMetricBuckets)]uint64
	count   uint64
	sum     float64
}

// metricsBodyCapture copies up to remaining bytes of a streamed body into the
// error-code buffer without changing what is forwarded to the client.
type metricsBodyCapture struct {
	body      *[]byte
	remaining int
}

func (c *metricsBodyCapture) Write(p []byte) (int, error) {
	if c.remaining > 0 {
		take := len(p)
		if take > c.remaining {
			take = c.remaining
		}
		*c.body = append(*c.body, p[:take]...)
		c.remaining -= take
	}
	return len(p), nil
}

// RequestMetrics holds the process-memory HTTP request series. All label
// values are bounded: the route is a static mux template or "unmatched", the
// method goes through safeMethod, status is numeric, and the error code is a
// short snake_case name or "none"/"other".
type RequestMetrics struct {
	mu        sync.Mutex
	requests  map[requestMetricKey]uint64
	errors    map[errorMetricKey]uint64
	durations map[string]requestHistogram
	codes     map[string]struct{}
	toolCalls map[toolCallMetricKey]uint64
}

func newRequestMetrics() *RequestMetrics {
	return &RequestMetrics{
		requests:  make(map[requestMetricKey]uint64),
		errors:    make(map[errorMetricKey]uint64),
		durations: make(map[string]requestHistogram),
		codes:     make(map[string]struct{}),
		toolCalls: make(map[toolCallMetricKey]uint64),
	}
}

type requestMetricsKey struct{}

// WithRequestMetrics attaches the process registry to ctx, so code deeper in a
// request (the MCP tool counter) writes into the same /metrics output. A nil
// registry leaves ctx as it is.
func WithRequestMetrics(ctx context.Context, m *RequestMetrics) context.Context {
	if m == nil {
		return ctx
	}
	return context.WithValue(ctx, requestMetricsKey{}, m)
}

// RequestMetricsFrom returns the registry WithRequestMetrics attached, or nil.
func RequestMetricsFrom(ctx context.Context) *RequestMetrics {
	m, _ := ctx.Value(requestMetricsKey{}).(*RequestMetrics)
	return m
}

// withRequestMetrics wraps the whole handler chain, outside observeMetrics, so
// the request is copied before the route mux sees it. The copy must not happen
// inside observeMetrics: the mux sets r.Pattern on the request it receives, and
// the route label reads it from the original request.
func withRequestMetrics(m *RequestMetrics, next http.Handler) http.Handler {
	if m == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(WithRequestMetrics(r.Context(), m)))
	})
}

// RecordToolCall counts one MCP tools/call under its tool, caller service and
// result ("ok" or "error"). The MCP layer keeps the labels bounded: an
// unregistered tool is "other" and a caller with no service is "none".
func (m *RequestMetrics) RecordToolCall(tool, agent, result string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.toolCalls[toolCallMetricKey{tool: tool, agent: agent, result: result}]++
}

// RequestMetrics returns the monitor's request-series registry, creating it
// for a zero Monitor. Every request through Handler is recorded whether or not
// Sentry or OTLP is enabled.
func (m *Monitor) RequestMetrics() *RequestMetrics {
	if m == nil {
		return nil
	}
	m.metricsOnce.Do(func() {
		if m.metrics == nil {
			m.metrics = newRequestMetrics()
		}
	})
	return m.metrics
}

func (m *Monitor) observeMetrics(routes, next http.Handler) http.Handler {
	metrics := m.RequestMetrics()
	if metrics == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if unrecordedRequestPaths[r.URL.Path] {
			next.ServeHTTP(w, r)
			return
		}
		route := routeTemplate(routePattern(routes, r))
		if route == "" {
			route = "unmatched"
		}
		method := safeMethod(r.Method)
		start := time.Now()
		status := http.StatusOK
		wroteHeader := false
		captureBody := false
		var body []byte
		writer := httpsnoop.Wrap(w, httpsnoop.Hooks{
			WriteHeader: func(next httpsnoop.WriteHeaderFunc) httpsnoop.WriteHeaderFunc {
				return func(code int) {
					if !wroteHeader && (code >= http.StatusOK || code == http.StatusSwitchingProtocols) {
						status, wroteHeader = code, true
						captureBody = code >= http.StatusBadRequest
					}
					next(code)
				}
			},
			Write: func(next httpsnoop.WriteFunc) httpsnoop.WriteFunc {
				return func(b []byte) (int, error) {
					wroteHeader = true
					if captureBody && len(body) < requestMetricBodyLimit {
						remaining := requestMetricBodyLimit - len(body)
						if len(b) > remaining {
							body = append(body, b[:remaining]...)
						} else {
							body = append(body, b...)
						}
					}
					return next(b)
				}
			},
			Flush: func(next httpsnoop.FlushFunc) httpsnoop.FlushFunc {
				return func() { wroteHeader = true; next() }
			},
			ReadFrom: func(next httpsnoop.ReadFromFunc) httpsnoop.ReadFromFunc {
				return func(src io.Reader) (int64, error) {
					wroteHeader = true
					if captureBody && len(body) < requestMetricBodyLimit {
						src = io.TeeReader(src, &metricsBodyCapture{
							body:      &body,
							remaining: requestMetricBodyLimit - len(body),
						})
					}
					return next(src)
				}
			},
		})
		defer func() {
			panicked := recover()
			// http.ErrAbortHandler is net/http's deliberate abort, not a
			// server error (same treatment as the Sentry and OTLP spans).
			aborted := panicked == http.ErrAbortHandler
			if panicked != nil && !aborted {
				status = http.StatusInternalServerError
			}
			if served := routeTemplate(r.Pattern); served != "" {
				route = served
			}
			rawCode, hasCode := "", false
			if status >= http.StatusBadRequest && len(body) > 0 {
				rawCode, hasCode = errorBodyValue(w.Header().Get("Content-Type"), body)
			}
			metrics.record(method, route, status, rawCode, hasCode, time.Since(start))
			if panicked != nil {
				panic(panicked)
			}
		}()
		next.ServeHTTP(writer, r)
	})
}

// record updates the series and resolves the error-code label under the lock.
// codeLabel is bounded to 200 distinct valid codes; a malformed code or a new
// code after the limit becomes "other", and no error body value is "none".
func (m *RequestMetrics) record(method, route string, status int, rawCode string, hasCode bool, elapsed time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests[requestMetricKey{method: method, route: route, status: status}]++
	if status >= http.StatusBadRequest {
		code := requestMetricCodeNone
		if hasCode {
			code = m.codeLabel(rawCode)
		}
		m.errors[errorMetricKey{route: route, status: status, code: code}]++
	}
	h := m.durations[route]
	h.count++
	h.sum += elapsed.Seconds()
	for i, bucket := range requestMetricBuckets {
		if elapsed.Seconds() <= bucket.bound {
			h.buckets[i]++
			break
		}
	}
	m.durations[route] = h
}

func (m *RequestMetrics) codeLabel(code string) string {
	if !validErrorCode(code) {
		return requestMetricCodeOther
	}
	if _, ok := m.codes[code]; ok {
		return code
	}
	if len(m.codes) >= requestMetricCodeLimit {
		return requestMetricCodeOther
	}
	m.codes[code] = struct{}{}
	return code
}

// WriteMetrics appends the Prometheus text series, counters first, then the
// error counter, then the duration histogram. Each route is written in sorted
// order so repeated scrapes of unchanged counts are identical.
func (m *RequestMetrics) WriteMetrics(w io.Writer) {
	if m == nil {
		return
	}
	requests, errors, durations, toolCalls := m.snapshot()
	for _, row := range requests {
		fmt.Fprintf(w, "handoffkeep_http_requests_total{method=%s,route=%s,status=%s} %d\n",
			metricLabel(row.key.method), metricLabel(row.key.route), metricLabel(strconv.Itoa(row.key.status)), row.count)
	}
	for _, row := range errors {
		fmt.Fprintf(w, "handoffkeep_http_errors_total{route=%s,status=%s,code=%s} %d\n",
			metricLabel(row.key.route), metricLabel(strconv.Itoa(row.key.status)), metricLabel(row.key.code), row.count)
	}
	fmt.Fprintln(w, "# HELP handoffkeep_mcp_tool_calls_total MCP tools/call requests by tool name, caller service and result.")
	fmt.Fprintln(w, "# TYPE handoffkeep_mcp_tool_calls_total counter")
	for _, row := range toolCalls {
		fmt.Fprintf(w, "handoffkeep_mcp_tool_calls_total{tool=%s,agent=%s,result=%s} %d\n",
			metricLabel(row.key.tool), metricLabel(row.key.agent), metricLabel(row.key.result), row.count)
	}
	for _, row := range durations {
		route := metricLabel(row.route)
		var cumulative uint64
		for i, bucket := range requestMetricBuckets {
			cumulative += row.histogram.buckets[i]
			fmt.Fprintf(w, "handoffkeep_http_request_duration_seconds_bucket{route=%s,le=%s} %d\n",
				route, metricLabel(bucket.label), cumulative)
		}
		fmt.Fprintf(w, "handoffkeep_http_request_duration_seconds_bucket{route=%s,le=%s} %d\n", route, metricLabel("+Inf"), row.histogram.count)
		fmt.Fprintf(w, "handoffkeep_http_request_duration_seconds_sum{route=%s} %s\n",
			route, strconv.FormatFloat(row.histogram.sum, 'g', -1, 64))
		fmt.Fprintf(w, "handoffkeep_http_request_duration_seconds_count{route=%s} %d\n", route, row.histogram.count)
	}
}

type requestMetricRow struct {
	key   requestMetricKey
	count uint64
}

type errorMetricRow struct {
	key   errorMetricKey
	count uint64
}

type durationMetricRow struct {
	route     string
	histogram requestHistogram
}

type toolCallMetricRow struct {
	key   toolCallMetricKey
	count uint64
}

func (m *RequestMetrics) snapshot() ([]requestMetricRow, []errorMetricRow, []durationMetricRow, []toolCallMetricRow) {
	m.mu.Lock()
	defer m.mu.Unlock()
	requests := make([]requestMetricRow, 0, len(m.requests))
	for key, count := range m.requests {
		requests = append(requests, requestMetricRow{key: key, count: count})
	}
	errors := make([]errorMetricRow, 0, len(m.errors))
	for key, count := range m.errors {
		errors = append(errors, errorMetricRow{key: key, count: count})
	}
	durations := make([]durationMetricRow, 0, len(m.durations))
	for route, histogram := range m.durations {
		durations = append(durations, durationMetricRow{route: route, histogram: histogram})
	}
	toolCalls := make([]toolCallMetricRow, 0, len(m.toolCalls))
	for key, count := range m.toolCalls {
		toolCalls = append(toolCalls, toolCallMetricRow{key: key, count: count})
	}
	sort.Slice(requests, func(i, j int) bool {
		a, b := requests[i].key, requests[j].key
		if a.method != b.method {
			return a.method < b.method
		}
		if a.route != b.route {
			return a.route < b.route
		}
		return a.status < b.status
	})
	sort.Slice(errors, func(i, j int) bool {
		a, b := errors[i].key, errors[j].key
		if a.route != b.route {
			return a.route < b.route
		}
		if a.status != b.status {
			return a.status < b.status
		}
		return a.code < b.code
	})
	sort.Slice(durations, func(i, j int) bool {
		return durations[i].route < durations[j].route
	})
	sort.Slice(toolCalls, func(i, j int) bool {
		a, b := toolCalls[i].key, toolCalls[j].key
		if a.tool != b.tool {
			return a.tool < b.tool
		}
		if a.agent != b.agent {
			return a.agent < b.agent
		}
		return a.result < b.result
	})
	return requests, errors, durations, toolCalls
}

// metricLabel quotes a Prometheus label value using the text-format escapes.
func metricLabel(v string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(v) + `"`
}

// errorBodyValue returns the raw "error" string of a JSON error body. It
// accepts the same content type and size as apiErrorCode, but does not
// validate the code shape: the request metrics label "other" covers a
// malformed one.
func errorBodyValue(contentType string, body []byte) (string, bool) {
	if !strings.HasPrefix(contentType, "application/json") || len(body) > requestMetricBodyLimit {
		return "", false
	}
	var v struct {
		Error *string `json:"error"`
	}
	if json.Unmarshal(body, &v) != nil || v.Error == nil {
		return "", false
	}
	return *v.Error, true
}
