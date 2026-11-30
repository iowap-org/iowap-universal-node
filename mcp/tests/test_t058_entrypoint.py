"""T-058: the flavour registers the ``iowap.node_ui`` entry point.

Framework-side contract (nodes.common.node_utils.maybe_start_node_ui)
resolves the UI through this group — the registration must be present on
the INSTALLED package metadata, checked WITHOUT loading the module (the
UI module imports the framework at module level, so ``ep.load()`` only
works with iowap-node installed — guarded separately).
"""

from __future__ import annotations

import importlib.metadata

import pytest


def test_node_ui_entry_point_registered():
    """Registration-only proof — package metadata, no module load."""
    eps = importlib.metadata.entry_points(group="iowap.node_ui")
    names = {ep.name for ep in eps}
    assert "default" in names, f"iowap.node_ui entry point missing: {names}"
    ep = next(ep for ep in eps if ep.name == "default")
    assert ep.value == "iowap_node_mcp.onboarding", ep.value


def test_ui_module_imports_with_framework():
    """The UI module loads (fresh import path, not the framework's former
    home) once the framework wheel is installed — module-level
    ``nodes.common`` imports, so skip loudly without it."""
    pytest.importorskip("nodes")
    module = importlib.import_module("iowap_node_mcp.onboarding")
    for attr in ("start_dashboard", "shutdown"):
        assert callable(getattr(module, attr)), attr
