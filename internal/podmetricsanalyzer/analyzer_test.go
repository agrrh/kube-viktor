package podmetricsanalyzer

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// makePod builds a Running pod with labels and a memory limit, mirroring the
// Python tests' helpers.make_pod. annotations may be nil, like real Pods
// without annotations.
func makePod(name, ns string, annotations map[string]string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   ns,
			Labels:      map[string]string{"app": "x"},
			Annotations: annotations,
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name: "main",
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceMemory: resource.MustParse("100Mi"),
						},
					},
				},
			},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

// promServer stands in for Prometheus: it replies with a canned body (and
// status) and records every incoming query parameter, so tests can assert
// both "no request was made" and "the formatted request was exactly this".
type promServer struct {
	server *httptest.Server
	body   string
	status int

	mu      sync.Mutex
	queries []string
}

func newPromServer(t *testing.T, body string) *promServer {
	t.Helper()
	return newPromServerWithStatus(t, body, http.StatusOK)
}

func newPromServerWithStatus(t *testing.T, body string, status int) *promServer {
	t.Helper()
	s := &promServer{body: body, status: status}
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.queries = append(s.queries, r.URL.Query().Get("query"))
		s.mu.Unlock()

		w.WriteHeader(s.status)
		_, _ = w.Write([]byte(s.body))
	}))
	t.Cleanup(s.server.Close)
	return s
}

func (s *promServer) address() string { return s.server.URL }

func (s *promServer) queryCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.queries)
}

func (s *promServer) lastQuery() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queries) == 0 {
		return ""
	}
	return s.queries[len(s.queries)-1]
}

// newTestLogger writes text records into buf at Debug level, so every phrase
// the analyzer logs (info, warning, error) is observable.
func newTestLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// promResponse builds a Prometheus /api/v1/query success payload carrying the
// given metric values, like the Python tests' helpers.prom_response.
func promResponse(values ...string) string {
	items := make([]string, len(values))
	for i, v := range values {
		items[i] = fmt.Sprintf(`{"metric":{"namespace":"default","pod":"pod-1"},"value":[1655497979.83,%q]}`, v)
	}
	return fmt.Sprintf(`{"status":"success","data":{"resultType":"vector","result":[%s]}}`, strings.Join(items, ","))
}

// normalizeSpaces collapses all whitespace runs into single spaces, as the
// Python tests do before comparing the default query.
func normalizeSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// --- Query formatting ------------------------------------------------------

func TestDefaultQueryFormatted(t *testing.T) {
	srv := newPromServer(t, promResponse("0.9"))
	var buf bytes.Buffer
	a := New(srv.address(), "", 0.8, nil, newTestLogger(&buf))

	assert.True(t, a.SelectForEviction(context.Background(), makePod("payload-1", "prod", nil)))

	// Whitespace-normalized literal derived from DEFAULT_PROM_QUERY by hand.
	assert.Equal(t,
		`sum( container_memory_usage_bytes{namespace="prod",pod="payload-1",container!="POD"} `+
			`/ container_spec_memory_limit_bytes ) by (namespace, pod)`,
		normalizeSpaces(srv.lastQuery()),
	)
}

func TestCustomQueryFormatted(t *testing.T) {
	srv := newPromServer(t, promResponse("0.9"))
	// PromQL braces must be escaped, like DEFAULT_PROM_QUERY does.
	a := New(srv.address(), `custom_metric{{pod="{name}",ns="{namespace}"}}`, 0.8, nil, newTestLogger(&bytes.Buffer{}))

	assert.True(t, a.SelectForEviction(context.Background(), makePod("payload-1", "prod", nil)))

	assert.Equal(t, `custom_metric{pod="payload-1",ns="prod"}`, srv.lastQuery())
}

func TestBrokenQueryMakesNoRequest(t *testing.T) {
	srv := newPromServer(t, promResponse("0.9"))
	var buf bytes.Buffer
	a := New(srv.address(), "broken{unclosed", 0.8, nil, newTestLogger(&buf))

	// The unescaped brace must fail formatting before any HTTP request.
	assert.False(t, a.SelectForEviction(context.Background(), makePod("payload-1", "prod", nil)))
	assert.Equal(t, 0, srv.queryCount())
}

