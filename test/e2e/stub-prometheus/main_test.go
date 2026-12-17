package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// queryFor builds a PromQL-ish query string carrying the pod name in the same
// shape the controller's templates produce: pod="<name>".
func queryFor(pod string) string {
	return `sum(container_memory_usage_bytes{namespace="ns1",pod="` + pod + `",container!="POD"} / container_spec_memory_limit_bytes) by (namespace, pod)`
}

func TestPodNameFromQuery(t *testing.T) {
	if got := podNameFromQuery(queryFor("pod-1")); got != "pod-1" {
		t.Errorf("podNameFromQuery = %q, want %q", got, "pod-1")
	}
	if got := podNameFromQuery(`up`); got != "" {
		t.Errorf("podNameFromQuery without pod selector = %q, want empty string", got)
	}
}

type stubResponse struct {
	Status string `json:"status"`
	Data   struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Metric map[string]string `json:"metric"`
			Value  []json.RawMessage `json:"value"`
		} `json:"result"`
	} `json:"data"`
}

func doQuery(t *testing.T, def string, values map[string]string, query string) stubResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/query?query="+url.QueryEscape(query), nil)
	rec := httptest.NewRecorder()
	handleQuery(rec, req, def, values)

	var resp stubResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return resp
}

func resultValue(t *testing.T, resp stubResponse) string {
	t.Helper()
	if resp.Status != "success" {
		t.Fatalf("status = %q, want %q", resp.Status, "success")
	}
	if resp.Data.ResultType != "vector" {
		t.Errorf("resultType = %q, want %q", resp.Data.ResultType, "vector")
	}
	if len(resp.Data.Result) != 1 {
		t.Fatalf("result has %d elements, want 1", len(resp.Data.Result))
	}
	m := resp.Data.Result[0]
	if len(m.Value) != 2 {
		t.Fatalf("value has %d elements, want 2", len(m.Value))
	}
	var raw string
	if err := json.Unmarshal(m.Value[1], &raw); err != nil {
		t.Fatalf("value[1] is not a JSON string: %v", err)
	}
	return raw
}

func TestHandlerDefault(t *testing.T) {
	resp := doQuery(t, "0.95", map[string]string{}, queryFor("x"))
	if got := resultValue(t, resp); got != "0.95" {
		t.Errorf("value = %q, want %q", got, "0.95")
	}
	m := resp.Data.Result[0].Metric
	if m["pod"] != "x" {
		t.Errorf("metric.pod = %q, want %q", m["pod"], "x")
	}
	if m["namespace"] != "ns1" {
		t.Errorf("metric.namespace = %q, want %q", m["namespace"], "ns1")
	}
}

func TestHandlerPerPodOverride(t *testing.T) {
	values := map[string]string{"y": "0.1"}

	resp := doQuery(t, "0.95", values, queryFor("y"))
	if got := resultValue(t, resp); got != "0.1" {
		t.Errorf("pod y value = %q, want %q", got, "0.1")
	}

	resp = doQuery(t, "0.95", values, queryFor("x"))
	if got := resultValue(t, resp); got != "0.95" {
		t.Errorf("pod x value = %q, want %q", got, "0.95")
	}
}

func TestValidateConfigInvalid(t *testing.T) {
	cases := []struct {
		name   string
		def    string
		values string
	}{
		{"default not a float", "abc", "{}"},
		{"values not JSON", "0.0", "not-json"},
		{"values entry not a float", "0.0", `{"a":"xyz"}`},
	}
	for _, c := range cases {
		if _, err := validateConfig(c.def, c.values); err == nil {
			t.Errorf("validateConfig(%q, %q) = nil error, want error (%s)", c.def, c.values, c.name)
		}
	}

	if _, err := validateConfig("0.95", `{"a":"0.1"}`); err != nil {
		t.Errorf("validateConfig with valid config = %v, want nil", err)
	}
}
