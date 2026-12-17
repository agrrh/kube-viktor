// Package podmetricsanalyzer queries Prometheus for a Pod's memory usage and
// decides whether the Pod exceeds the eviction threshold, mirroring the Python
// pod_metrics_analyzer module.
package podmetricsanalyzer

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

const (
	// AnnotationQueryKey overrides the Prometheus query for trusted Pods.
	AnnotationQueryKey = "kube-viktor.agrrh.com/metric-query"
	// AnnotationThresholdKey overrides the eviction threshold for a Pod.
	AnnotationThresholdKey = "kube-viktor.agrrh.com/metric-threshold"
)

// defaultQuery is the built-in PromQL template. PromQL braces are escaped as
// {{ }} so that {name}/{namespace} substitution stays unambiguous, exactly
// like the Python original.
const defaultQuery = `
        sum(
            container_memory_usage_bytes{{namespace="{namespace}",pod="{name}",container!="POD"}}
            /
            container_spec_memory_limit_bytes
        ) by (namespace, pod)
    `

// Analyzer queries Prometheus for Pod memory usage ratios and selects Pods
// whose usage exceeds the threshold.
type Analyzer struct {
	address   string
	query     string
	threshold float64
	trusted   []trustedPattern
	log       *slog.Logger
}

// trustedPattern is a compiled namespace/pod regex pair. Both regexps are
// anchored (\A(?:...)\z), so matching has Python fullmatch semantics.
type trustedPattern struct {
	namespace *regexp.Regexp
	pod       *regexp.Regexp
}

// New builds an Analyzer. An empty query falls back to the built-in default.
// trustedOverrides holds "namespace-regex/pod-regex" strings (the JSON-parsed
// APP_TRUSTED_QUERY_OVERRIDES, as []any); malformed elements are logged and
// skipped rather than fatal.
func New(address, query string, threshold float64, trustedOverrides []any, log *slog.Logger) *Analyzer {
	if query == "" {
		query = defaultQuery
	}

	a := &Analyzer{
		address:   address,
		query:     query,
		threshold: threshold,
		trusted:   parseTrustedOverrides(trustedOverrides, log),
		log:       log,
	}

	log.Info("Prometheus address is", "address", address)
	log.Info("Prometheus query is", "query", query)
	log.Info("Prometheus threshold is", "threshold", threshold)
	log.Info("Trusted query override patterns are", "patterns", trustedOverrides)

	return a
}

// parseTrustedOverrides compiles "namespace-regex/pod-regex" patterns, split
// at the first "/". Elements that are not strings, lack a "/" or fail to
// compile are logged and skipped, mirroring the Python constructor.
func parseTrustedOverrides(overrides []any, log *slog.Logger) []trustedPattern {
	var patterns []trustedPattern

	for _, raw := range overrides {
		pattern, ok := raw.(string)
		if !ok || !strings.Contains(pattern, "/") {
			log.Error("Trusted query override pattern is not in namespace/pod form, skipping", "pattern", raw)
			continue
		}

		namespacePattern, podPattern, _ := strings.Cut(pattern, "/")

		nsRe, err := regexp.Compile(`\A(?:` + namespacePattern + `)\z`)
		if err != nil {
			log.Error("Trusted query override pattern is not a valid regex, skipping", "pattern", pattern, "error", err)
			continue
		}

		podRe, err := regexp.Compile(`\A(?:` + podPattern + `)\z`)
		if err != nil {
			log.Error("Trusted query override pattern is not a valid regex, skipping", "pattern", pattern, "error", err)
			continue
		}

		patterns = append(patterns, trustedPattern{namespace: nsRe, pod: podRe})
	}

	return patterns
}

// isTrusted reports whether any trusted pattern fully matches the Pod's
// namespace and name.
func (a *Analyzer) isTrusted(pod *corev1.Pod) bool {
	for _, p := range a.trusted {
		if p.namespace.MatchString(pod.Namespace) && p.pod.MatchString(pod.Name) {
			return true
		}
	}
	return false
}

// podRef renders a Pod as "namespace/name" for log attributes.
func podRef(pod *corev1.Pod) string { return pod.Namespace + "/" + pod.Name }

// selectQuery picks the PromQL template for the Pod: the query annotation is
// honored only for trusted Pods, otherwise the configured query is used and a
// warning is logged. Reading a nil annotation map is safe in Go.
func (a *Analyzer) selectQuery(pod *corev1.Pod) string {
	override := pod.Annotations[AnnotationQueryKey]
	if override == "" {
		return a.query
	}

	if !a.isTrusted(pod) {
		a.log.Warn("Pod is not trusted to override metric query, ignoring annotation",
			"pod", podRef(pod), "annotation", AnnotationQueryKey)
		return a.query
	}

	a.log.Info("Annotation overrides metric query", "query", override)
	return override
}

