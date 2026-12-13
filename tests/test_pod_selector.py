import threading
import time
from types import SimpleNamespace

import pod_selector as selector_module
from helpers import FakeWatchClass, WatchStopped, make_pod
from kubernetes import client
from pod_selector import PodSelector


def fake_kube_api():
    return SimpleNamespace(list_pod_for_all_namespaces=lambda **kwargs: None)


def subscribe_and_wait(selector, scripts, monkeypatch, sleep_spy=None, selector_dict=None):
    """Subscribe with a fake watch and wait until the fake stream fully finished.

    The done event is set by the fake watcher only after all events were yielded
    and consumed by the production loop, so assertions after this are race-free.
    """
    calls = []
    done = threading.Event()

    monkeypatch.setattr(selector_module.watch, "Watch", FakeWatchClass(scripts, calls, done))

    if sleep_spy is not None:
        monkeypatch.setattr(time, "sleep", sleep_spy)

    selector.subscribe(selector_dict if selector_dict is not None else {"app": "x"})

    assert done.wait(timeout=10), "fake watch stream did not finish in time"

    return calls


def added(pod):
    return {"type": "ADDED", "object": pod}


# --- Basic state ------------------------------------------------------------


def test_no_suitable_pods_before_any_events():
    selector = PodSelector(kube_api=fake_kube_api())

    assert list(selector.get_all_suitable()) == []


def test_wait_until_ready_blocks_without_events_then_returns_immediately_when_ready(monkeypatch):
    selector = PodSelector(kube_api=fake_kube_api())

    # Nothing was ever remembered: the call must actually wait for the timeout.
    start = time.monotonic()
    selector.wait_until_ready(timeout=0.2)
    assert time.monotonic() - start >= 0.15, "wait_until_ready returned early without any events"

    subscribe_and_wait(selector, [([added(make_pod(name="ok"))], WatchStopped)], monkeypatch)

    # The event is already set: the call must not block.
    start = time.monotonic()
    selector.wait_until_ready(timeout=5)
    assert time.monotonic() - start < 0.5, "wait_until_ready blocked although the ready event is set"


# --- Event processing -------------------------------------------------------


def test_only_fully_suitable_pods_are_yielded(monkeypatch):
    selector = PodSelector(kube_api=fake_kube_api())

    suitable = make_pod(name="ok")
    unlabeled = make_pod(name="no-labels", labels={})
    not_running = make_pod(name="succeeded", phase="Succeeded")
    no_memory_limits = make_pod(name="no-limits", memory_limit=None)
    cpu_limits_only = make_pod(
        name="cpu-only",
        containers=[
            client.V1Container(name="main", resources=client.V1ResourceRequirements(limits={"cpu": "2"})),
        ],
    )

    events = [
        added(suitable),
        {"type": "MODIFIED", "object": suitable},  # re-remembering the same uid is harmless
        added(unlabeled),
        added(not_running),
        added(no_memory_limits),
        added(cpu_limits_only),
        {"type": "BOOKMARK", "object": suitable},  # unknown event type must not crash the loop
    ]
    subscribe_and_wait(selector, [(events, WatchStopped)], monkeypatch)

    assert [pod.metadata.name for pod in selector.get_all_suitable()] == ["ok"]


def test_pod_is_suitable_if_any_container_has_memory_limits(monkeypatch):
    selector = PodSelector(kube_api=fake_kube_api())
    pod = make_pod(
        name="ok",
        containers=[
            client.V1Container(name="sidecar", resources=client.V1ResourceRequirements(limits={})),
            client.V1Container(name="main", resources=client.V1ResourceRequirements(limits={"memory": "64Mi"})),
        ],
    )

    subscribe_and_wait(selector, [([added(pod)], WatchStopped)], monkeypatch)

    assert [p.metadata.name for p in selector.get_all_suitable()] == ["ok"]


def test_pod_without_containers_is_not_suitable(monkeypatch):
    selector = PodSelector(kube_api=fake_kube_api())
    pod = make_pod(name="empty", containers=[])

    subscribe_and_wait(selector, [([added(pod)], WatchStopped)], monkeypatch)

    assert list(selector.get_all_suitable()) == []


def test_delete_event_forgets_the_pod(monkeypatch):
    selector = PodSelector(kube_api=fake_kube_api())
    pod = make_pod(name="ok")

    events = [added(pod), {"type": "DELETED", "object": pod}]
    subscribe_and_wait(selector, [(events, WatchStopped)], monkeypatch)

    assert list(selector.get_all_suitable()) == []


def test_delete_event_for_unknown_pod_is_harmless(monkeypatch):
    selector = PodSelector(kube_api=fake_kube_api())
    ok_pod = make_pod(name="ok")

    events = [{"type": "DELETED", "object": make_pod(name="ghost")}, added(ok_pod)]
    subscribe_and_wait(selector, [(events, WatchStopped)], monkeypatch)

    assert [p.metadata.name for p in selector.get_all_suitable()] == ["ok"]


# --- Watch subscription mechanics -------------------------------------------


def test_subscribe_serializes_label_selector_and_passes_list_function(monkeypatch):
    marker = lambda **kwargs: None  # noqa: E731
    kube_api = SimpleNamespace(list_pod_for_all_namespaces=marker)
    selector = PodSelector(kube_api=kube_api)

    calls = subscribe_and_wait(
        selector,
        [([], WatchStopped)],
        monkeypatch,
        selector_dict={"kube-viktor.agrrh.com/enabled": "true", "tier": "db"},
    )

    assert len(calls) == 1
    assert calls[0]["func"] is marker
    # Dict insertion order is preserved when joining key=value pairs with commas.
    assert calls[0]["kwargs"] == {"label_selector": "kube-viktor.agrrh.com/enabled=true,tier=db"}


def test_empty_label_selector_serializes_to_empty_string(monkeypatch):
    selector = PodSelector(kube_api=fake_kube_api())

    calls = []
    done = threading.Event()
    monkeypatch.setattr(selector_module.watch, "Watch", FakeWatchClass([([], WatchStopped)], calls, done))
    selector.subscribe({})

    assert done.wait(timeout=10)
    assert calls[0]["kwargs"] == {"label_selector": ""}


def test_watch_resubscribes_after_stream_failure(monkeypatch):
    selector = PodSelector(kube_api=fake_kube_api())
    sleeps = []
    ok_pod = make_pod(name="ok")

    scripts = [
        ([], ConnectionError),  # first stream blows up -> production sleeps and retries
        ([added(ok_pod)], WatchStopped),  # second stream delivers events and stops
    ]
    calls = subscribe_and_wait(selector, scripts, monkeypatch, sleep_spy=sleeps.append)

    assert len(calls) == 2  # resubscribed exactly once
    assert sleeps == [PodSelector.WATCH_RETRY_DELAY]
    assert [p.metadata.name for p in selector.get_all_suitable()] == ["ok"]