"""T-058 flavour test bootstrap.

* repo tree wins over any installed iowap-node-mcp (same pattern as the
  framework suite);
* the moved UI tests need the framework wheel at runtime (they import
  ``nodes.common``) — without it the suite reports a LOUD skip instead of
  a silent pass; CI installs ``iowap-node`` (>= 2.3.75 once released), the
  universal image always bakes it.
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


def pytest_collection_modifyitems(config, items):  # noqa: ANN001
    """Loud skip: UI tests need the framework wheel (iowap-node >= 2.3.75)."""
    if _FRAMEWORK_OK:
        return
    skip = pytest.mark.skip(reason=(
        "framework wheel not importable (need iowap-node >= 2.3.75, T-058): "
        + _FRAMEWORK_ERR
    ))
    for item in items:
        item.add_marker(skip)
