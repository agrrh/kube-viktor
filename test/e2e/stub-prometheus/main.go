// Command stub-prometheus is a minimal Prometheus query endpoint for the
// kube-viktor end-to-end tests. It answers every query with a configured
// memory usage ratio — per Pod name when STUB_VALUES provides one, the
// STUB_DEFAULT otherwise — so the controller's threshold and action logic can
// be exercised end to end without a real Prometheus.
package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"time"
)

const (
	defaultValueEnv = "STUB_DEFAULT"
	valuesEnv       = "STUB_VALUES"
	defaultValue    = "0.0"
	defaultValues   = "{}"
	listenAddr      = ":9090"
)

var (
	podRe       = regexp.MustCompile(`pod="([^"]+)"`)
	namespaceRe = regexp.MustCompile(`namespace="([^"]+)"`)
)

func main() {
	def := os.Getenv(defaultValueEnv)
	if def == "" {
		def = defaultValue
	}
	valuesJSON := os.Getenv(valuesEnv)
	if valuesJSON == "" {
		valuesJSON = defaultValues
	}

	values, err := validateConfig(def, valuesJSON)
	if err != nil {
		slog.Error("invalid stub configuration", "error", err)
		os.Exit(1)
	}

	slog.Info("stub-prometheus listening", "addr", listenAddr, "default", def, "overrides", len(values))
	if err := http.ListenAndServe(listenAddr, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handleQuery(w, r, def, values)
	})); err != nil {
		slog.Error("server failed", "error", err)
		os.Exit(1)
	}
}

// podNameFromQuery extracts the Pod name from a PromQL query of the shape the
// controller's templates produce (pod="<name>"). It returns an empty string
// when the query carries no such selector.
func podNameFromQuery(query string) string {
	if m := podRe.FindStringSubmatch(query); m != nil {
		return m[1]
	}
	return ""
}

// namespaceFromQuery extracts the namespace the same way podNameFromQuery
// extracts the Pod name; empty string when absent.
func namespaceFromQuery(query string) string {
	if m := namespaceRe.FindStringSubmatch(query); m != nil {
		return m[1]
	}
	return ""
}

// validateConfig checks that the default value and every per-Pod value parse
// as floats, and decodes the per-Pod JSON map.
func validateConfig(def, valuesJSON string) (map[string]string, error) {
	if _, err := strconv.ParseFloat(def, 64); err != nil {
		return nil, fmt.Errorf("%s: %q is not a float: %w", defaultValueEnv, def, err)
	}

	values := map[string]string{}
	if err := json.Unmarshal([]byte(valuesJSON), &values); err != nil {
		return nil, fmt.Errorf("%s: invalid JSON: %w", valuesEnv, err)
	}
	for pod, value := range values {
		if _, err := strconv.ParseFloat(value, 64); err != nil {
			return nil, fmt.Errorf("%s: value for %q is not a float: %w", valuesEnv, pod, err)
		}
	}

	return values, nil
}

// handleQuery answers any request with a single vector sample for the Pod
// named in the query. The HTTP status is deliberately not modeled: the
// controller ignores it, like the Prometheus client it mirrors.
func handleQuery(w http.ResponseWriter, r *http.Request, def string, values map[string]string) {
	query := r.URL.Query().Get("query")
	pod := podNameFromQuery(query)
	namespace := namespaceFromQuery(query)

	slog.Info("query received", "method", r.Method, "path", r.URL.Path, "query", query)

	value, ok := values[pod]
	if !ok {
		value = def
	}

	payload := queryResponse{
		Status: "success",
		Data: queryData{
			ResultType: "vector",
			Result: []queryMetric{{
				Metric: map[string]string{"namespace": namespace, "pod": pod, "container": ""},
				Value:  []any{time.Now().Unix(), value},
			}},
		},
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		slog.Error("encode response", "error", err)
	}
}

type queryResponse struct {
	Status string    `json:"status"`
	Data   queryData `json:"data"`
}

type queryData struct {
	ResultType string        `json:"resultType"`
	Result     []queryMetric `json:"result"`
}

type queryMetric struct {
	Metric map[string]string `json:"metric"`
	Value  []any             `json:"value"`
}
