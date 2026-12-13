import sys
import threading
from pathlib import Path

import pytest

# The application modules live in kube-viktor/ as a flat directory (main.py does
# `from controller import Controller`), so tests need it on sys.path.
sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "kube-viktor"))


@pytest.fixture(autouse=True)
def quiet_thread_excepthook():
    """Watch threads intentionally end via BaseException; keep pytest output clean."""
    original = threading.excepthook
    threading.excepthook = lambda args: None

    yield

    threading.excepthook = original