func TestLoneClosingBraceMakesNoRequest(t *testing.T) {
	srv := newPromServer(t, promResponse("0.9"))
	var buf bytes.Buffer
	a := New(srv.address(), "query}", 0.8, nil, newTestLogger(&buf))

	// A lone } (not part of }}) is a format error like a stray { (Python
	// str.format: "Single '}' encountered in format string"), so no request.
	assert.False(t, a.SelectForEviction(context.Background(), makePod("payload-1", "prod", nil)))
	assert.Equal(t, 0, srv.queryCount())
	assert.Contains(t, buf.String(), "level=ERROR")
}

// --- Threshold comparison --------------------------------------------------

func TestThresholdComparison(t *testing.T) {
	tests := []struct {
		name   string
		value  string
		expect bool
	}{
		{"above threshold selects", "0.9", true},
		{"exactly at threshold does not select (strict >)", "0.8", false},
		{"below threshold does not select", "0.3", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newPromServer(t, promResponse(tt.value))
			a := New(srv.address(), "", 0.8, nil, newTestLogger(&bytes.Buffer{}))

			assert.Equal(t, tt.expect, a.SelectForEviction(context.Background(), makePod("pod-1", "prod", nil)))
		})
	}
}

func TestMultipleMetrics(t *testing.T) {
	tests := []struct {
		name   string
		values []string
		expect bool
	}{
		{"first metric over threshold selects", []string{"0.9", "0.2"}, true},
		{"all metrics below threshold do not select", []string{"0.3", "0.4"}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newPromServer(t, promResponse(tt.values...))
			a := New(srv.address(), "", 0.8, nil, newTestLogger(&bytes.Buffer{}))

			assert.Equal(t, tt.expect, a.SelectForEviction(context.Background(), makePod("pod-1", "prod", nil)))
		})
	}
}

// --- Broken Prometheus responses -------------------------------------------

func TestPromErrorStatus(t *testing.T) {
	srv := newPromServer(t, `{"status":"error","error":"timeout"}`)
	a := New(srv.address(), "", 0.8, nil, newTestLogger(&bytes.Buffer{}))

	assert.False(t, a.SelectForEviction(context.Background(), makePod("pod-1", "prod", nil)))
}

func TestConnectionError(t *testing.T) {
	// Reserve a port and release it right away: connecting must fail.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())

	var buf bytes.Buffer
	a := New("http://"+addr+"/api/v1/query", "", 0.8, nil, newTestLogger(&buf))

	assert.False(t, a.SelectForEviction(context.Background(), makePod("pod-1", "prod", nil)))
	assert.Contains(t, buf.String(), "level=ERROR")
}

func TestUnparsableBody(t *testing.T) {
	srv := newPromServer(t, `this is not JSON`)
	var buf bytes.Buffer
	a := New(srv.address(), "", 0.8, nil, newTestLogger(&buf))

	assert.False(t, a.SelectForEviction(context.Background(), makePod("pod-1", "prod", nil)))
	assert.Contains(t, buf.String(), "level=ERROR")
}

func TestEmptyResult(t *testing.T) {
	srv := newPromServer(t, `{"status":"success","data":{"resultType":"vector","result":[]}}`)
	a := New(srv.address(), "", 0.8, nil, newTestLogger(&bytes.Buffer{}))

	assert.False(t, a.SelectForEviction(context.Background(), makePod("pod-1", "prod", nil)))
}

func TestNoDataSection(t *testing.T) {
	srv := newPromServer(t, `{"status":"success"}`)
	a := New(srv.address(), "", 0.8, nil, newTestLogger(&bytes.Buffer{}))

	assert.False(t, a.SelectForEviction(context.Background(), makePod("pod-1", "prod", nil)))
}

func TestInfSkipped(t *testing.T) {
	srv := newPromServer(t, promResponse("+inf"))
	var buf bytes.Buffer
	a := New(srv.address(), "", 0.8, nil, newTestLogger(&buf))

	assert.False(t, a.SelectForEviction(context.Background(), makePod("pod-1", "prod", nil)))
	assert.Contains(t, buf.String(), "skipping")
}

func TestNegativeInfNotSkipped(t *testing.T) {
	// Review I-1: only POSITIVE infinity is special-cased (Python compared
	// value == float("+inf")). -Inf is an ordinary number whose ">" check
	// simply fails, so the later 0.9 still selects the Pod and nothing is
	// logged about +Inf.
	srv := newPromServer(t, promResponse("-Inf", "0.9"))
	var buf bytes.Buffer
	a := New(srv.address(), "", 0.8, nil, newTestLogger(&buf))

	assert.True(t, a.SelectForEviction(context.Background(), makePod("pod-1", "prod", nil)))
	assert.NotContains(t, buf.String(), "has +Inf value")
	assert.Equal(t, 1, srv.queryCount())
}

