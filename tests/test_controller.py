from unittest import mock

import pytest

import controller as controller_module
from controller import Controller
from helpers import make_pod
from kubernetes.config.config_exception import ConfigException


class FakeSelector:
    def __init__(self, pods):
        self._pods = pods

    def get_all_suitable(self):
        return iter(self._pods)


class FakeAnalyzer:
    """Selects pods by name, mirroring the real analyzer's truthy/falsy contract."""

    def __init__(self, names_to_select):
        self._names = set(names_to_select)

    def select_for_eviction(self, pod):
        return pod.metadata.name in self._names


class FakeEvictor:
    def __init__(self):
        self.handled = []

    def handle(self, pod):
        self.handled.append(pod)


# --- loop_body ---------------------------------------------------------------


def test_loop_body_handles_only_selected_pods_in_order():
    pods = [make_pod(name="a"), make_pod(name="b"), make_pod(name="c")]
    evictor = FakeEvictor()

    Controller().loop_body(FakeSelector(pods), FakeAnalyzer({"b", "c"}), evictor)

    assert evictor.handled == [pods[1], pods[2]]


def test_loop_body_with_no_suitable_pods_does_nothing():
    evictor = FakeEvictor()

    Controller().loop_body(FakeSelector([]), FakeAnalyzer(set()), evictor)

    assert evictor.handled == []


def test_loop_body_with_no_selected_pods_does_nothing():
    pods = [make_pod(name="a"), make_pod(name="b")]
    evictor = FakeEvictor()

    Controller().loop_body(FakeSelector(pods), FakeAnalyzer(set()), evictor)

    assert evictor.handled == []


# --- run_loop ----------------------------------------------------------------


class StopLoop(BaseException):
    """Escapes the production infinite loop via the patched time.sleep."""


@pytest.fixture
def run_loop_mocks(monkeypatch):
    """Patch every external boundary run_loop touches; returns the created mocks."""
    api_cls = mock.Mock(name="CoreV1Api")
    selector_cls = mock.Mock(name="PodSelector")
    selector_cls.return_value.get_all_suitable.return_value = []
    analyzer_cls = mock.Mock(name="PodMetricsAnalyzer")
    evictor_cls = mock.Mock(name="PodEvictor")

    monkeypatch.setattr(controller_module.client, "CoreV1Api", api_cls)
    monkeypatch.setattr(controller_module, "PodSelector", selector_cls)
    monkeypatch.setattr(controller_module, "PodMetricsAnalyzer", analyzer_cls)
    monkeypatch.setattr(controller_module, "PodEvictor", evictor_cls)

    return {
        "api_cls": api_cls,
        "selector_cls": selector_cls,
        "selector": selector_cls.return_value,
        "analyzer_cls": analyzer_cls,
        "evictor_cls": evictor_cls,
    }


def make_controller(**overrides):
    kwargs = dict(
        kubeconfig_file="/path/to/kubeconfig",
        labels_selector={"app": "x"},
        handle_action="evict",
        prom_address="http://prom.test:9090/api/v1/query",
        prom_query_threshold=0.5,
        trusted_query_overrides=["prod/pod-.*"],
    )
    kwargs.update(overrides)
    return Controller(**kwargs)


def test_run_loop_loads_components_and_runs_once(run_loop_mocks, monkeypatch):
    load_incluster = mock.Mock()
    monkeypatch.setattr(controller_module.config, "load_kube_config", mock.Mock())
    monkeypatch.setattr(controller_module.config, "load_incluster_config", load_incluster)

    make_controller().run_loop(run_once=True, loop_delay=3)

    # kubeconfig was available, so no in-cluster fallback happened.
    load_incluster.assert_not_called()

    # Components were wired from the controller settings.
    api_instance = run_loop_mocks["api_cls"].return_value
    run_loop_mocks["selector_cls"].assert_called_once_with(kube_api=api_instance)
    run_loop_mocks["analyzer_cls"].assert_called_once_with(
        prom_address="http://prom.test:9090/api/v1/query",
        prom_query=False,
        prom_query_threshold=0.5,
        trusted_query_overrides=["prod/pod-.*"],
    )
    run_loop_mocks["evictor_cls"].assert_called_once_with(kube_api=api_instance, default_action="evict")

    run_loop_mocks["selector"].subscribe.assert_called_once_with({"app": "x"})
    run_loop_mocks["selector"].wait_until_ready.assert_called_once_with(timeout=3)

    # run_once=True: exactly one loop iteration, then return.
    run_loop_mocks["selector"].get_all_suitable.assert_called_once_with()


def test_run_loop_falls_back_to_incluster_config(run_loop_mocks, monkeypatch):
    load_incluster = mock.Mock()
    monkeypatch.setattr(
        controller_module.config, "load_kube_config", mock.Mock(side_effect=ConfigException("no kubeconfig"))
    )
    monkeypatch.setattr(controller_module.config, "load_incluster_config", load_incluster)

    make_controller(kubeconfig_file="/definitely/missing").run_loop(run_once=True)

    load_incluster.assert_called_once_with()


def test_run_loop_repeats_and_sleeps_between_iterations(run_loop_mocks, monkeypatch):
    sleeps = []

    def fake_sleep(delay):
        sleeps.append(delay)
        if len(sleeps) >= 2:
            raise StopLoop()

    monkeypatch.setattr(controller_module.config, "load_kube_config", mock.Mock())
    monkeypatch.setattr(controller_module.config, "load_incluster_config", mock.Mock())
    monkeypatch.setattr(controller_module.time, "sleep", fake_sleep)

    with pytest.raises(StopLoop):
        make_controller().run_loop(run_once=False, loop_delay=7)

    assert sleeps == [7, 7]
    assert run_loop_mocks["selector"].get_all_suitable.call_count == 2