// thresholdFor resolves the effective threshold for the Pod: the threshold
// annotation if it parses, otherwise the configured default (with an error
// log, mirroring the Python fallback).
func (a *Analyzer) thresholdFor(pod *corev1.Pod) float64 {
	override := pod.Annotations[AnnotationThresholdKey]
	if override == "" {
		return a.threshold
	}

	value, err := strconv.ParseFloat(override, 64)
	if err != nil {
		a.log.Error("Invalid metric threshold annotation, falling back to default",
			"annotation", override, "error", err)
		return a.threshold
	}

	a.log.Info("Annotation overrides metric threshold", "default", a.threshold, "threshold", value)
	return value
}

// formatQuery substitutes {name} and {namespace} into a PromQL template and
// unescapes {{ and }} as literal braces, mirroring Python str.format for the
// forms the analyzer supports. Any other single { or } is an error (Python
// raises "Single '{'/'\}' encountered in format string"); callers must not
// issue the HTTP request in that case.
func formatQuery(tmpl, name, namespace string) (string, error) {
	var b strings.Builder

	for i := 0; i < len(tmpl); {
		switch {
		case strings.HasPrefix(tmpl[i:], "{{"):
			b.WriteByte('{')
			i += 2
		case strings.HasPrefix(tmpl[i:], "}}"):
			b.WriteByte('}')
			i += 2
		case strings.HasPrefix(tmpl[i:], "{name}"):
			b.WriteString(name)
			i += len("{name}")
		case strings.HasPrefix(tmpl[i:], "{namespace}"):
			b.WriteString(namespace)
			i += len("{namespace}")
		case tmpl[i] == '{' || tmpl[i] == '}':
			return "", fmt.Errorf("unexpected brace syntax at offset %d in query template", i)
		default:
			b.WriteByte(tmpl[i])
			i++
		}
	}

	return b.String(), nil
}

// SelectForEviction reports whether the Pod should be acted upon: its memory
// usage ratio, as reported by Prometheus, exceeds the threshold (annotation
// override or configured default). Any failure to obtain a usable metric
// leaves the Pod alone, mirroring the Python original.
func (a *Analyzer) SelectForEviction(ctx context.Context, pod *corev1.Pod) bool {
	a.log.Info("Checking metrics for Pod", "pod", podRef(pod))

	formatted, err := formatQuery(a.selectQuery(pod), pod.Name, pod.Namespace)
	if err != nil {
		a.log.Error("Failed to format metric query, skipping Pod", "error", err)
		return false
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.address, nil)
	if err != nil {
		a.log.Error("Failed to create Prometheus request", "error", err)
		return false
	}
	req.URL.RawQuery = url.Values{"query": {formatted}}.Encode()

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		a.log.Error("Failed to query Prometheus", "error", err)
		return false
	}
	defer resp.Body.Close()

	// The HTTP status is deliberately ignored, like requests' response.json()
	// in the Python original: even 4xx bodies are parsed the same way.
	var body promResponsePayload
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		a.log.Error("Failed to decode Prometheus response", "error", err)
		return false
	}

	if body.Status != "success" || body.Data == nil {
		return false
	}

	threshold := a.thresholdFor(pod)

	for _, metric := range body.Data.Result {
		value, err := metricValue(metric)
		if err != nil {
			a.log.Error("Failed to parse Prometheus metric value", "error", err)
			return false
		}

		a.log.Debug("Metric value", "value", value)

		// Only POSITIVE infinity is special-cased, like the Python original's
		// value == float("+inf") check: -Inf falls through to the plain
		// comparison below.
		if math.IsInf(value, 1) {
			a.log.Info("Pod has +Inf value, skipping", "pod", podRef(pod))
			return false
		}

		if value > threshold {
			a.log.Warn("Pod exceeds threshold", "pod", podRef(pod), "value", value, "threshold", threshold)
			return true
		}

		a.log.Debug("Pod does not exceed threshold", "pod", podRef(pod), "value", value, "threshold", threshold)
	}

	return false
}

// metricValue extracts the float usage ratio of a Prometheus vector metric.
// The value field is a [timestamp, "string"] pair; any other shape is an
// error, never a panic.
func metricValue(metric promMetric) (float64, error) {
	if len(metric.Value) != 2 {
		return 0, fmt.Errorf("metric value has unexpected shape: got %d element(s), want [timestamp, value]",
			len(metric.Value))
	}

	var raw string
	if err := json.Unmarshal(metric.Value[1], &raw); err != nil {
		return 0, fmt.Errorf("metric value is not a string: %w", err)
	}

	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0, fmt.Errorf("metric value %q is not a number: %w", raw, err)
	}

	return value, nil
}

// promResponsePayload is the subset of the Prometheus /api/v1/query reply the
// analyzer needs.
type promResponsePayload struct {
	Status string    `json:"status"`
	Data   *promData `json:"data"`
}

type promData struct {
	ResultType string       `json:"resultType"`
	Result     []promMetric `json:"result"`
}

type promMetric struct {
	Metric map[string]string `json:"metric"`
	Value  []json.RawMessage `json:"value"`
}