func TestNegativeInfOnly(t *testing.T) {
	// Review I-1: a lone -Inf changes nothing at the HTTP level — the request
	// is still made and the comparison fails naturally, so the Pod is not
	// selected and the «has +Inf value» phrase must never be logged.
	srv := newPromServer(t, promResponse("-Inf"))
	var buf bytes.Buffer
	a := New(srv.address(), "", 0.8, nil, newTestLogger(&buf))

	assert.False(t, a.SelectForEviction(context.Background(), makePod("pod-1", "prod", nil)))
	assert.NotContains(t, buf.String(), "has +Inf value")
	assert.Equal(t, 1, srv.queryCount())
}

func TestNaNValue(t *testing.T) {
	srv := newPromServer(t, promResponse("NaN"))
	a := New(srv.address(), "", 0.8, nil, newTestLogger(&bytes.Buffer{}))

	// NaN > threshold is false, like in Python: the Pod is not selected.
	assert.False(t, a.SelectForEviction(context.Background(), makePod("pod-1", "prod", nil)))
}

func TestNonNumericValue(t *testing.T) {
	srv := newPromServer(t, promResponse("not-a-number"))
	var buf bytes.Buffer
	a := New(srv.address(), "", 0.8, nil, newTestLogger(&buf))

	assert.False(t, a.SelectForEviction(context.Background(), makePod("pod-1", "prod", nil)))
	assert.Contains(t, buf.String(), "level=ERROR")
}

func TestMissingValueField(t *testing.T) {
	srv := newPromServer(t,
		`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"pod":"pod-1"}}]}}`)
	a := New(srv.address(), "", 0.8, nil, newTestLogger(&bytes.Buffer{}))

	assert.False(t, a.SelectForEviction(context.Background(), makePod("pod-1", "prod", nil)))
}

func TestValueWrongShape(t *testing.T) {
	// Review Focus #1: value array without the string element must not panic.
	srv := newPromServer(t,
		`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"pod":"pod-1"},"value":[1655497979.83]}]}}`)
	var buf bytes.Buffer
	a := New(srv.address(), "", 0.8, nil, newTestLogger(&buf))

	assert.False(t, a.SelectForEviction(context.Background(), makePod("pod-1", "prod", nil)))
	assert.Contains(t, buf.String(), "level=ERROR")
}

func TestHTTPStatusIgnored(t *testing.T) {
	// Like requests, the HTTP status is never checked: a 400 body is parsed
	// the same way, so an error status yields false without any error log.
	srv := newPromServerWithStatus(t, `{"status":"error"}`, http.StatusBadRequest)
	var buf bytes.Buffer
	a := New(srv.address(), "", 0.8, nil, newTestLogger(&buf))

	assert.False(t, a.SelectForEviction(context.Background(), makePod("pod-1", "prod", nil)))
	assert.NotContains(t, buf.String(), "level=ERROR")
}

// --- Query override annotation ---------------------------------------------

func TestQueryAnnotationUntrustedIgnored(t *testing.T) {
	srv := newPromServer(t, promResponse("0.5"))
	var buf bytes.Buffer
	a := New(srv.address(), "base-query", 0.8, nil, newTestLogger(&buf))
	pod := makePod("pod-1", "prod", map[string]string{
		AnnotationQueryKey: `evil{{namespace="{namespace}"}}`,
	})

	a.SelectForEviction(context.Background(), pod)

	assert.Equal(t, "base-query", srv.lastQuery())
	assert.Contains(t, buf.String(), "is not trusted to override metric query")
}

func TestQueryAnnotationTrustedUsed(t *testing.T) {
	srv := newPromServer(t, promResponse("0.5"))
	a := New(srv.address(), "base-query", 0.8, []any{"prod/pod-.*"}, newTestLogger(&bytes.Buffer{}))
	pod := makePod("pod-1", "prod", map[string]string{
		AnnotationQueryKey: `custom{{namespace="{namespace}",pod="{name}"}}`,
	})

	a.SelectForEviction(context.Background(), pod)

	assert.Equal(t, `custom{namespace="prod",pod="pod-1"}`, srv.lastQuery())
}

