"""T-058: the flavour registers the ``iowap.node_ui`` entry point.

Framework-side contract (nodes.common.node_utils.maybe_start_node_ui)
resolves the UI through this group — the registration must be present on
the INSTALLED package metadata, independent of the framework wheel.
"""

from __future__ import annotations

import importlib.metadata


def test_node_ui_entry_point_registered():
    eps = importlib.metadata.entry_points(group="iowap.node_ui")
    names = {ep.name for ep in eps}
    assert "default" in names, f"iowap.node_ui entry point missing: {names}"
    ep = next(ep for ep in eps if ep.name == "default")
    assert ep.value.startswith("iowap_node_mcp.onboarding"), ep.value
    module = ep.load()  # the UI module must be importable standalone
    for attr in ("start_dashboard", "shutdown"):
        assert hasattr(module, attr), attr


def test_ui_module_imports_standalone(monkeypatch):
    """The flavour UI module is importable as its own module (fresh, not the
    framework's former home) — with the framework wheel installed its
    ``nodes.common`` imports resolve normally."""
    import iowap_node_mcp.onboarding as onboarding

    assert callable(onboarding.start_dashboard)
    assert callable(onboarding.shutdown)
