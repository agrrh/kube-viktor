"""Shared test utilities: real k8s model factories and small fakes for external boundaries."""

from kubernetes import client


def make_pod(
    name="pod-1",
    namespace="default",
    uid=None,
    labels=None,
    phase="Running",
    annotations=None,
    memory_limit="100Mi",
    containers=None,
):
    """Build a real V1Pod mirroring what the k8s watch API delivers.

    annotations=None is passed through as-is: real Pods without annotations
    carry None there, which is exactly what production code must survive.
    """
    if labels is None:
        labels = {"kube-viktor.agrrh.com/enabled": "true"}
    if containers is None:
        containers = [
            client.V1Container(
                name="main",
                resources=client.V1ResourceRequirements(limits={"memory": memory_limit} if memory_limit else {}),
            )
        ]

    return client.V1Pod(
        metadata=client.V1ObjectMeta(
            name=name, namespace=namespace, uid=uid or f"uid-{name}", labels=labels, annotations=annotations
        ),
        status=client.V1PodStatus(phase=phase),
        spec=client.V1PodSpec(containers=containers),
    )


def prom_response(*values):
    """Build a Prometheus /api/v1/query success payload like the one in pod_metrics_analyzer comments."""
    return {
        "status": "success",
        "data": {
            "resultType": "vector",
            "result": [
                {"metric": {"namespace": "default", "pod": "pod-1"}, "value": [1655497979.83, value]}
                for value in values
            ],
        },
    }


class WatchStopped(BaseException):
    """Raised by fake watchers to end the resubscribe loop; BaseException so the
    production `except Exception` retry handler does not swallow it."""


class _FakeWatcher:
    def __init__(self, scripts, calls, done):
        self._scripts = scripts
        self._calls = calls
        self._done = done

    def stream(self, func, **kwargs):
        call_index = len(self._calls)
        self._calls.append({"func": func, "kwargs": kwargs})

        if call_index >= len(self._scripts):
            # Safety valve: never spin forever if a test forgets a terminating script.
            if self._done is not None:
                self._done.set()
            raise WatchStopped()

        events, ending = self._scripts[call_index]

        for event in events:
            yield event

        if ending is not None:
            if issubclass(ending, Exception):
                # Non-terminal: production catches it, sleeps and resubscribes,
                # so do NOT set done here.
                raise ending("fake stream failure")
            # Set only after every event has been yielded AND consumed by the
            # production loop, so tests can wait on it deterministically.
            if self._done is not None:
                self._done.set()
            raise ending()


class FakeWatchClass:
    """Stands in for kubernetes.watch.Watch.

    `scripts` is a list of (events, ending) pairs, one per stream() call:
    events are watch events to yield, ending is an exception class raised when
    the stream finishes (None = stream ends normally and production resubscribes).
    """

    def __init__(self, scripts, calls, done=None):
        self._scripts = scripts
        self._calls = calls
        self._done = done

    def __call__(self):
        return _FakeWatcher(self._scripts, self._calls, self._done)


class FakeKubeApi:
    """Records eviction/delete calls instead of talking to a cluster."""

    def __init__(self, error=None):
        self.evictions = []
        self.deletions = []
        self.error = error

    def create_namespaced_pod_eviction(self, name, namespace, body):
        if self.error:
            raise self.error
        self.evictions.append((name, namespace, body))

    def delete_namespaced_pod(self, name, namespace):
        if self.error:
            raise self.error
        self.deletions.append((name, namespace))