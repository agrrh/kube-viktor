import logging
import runpy
import sys
import types
from pathlib import Path

import pytest

MAIN_PY = Path(__file__).resolve().parent.parent / "kube-viktor" / "main.py"

APP_ENV_KEYS = [
    "APP_RUN_ONCE",
    "APP_LOOP_DELAY",
    "APP_KUBECONFIG_FILE",
    "APP_LABELS_SELECTOR",
    "APP_HANDLE_ACTION",
    "APP_PROM_ADDRESS",
    "APP_PROM_QUERY",
    "APP_PROM_QUERY_THRESHOLD",
    "APP_TRUSTED_QUERY_OVERRIDES",
    "APP_LOG_VERBOSE",
    "APP_LOG_DEBUG",
]


def run_main(monkeypatch, env=None):
    """Execute kube-viktor/main.py as __main__ with a stubbed Controller and given env."""
    calls = {}

    class RecordedController:
        def __init__(self, **kwargs):
            calls["init"] = kwargs

        def run_loop(self, run_once=False, loop_delay=15):
            calls["run_loop"] = {"run_once": run_once, "loop_delay": loop_delay}

    fake_module = types.ModuleType("controller")
    fake_module.Controller = RecordedController
    monkeypatch.setitem(sys.modules, "controller", fake_module)

    for key in APP_ENV_KEYS:
        monkeypatch.delenv(key, raising=False)
    for key, value in (env or {}).items():
        monkeypatch.setenv(key, value)

    runpy.run_path(str(MAIN_PY), run_name="__main__")

    return calls


def test_main_uses_documented_defaults(monkeypatch):
    calls = run_main(monkeypatch)

    assert calls["init"] == {
        "kubeconfig_file": "",
        "labels_selector": {},
        "handle_action": "log",
        "prom_address": "http://prometheus.metrics.svc:9090/api/v1/query",
        "prom_query": False,
        "prom_query_threshold": 0.8,
        "trusted_query_overrides": [],
    }
    assert calls["run_loop"] == {"run_once": False, "loop_delay": 15}


def test_main_passes_env_settings_to_controller(monkeypatch):
    calls = run_main(
        monkeypatch,
        env={
            "APP_RUN_ONCE": "yes",
            "APP_LOOP_DELAY": "7",
            "APP_KUBECONFIG_FILE": "/home/user/.kube/config",
            "APP_LABELS_SELECTOR": '{"kube-viktor.agrrh.com/enabled": "true"}',
            "APP_HANDLE_ACTION": "evict",
            "APP_PROM_ADDRESS": "http://prom.test:9090/api/v1/query",
            "APP_PROM_QUERY": 'sum(usage{{pod="{name}"}})',
            "APP_PROM_QUERY_THRESHOLD": "0.5",
            "APP_TRUSTED_QUERY_OVERRIDES": '["prod/pod-.*"]',
        },
    )

    assert calls["init"] == {
        "kubeconfig_file": "/home/user/.kube/config",
        "labels_selector": {"kube-viktor.agrrh.com/enabled": "true"},
        "handle_action": "evict",
        "prom_address": "http://prom.test:9090/api/v1/query",
        "prom_query": 'sum(usage{{pod="{name}"}})',
        "prom_query_threshold": 0.5,
        "trusted_query_overrides": ["prod/pod-.*"],
    }
    assert calls["run_loop"] == {"run_once": True, "loop_delay": 7}


@pytest.mark.parametrize(
    "raw,expected",
    [
        ("yes", True),
        ("YES", True),  # case-insensitive
        ("1", True),
        ("true", True),
        ("True", True),
        ("on", True),
        ("no", False),
        ("false", False),
        ("0", False),
        ("", False),
        ("mayber", False),
    ],
)
def test_main_parses_run_once_against_truthy_values(monkeypatch, raw, expected):
    calls = run_main(monkeypatch, env={"APP_RUN_ONCE": raw})

    assert calls["run_loop"]["run_once"] is expected


@pytest.mark.parametrize(
    "env,expected_level",
    [
        ({}, logging.WARNING),
        ({"APP_LOG_VERBOSE": "1"}, logging.INFO),
        ({"APP_LOG_DEBUG": "1"}, logging.DEBUG),
    ],
)
def test_main_sets_log_level_from_env(monkeypatch, env, expected_level):
    recorded = []
    monkeypatch.setattr(logging, "basicConfig", lambda **kwargs: recorded.append(kwargs))

    run_main(monkeypatch, env=env)

    assert recorded == [{"level": expected_level}]