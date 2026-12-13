import logging

import pytest
from kubernetes import client

from helpers import FakeKubeApi, make_pod
from pod_evictor import PodEvictor

HANDLE_ACTION_ANNOTATION = "kube-viktor.agrrh.com/handle-action"


def pod_with_action(action, name="payload-abc", namespace="prod"):
    return make_pod(name=name, namespace=namespace, annotations={HANDLE_ACTION_ANNOTATION: action})


def test_pod_without_annotations_uses_default_action():
    # Real Pods without annotations carry annotations=None, which must not crash.
    kube_api = FakeKubeApi()
    evictor = PodEvictor(kube_api=kube_api, default_action="evict")

    evictor.handle(make_pod(name="payload-abc", namespace="prod", annotations=None))

    assert len(kube_api.evictions) == 1
    assert kube_api.deletions == []


def test_unknown_default_action_is_rejected():
    with pytest.raises(TypeError) as exc_info:
        PodEvictor(default_action="explode")

    message = str(exc_info.value)
    assert "explode" in message
    assert "log" in message and "evict" in message and "delete" in message


def test_log_action_only_reports_to_logs_and_never_touches_the_api(caplog):
    caplog.set_level(logging.INFO)
    kube_api = FakeKubeApi()
    evictor = PodEvictor(kube_api=kube_api, default_action="log")

    evictor.handle(make_pod(name="payload-abc", namespace="prod"))

    assert kube_api.evictions == []
    assert kube_api.deletions == []
    assert "LOG" in caplog.text
    assert "prod/payload-abc" in caplog.text


def test_evict_action_creates_eviction_for_the_pod():
    kube_api = FakeKubeApi()
    evictor = PodEvictor(kube_api=kube_api, default_action="evict")

    evictor.handle(make_pod(name="payload-abc", namespace="prod"))

    assert len(kube_api.evictions) == 1
    assert kube_api.deletions == []

    name, namespace, body = kube_api.evictions[0]
    assert (name, namespace) == ("payload-abc", "prod")
    assert isinstance(body, client.V1Eviction)
    assert body.metadata.name == "payload-abc"
    assert body.metadata.namespace == "prod"


def test_delete_action_deletes_the_pod():
    kube_api = FakeKubeApi()
    evictor = PodEvictor(kube_api=kube_api, default_action="log")

    evictor.handle(pod_with_action("delete"))

    assert kube_api.deletions == [("payload-abc", "prod")]
    assert kube_api.evictions == []


def test_evict_annotation_overrides_log_default():
    kube_api = FakeKubeApi()
    evictor = PodEvictor(kube_api=kube_api, default_action="log")

    evictor.handle(pod_with_action("evict"))

    assert len(kube_api.evictions) == 1
    assert kube_api.deletions == []


def test_unknown_annotation_value_falls_back_to_default_action():
    kube_api = FakeKubeApi()
    evictor = PodEvictor(kube_api=kube_api, default_action="evict")

    evictor.handle(pod_with_action("explode"))

    # Fell back to the default "evict" instead of doing nothing or raising.
    assert len(kube_api.evictions) == 1
    assert kube_api.deletions == []


def test_empty_annotation_value_falls_back_to_default_action():
    kube_api = FakeKubeApi()
    evictor = PodEvictor(kube_api=kube_api, default_action="delete")

    evictor.handle(pod_with_action(""))

    assert kube_api.deletions == [("payload-abc", "prod")]


def test_eviction_api_errors_are_logged_not_raised(caplog):
    caplog.set_level(logging.ERROR)
    kube_api = FakeKubeApi(error=client.ApiException(status=409, reason="Conflict"))
    evictor = PodEvictor(kube_api=kube_api, default_action="evict")

    evictor.handle(make_pod(name="payload-abc", namespace="prod"))

    assert "Conflict" in caplog.text


def test_delete_api_errors_are_logged_not_raised(caplog):
    caplog.set_level(logging.ERROR)
    kube_api = FakeKubeApi(error=client.ApiException(status=404, reason="Not Found"))
    evictor = PodEvictor(kube_api=kube_api, default_action="delete")

    evictor.handle(make_pod(name="payload-abc", namespace="prod"))

    assert "Not Found" in caplog.text