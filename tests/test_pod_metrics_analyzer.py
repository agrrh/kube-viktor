import pytest
import requests

import pod_metrics_analyzer as analyzer_module
from helpers import make_pod, prom_response
from pod_metrics_analyzer import PodMetricsAnalyzer

QUERY_ANNOTATION = "kube-viktor.agrrh.com/metric-query"
THRESHOLD_ANNOTATION = "kube-viktor.agrrh.com/metric-threshold"

PROM_ADDRESS = "http://prom.test:9090/api/v1/query"


class FakeResponse:
    def __init__(self, payload, json_error=None):
        self._payload = payload
        self._json_error = json_error

    def json(self):
        if self._json_error:
            raise self._json_error
        return self._payload


class RequestRecorder:
    """Stands in for requests.get: records calls, replays canned payloads or raises."""

    def __init__(self, payload=None, call_error=None, json_error=None):
        self.calls = []
        self._payload = payload
        self._call_error = call_error
        self._json_error = json_error

    def __call__(self, url, params=None, **kwargs):
        self.calls.append((url, params))

        if self._call_error:
            raise self._call_error

        return FakeResponse(self._payload, json_error=self._json_error)

    @property
    def last_query(self):
        _, params = self.calls[-1]
        return params["query"]


@pytest.fixture
def install_requests(monkeypatch):
    def _install(**kwargs):
        recorder = RequestRecorder(**kwargs)
        monkeypatch.setattr(analyzer_module.requests, "get", recorder)
        return recorder

    return _install


# --- Query construction ---------------------------------------------------


def test_default_query_is_formatted_with_pod_identity(install_requests):
    recorder = install_requests(payload=prom_response("0.5"))
    analyzer = PodMetricsAnalyzer(prom_address=PROM_ADDRESS)

    analyzer.select_for_eviction(make_pod(name="payload-1", namespace="prod"))

    url, _ = recorder.calls[0]
    assert url == PROM_ADDRESS
    # Whitespace-normalized literal derived from DEFAULT_PROM_QUERY by hand.
    assert " ".join(recorder.last_query.split()) == (
        'sum( container_memory_usage_bytes{namespace="prod",pod="payload-1",container!="POD"} '
        "/ container_spec_memory_limit_bytes ) by (namespace, pod)"
    )


def test_custom_prom_query_is_formatted_the_same_way(install_requests):
    recorder = install_requests(payload=prom_response("0.5"))
    # PromQL braces must be escaped for str.format, like DEFAULT_PROM_QUERY does.
    analyzer = PodMetricsAnalyzer(prom_query='custom_metric{{pod="{name}",ns="{namespace}"}}')

    analyzer.select_for_eviction(make_pod(name="payload-1", namespace="prod"))

    assert recorder.last_query == 'custom_metric{pod="payload-1",ns="prod"}'


def test_broken_query_formatting_selects_nothing(install_requests):
    recorder = install_requests(payload=prom_response("0.5"))
    analyzer = PodMetricsAnalyzer(prom_query="broken{unclosed")

    # str.format raises on the unescaped brace; the guard must swallow it.
    assert analyzer.select_for_eviction(make_pod()) is False
    assert recorder.calls == []


# --- Threshold comparison --------------------------------------------------


def test_pod_without_annotations_still_compares_against_default_threshold(install_requests):
    # Real Pods without annotations carry annotations=None, which must not crash
    # the threshold check.
    install_requests(payload=prom_response("0.9"))
    analyzer = PodMetricsAnalyzer(prom_query_threshold=0.8)

    assert analyzer.select_for_eviction(make_pod(annotations=None)) is not None


def test_usage_above_threshold_selects_the_pod(install_requests):
    install_requests(payload=prom_response("0.9"))
    analyzer = PodMetricsAnalyzer(prom_query_threshold=0.8)
    pod = make_pod()

    assert analyzer.select_for_eviction(pod) is pod


def test_usage_at_threshold_selects_nothing(install_requests):
    # Comparison is strict: exactly at the threshold is not enough.
    install_requests(payload=prom_response("0.8"))
    analyzer = PodMetricsAnalyzer(prom_query_threshold=0.8)

    assert analyzer.select_for_eviction(make_pod()) is None


def test_usage_below_threshold_selects_nothing(install_requests):
    install_requests(payload=prom_response("0.3"))
    analyzer = PodMetricsAnalyzer(prom_query_threshold=0.8)

    assert analyzer.select_for_eviction(make_pod()) is None


def test_first_metric_over_threshold_selects_pod_even_if_later_ones_are_low(install_requests):
    install_requests(payload=prom_response("0.9", "0.2"))
    analyzer = PodMetricsAnalyzer(prom_query_threshold=0.8)
    pod = make_pod()

    assert analyzer.select_for_eviction(pod) is pod


def test_all_metrics_below_threshold_select_nothing(install_requests):
    install_requests(payload=prom_response("0.3", "0.4"))
    analyzer = PodMetricsAnalyzer(prom_query_threshold=0.8)

    assert analyzer.select_for_eviction(make_pod()) is None


# --- Broken Prometheus responses -------------------------------------------


def test_prometheus_error_status_selects_nothing(install_requests):
    install_requests(payload={"status": "error", "error": "timeout"})
    analyzer = PodMetricsAnalyzer()

    assert analyzer.select_for_eviction(make_pod()) is False


def test_prometheus_connection_error_selects_nothing(install_requests):
    install_requests(call_error=requests.ConnectionError("connection refused"))
    analyzer = PodMetricsAnalyzer()

    assert analyzer.select_for_eviction(make_pod()) is False


