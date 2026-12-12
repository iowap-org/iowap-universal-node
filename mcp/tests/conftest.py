"""T-058 flavour test bootstrap.

* repo tree wins over any installed iowap-node-mcp (same pattern as the
  framework suite);
* the moved UI tests import ``nodes.common`` at module level — they need
  the framework wheel at runtime (iowap-node >= 2.3.75). Without it the
  suite ignores them at COLLECTION time with a LOUD warning instead of a
  silent pass or a red pipeline (CI installs ``iowap-node`` best-effort;
  the universal image always bakes it).
"""

from __future__ import annotations

import sys
from pathlib import Path

import pytest

REPO_ROOT = Path(__file__).resolve().parents[2]
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))

_FRAMEWORK_OK = True
_FRAMEWORK_ERR = ""
try:
    import nodes.common.capability_store  # noqa: F401,E402
    import nodes.common.node_utils  # noqa: F401,E402
except Exception as exc:  # noqa: BLE001 — import probe must not raise
    _FRAMEWORK_OK = False
    _FRAMEWORK_ERR = str(exc)

# The T-058 UI test files (module-level ``nodes.common`` imports) — ignored
# at collection when the framework wheel is missing (before import time!).
_UI_TEST_FILES = {
    "test_t017_onboarding.py",
    "test_t021_dashboard.py",
    "test_t030_dashboard_caps_forward.py",
    "test_t035_agent_tokens.py",
    "test_t036_capability_edit.py",
    "test_t046_budget_busy_slots.py",
    "test_t050_agents_dir_probe.py",
    "test_t050_overview_cockpit.py",
    "test_t051_exec_wiring.py",
    "test_t054_lean_workspace_scripts.py",
    "test_t054b_unversioned_scripts.py",
    "test_t055_t056_validation_dropdown.py",
    "test_t057_agent_dropdown.py",
    "test_t060_origin_host_validation.py",
}


def pytest_ignore_collect(collection_path, config):  # noqa: ANN001
    """Hide the UI files from collection when the framework is absent."""
    if not _FRAMEWORK_OK and collection_path.name in _UI_TEST_FILES:
        print(
            "\n::warning::T-058 UI suite NOT collected — framework wheel not "
            f"importable (need iowap-node >= 2.3.75): {_FRAMEWORK_ERR}\n",
            file=sys.stderr,
        )
        return True
    return None


def pytest_collection_modifyitems(config, items):  # noqa: ANN001
    """Second-line guard: UI items that slip through carry the loud reason."""
    if _FRAMEWORK_OK:
        return
    skip = pytest.mark.skip(reason=(
        "framework wheel not importable (need iowap-node >= 2.3.75, T-058): "
        + _FRAMEWORK_ERR
    ))
    for item in items:
        if Path(str(item.path)).name in _UI_TEST_FILES:
            item.add_marker(skip)