func TestTrustedFullMatchOnly(t *testing.T) {
	srv := newPromServer(t, promResponse("0.5"))
	a := New(srv.address(), "base-query", 0.8, []any{"prod/pod-1"}, newTestLogger(&bytes.Buffer{}))
	pod := makePod("pod-10", "prod", map[string]string{AnnotationQueryKey: "custom"})

	a.SelectForEviction(context.Background(), pod)

	// "pod-1" does not fully match "pod-10", so the annotation is ignored.
	assert.Equal(t, "base-query", srv.lastQuery())
}

func TestTrustedNoCrossNamespace(t *testing.T) {
	srv := newPromServer(t, promResponse("0.5"))
	a := New(srv.address(), "base-query", 0.8, []any{"prod/pod-1"}, newTestLogger(&bytes.Buffer{}))
	pod := makePod("pod-1", "staging", map[string]string{AnnotationQueryKey: "custom"})

	a.SelectForEviction(context.Background(), pod)

	assert.Equal(t, "base-query", srv.lastQuery())
}

func TestMalformedTrustedSkipped(t *testing.T) {
	srv := newPromServer(t, promResponse("0.5"))
	var buf bytes.Buffer
	a := New(srv.address(), "base-query", 0.8, []any{
		"no-slash",   // not in namespace/pod form
		42,           // not a string
		"[unclosed/", // invalid regex in the namespace part
	}, newTestLogger(&buf))
	pod := makePod("pod-1", "prod", map[string]string{AnnotationQueryKey: "custom"})

	a.SelectForEviction(context.Background(), pod)

	// All patterns were dropped, so nothing is trusted and the base query is used.
	assert.Equal(t, "base-query", srv.lastQuery())
	assert.Equal(t, 2, strings.Count(buf.String(), "is not in namespace/pod form, skipping"))
	assert.Equal(t, 1, strings.Count(buf.String(), "is not a valid regex, skipping"))
}

// --- Threshold override annotation -----------------------------------------

func TestThresholdAnnotationMakesSelectable(t *testing.T) {
	srv := newPromServer(t, promResponse("0.6"))
	a := New(srv.address(), "", 0.8, nil, newTestLogger(&bytes.Buffer{}))
	pod := makePod("pod-1", "prod", map[string]string{AnnotationThresholdKey: "0.5"})

	// 0.6 > 0.5 (annotation) but 0.6 < 0.8 (default): only the annotation explains the pick.
	assert.True(t, a.SelectForEviction(context.Background(), pod))
}

func TestThresholdAnnotationMakesSafe(t *testing.T) {
	srv := newPromServer(t, promResponse("0.9"))
	a := New(srv.address(), "", 0.8, nil, newTestLogger(&bytes.Buffer{}))
	pod := makePod("pod-1", "prod", map[string]string{AnnotationThresholdKey: "0.95"})

	// 0.9 > 0.8 (default) but 0.9 < 0.95 (annotation): only the annotation explains the veto.
	assert.False(t, a.SelectForEviction(context.Background(), pod))
}

func TestInvalidThresholdAnnotationFallsBack(t *testing.T) {
	srv := newPromServer(t, promResponse("0.5"))
	var buf bytes.Buffer
	a := New(srv.address(), "", 0.3, nil, newTestLogger(&buf))
	pod := makePod("pod-1", "prod", map[string]string{AnnotationThresholdKey: "not-a-float"})

	// Falls back to 0.3, so 0.5 still selects the Pod.
	assert.True(t, a.SelectForEviction(context.Background(), pod))
	assert.Contains(t, buf.String(), "level=ERROR")
}

// --- Nil safety and logs ----------------------------------------------------

func TestNilAnnotationsPod(t *testing.T) {
	// Review Focus #2: real Pods without annotations carry a nil map, which
	// must be treated as empty rather than crash the threshold check.
	tests := []struct {
		value  string
		expect bool
	}{
		{"0.9", true},
		{"0.3", false},
	}

	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			srv := newPromServer(t, promResponse(tt.value))
			a := New(srv.address(), "", 0.8, nil, newTestLogger(&bytes.Buffer{}))
			pod := makePod("pod-1", "prod", nil)
			require.Nil(t, pod.Annotations)

			assert.Equal(t, tt.expect, a.SelectForEviction(context.Background(), pod))
		})
	}
}

func TestCheckingMetricsLog(t *testing.T) {
	srv := newPromServer(t, promResponse("0.9"))
	var buf bytes.Buffer
	a := New(srv.address(), "", 0.8, nil, newTestLogger(&buf))

	a.SelectForEviction(context.Background(), makePod("pod-1", "prod", nil))

	assert.Contains(t, buf.String(), `msg="Checking metrics for Pod" pod=prod/pod-1`)
}