def test_unparsable_prometheus_response_selects_nothing(install_requests):
    install_requests(payload=None, json_error=ValueError("not JSON"))
    analyzer = PodMetricsAnalyzer()

    assert analyzer.select_for_eviction(make_pod()) is False


def test_success_without_result_set_selects_nothing(install_requests):
    install_requests(payload=prom_response())  # result: []
    analyzer = PodMetricsAnalyzer()

    assert analyzer.select_for_eviction(make_pod()) is None


def test_success_without_data_section_selects_nothing(install_requests):
    install_requests(payload={"status": "success"})
    analyzer = PodMetricsAnalyzer()

    assert analyzer.select_for_eviction(make_pod()) is None


def test_infinite_metric_value_is_skipped(install_requests):
    install_requests(payload=prom_response("+inf"))
    analyzer = PodMetricsAnalyzer()

    assert analyzer.select_for_eviction(make_pod()) is False


def test_non_numeric_metric_value_selects_nothing(install_requests):
    install_requests(payload=prom_response("not-a-number"))
    analyzer = PodMetricsAnalyzer()

    assert analyzer.select_for_eviction(make_pod()) is False


def test_metric_without_value_field_selects_nothing(install_requests):
    install_requests(
        payload={"status": "success", "data": {"resultType": "vector", "result": [{"metric": {"pod": "pod-1"}}]}}
    )
    analyzer = PodMetricsAnalyzer()

    assert analyzer.select_for_eviction(make_pod()) is False


# --- Query override annotation ---------------------------------------------


def test_query_annotation_is_ignored_for_untrusted_pod(install_requests):
    recorder = install_requests(payload=prom_response("0.5"))
    analyzer = PodMetricsAnalyzer(prom_query="base-query")
    pod = make_pod(annotations={QUERY_ANNOTATION: 'evil{{namespace="{namespace}"}}'})

    analyzer.select_for_eviction(pod)

    assert recorder.last_query == "base-query"


def test_query_annotation_is_used_for_trusted_pod(install_requests):
    recorder = install_requests(payload=prom_response("0.5"))
    analyzer = PodMetricsAnalyzer(prom_query="base-query", trusted_query_overrides=["prod/pod-.*"])
    pod = make_pod(
        name="pod-1",
        namespace="prod",
        annotations={QUERY_ANNOTATION: 'custom{{namespace="{namespace}",pod="{name}"}}'},
    )

    analyzer.select_for_eviction(pod)

    assert recorder.last_query == 'custom{namespace="prod",pod="pod-1"}'


def test_trusted_pattern_must_match_pod_name_fully(install_requests):
    recorder = install_requests(payload=prom_response("0.5"))
    analyzer = PodMetricsAnalyzer(prom_query="base-query", trusted_query_overrides=["prod/pod-1"])
    pod = make_pod(name="pod-10", namespace="prod", annotations={QUERY_ANNOTATION: "custom"})

    analyzer.select_for_eviction(pod)

    # "pod-1" does not fully match "pod-10", so the annotation must be ignored.
    assert recorder.last_query == "base-query"


def test_trusted_pattern_does_not_leak_across_namespaces(install_requests):
    recorder = install_requests(payload=prom_response("0.5"))
    analyzer = PodMetricsAnalyzer(prom_query="base-query", trusted_query_overrides=["prod/pod-1"])
    pod = make_pod(name="pod-1", namespace="staging", annotations={QUERY_ANNOTATION: "custom"})

    analyzer.select_for_eviction(pod)

    assert recorder.last_query == "base-query"


def test_malformed_trusted_patterns_are_skipped(install_requests):
    recorder = install_requests(payload=prom_response("0.5"))
    analyzer = PodMetricsAnalyzer(
        prom_query="base-query",
        trusted_query_overrides=[
            "no-slash-pattern",  # not in namespace/pod form
            42,  # not a string
            "[unclosed/",  # invalid regex in the namespace part
        ],
    )
    pod = make_pod(name="pod-1", namespace="prod", annotations={QUERY_ANNOTATION: "custom"})

    analyzer.select_for_eviction(pod)

    # All patterns were dropped, so nothing is trusted and the annotation is ignored.
    assert recorder.last_query == "base-query"


# --- Threshold override annotation -----------------------------------------


def test_threshold_annotation_can_make_pod_selectable(install_requests):
    install_requests(payload=prom_response("0.6"))
    analyzer = PodMetricsAnalyzer(prom_query_threshold=0.8)
    pod = make_pod(annotations={THRESHOLD_ANNOTATION: "0.5"})

    # 0.6 > 0.5 (annotation) but 0.6 < 0.8 (default): only the annotation explains the pick.
    assert analyzer.select_for_eviction(pod) is pod


def test_threshold_annotation_can_make_pod_safe(install_requests):
    install_requests(payload=prom_response("0.9"))
    analyzer = PodMetricsAnalyzer(prom_query_threshold=0.8)
    pod = make_pod(annotations={THRESHOLD_ANNOTATION: "0.95"})

    # 0.9 > 0.8 (default) but 0.9 < 0.95 (annotation): only the annotation explains the veto.
    assert analyzer.select_for_eviction(pod) is None


def test_invalid_threshold_annotation_falls_back_to_configured_default(install_requests):
    install_requests(payload=prom_response("0.5"))
    analyzer = PodMetricsAnalyzer(prom_query_threshold=0.3)
    pod = make_pod(annotations={THRESHOLD_ANNOTATION: "not-a-float"})

    # Falls back to 0.3, so 0.5 still selects the pod.
    assert analyzer.select_for_eviction(pod) is pod