"""T-060: the origin/host gate on every node-UI POST (CSRF + DNS rebinding).

Contract (review P1-01 + P2-04, board T-060):

* Every state-changing POST — `/configure` and all 18 dashboard routes —
  is a plain HTML form endpoint (no CORS preflight involved), so the
  origin/host gate runs FIRST in ``do_POST``, before any dispatch, form
  read or state write.
* Host gate (P2-04, DNS rebinding): each Host header value's hostname
  must be allowed — the loopback family (localhost / 127.0.0.1 / ::1 /
  host.docker.internal) by default, extended by IOWAP_UI_ALLOWED_HOSTS.
* Origin/Referer gate: browsers always send one of the two on form
  POSTs. A present Origin/Referer must be same-origin — an allowed
  hostname AND the Host header's port (scheme default when omitted; the
  server's own bound port when no Host header exists). Origin "null"
  rejects outright. Both headers absent → non-browser clients (curl,
  scripts, HTTP/1.0 raw requests) stay legitimate.
* 403 answers carry the rejection reason + remediation hint in the body
  and an Origin/Host/Route diagnostic line in the server log.
* GETs are read-only renders — the gate never applies to them.
"""

from __future__ import annotations

import http.client
import logging
import socket
import sys
import urllib.parse
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from nodes.common import node_config, node_utils
from nodes.common.cli import cli_server

from iowap_node_mcp import onboarding

# The hostile page's origin (never resolved by the gate — pure header check).
CROSS_ORIGIN = "http://evil.example:8000"

REG_RESPONSE = {
    "node_id": "N1",
    "node_name": "win-node",
    "status": "pending",
    "token_type": "temporary",
    "token": "tp_abc123",
    "expires_at": "2026-12-13T12:00:00Z",
    "registration_secret": "rs_xyz",
}


@pytest.fixture()
def gate_env(tmp_path, monkeypatch):
    """Isolate every state path the UI server touches + strict allowlist."""
    for name in (
        "META_PATH", "TOKEN_PATH", "CONFIG_PATH",
        "LEGACY_META_PATH", "LEGACY_TOKEN_PATH", "STATUS_PATH",
    ):
        monkeypatch.setattr(node_utils, name, tmp_path / f"{name.lower()}.json")
    monkeypatch.setattr(node_config, "ACTIVE_PATH", tmp_path / "node.yaml")
    monkeypatch.setenv("IOWAP_WORKSPACE_DIR", str(tmp_path / "workspace"))
    monkeypatch.delenv("RELAY_BASE_URL", raising=False)
    monkeypatch.delenv("IOWAP_MCP_BEARER", raising=False)
    # T-060 under test: the DEFAULT (strict) allowlist, whatever the host env
    monkeypatch.delenv("IOWAP_UI_ALLOWED_HOSTS", raising=False)
    monkeypatch.setattr(onboarding, "_discover_relay_mdns", lambda timeout=2.0: None)
    return tmp_path


def _configure():
    """Make the node look configured (meta + token + relay config)."""
    node_utils.META_PATH.write_text(
        '{"node_id": "N1", "node_name": "win-node", "base_url": "http://r:8788"}'
    )
    node_utils.TOKEN_PATH.write_text('{"token": "tok-1"}')
    node_utils.CONFIG_PATH.write_text('{"base_url": "http://r:8788"}')


def _start(gate_env):
    srv = onboarding.start_dashboard(port=0)
    assert srv is not None
    return srv


def _post(srv, path, headers=None, body=b""):
    """POST with full header control (each header set is authored per test).

    http.client sends Host/Origin/Referer exactly when the dict carries
    them — so a test controls presence AND value of every header it cares
    about. Returns (status, text).
    """
    conn = http.client.HTTPConnection(
        "127.0.0.1", srv.server_address[1], timeout=10
    )
    try:
        conn.request("POST", path, body=body, headers=dict(headers or {}))
        resp = conn.getresponse()
        return resp.status, resp.read().decode()
    finally:
        conn.close()


def _form(**pairs):
    return urllib.parse.urlencode(pairs).encode()


def _post_raw_http10(port, path, headers=(), body=b""):
    """One HTTP/1.0 request on a raw socket — Host may be absent here
    (http.client would always add one). Returns (status, text)."""
    lines = [f"POST {path} HTTP/1.0"]
    lines += [f"{key}: {value}" for key, value in headers]
    if body:
        lines.append(f"Content-Length: {len(body)}")
    payload = ("\r\n".join(lines) + "\r\n\r\n").encode() + body
    with socket.create_connection(("127.0.0.1", port), timeout=10) as sock:
        sock.sendall(payload)
        raw = b""
        while True:
            chunk = sock.recv(65536)
            if not chunk:
                break
            raw += chunk
    status_line = raw.split(b"\r\n", 1)[0].decode()
    return int(status_line.split()[1]), raw.decode(errors="replace")


# ---------------------------------------------------------------------------
# The gate on real POSTs (blank node — /caps/create answers 409 once the
# gate passed, 403 when it rejects; a crisp discriminator with zero state)
# ---------------------------------------------------------------------------


def test_post_without_origin_passes_the_host_gate(gate_env):
    srv = _start(gate_env)
    # curl/script style: no Origin, no Referer — the Host the client chose
    status, _text = _post(
        srv,
        "/caps/create",
        headers={"Host": f"127.0.0.1:{srv.server_address[1]}"},
        body=_form(name="probe"),
    )
    assert status == 409, "a local POST must reach the route (409 = unconfigured)"


def test_configured_post_without_origin_passes(gate_env):
    srv = _start(gate_env)
    _configure()
    status, _text = _post(srv, "/nonexistent", headers={"Host": "localhost"})
    assert status == 404, "gate passed → dispatch ran → unknown route 404"


def test_cross_origin_form_post_is_rejected_before_dispatch(gate_env):
    srv = _start(gate_env)
    status, text = _post(
        srv,
        "/caps/create",
        headers={
            "Host": f"127.0.0.1:{srv.server_address[1]}",
            "Origin": CROSS_ORIGIN,
        },
        body=_form(name="probe"),
    )
    assert status == 403
    assert "forbidden" in text and "evil.example" in text
    # the gate runs FIRST — the blank-state /configure hint text never shows
    assert "409" not in text


def test_configure_is_gated_too(gate_env, monkeypatch):
    srv = _start(gate_env)
    posted = []

    def fake_post(url, json=None, **kw):
        posted.append(url)
        return {"status": "ok", "never": "reached by this test"}

    monkeypatch.setattr(cli_server.httpx, "post", fake_post)
    status, _text = _post(
        srv,
        "/configure",
        headers={
            "Host": f"127.0.0.1:{srv.server_address[1]}",
            "Origin": CROSS_ORIGIN,
        },
        body=_form(name="win-node", relay="http://r:8788"),
    )
    assert status == 403, "the P1 review vector: /configure is a form endpoint"
    assert not posted and not node_utils.CONFIG_PATH.exists(), (
        "the rejection must run before any state write"
    )


def test_null_origin_is_rejected(gate_env):
    srv = _start(gate_env)
    status, text = _post(
        srv,
        "/caps/create",
        headers={
            "Host": f"127.0.0.1:{srv.server_address[1]}",
            "Origin": "null",
        },
        body=_form(name="probe"),
    )
    assert status == 403 and "null" in text


def test_same_origin_browser_flows_pass(gate_env, monkeypatch):
    srv = _start(gate_env)

    def fake_post(url, json=None, **kw):
        import httpx as real_httpx

        return real_httpx.Response(
            200, json=REG_RESPONSE, request=real_httpx.Request("POST", url)
        )

    monkeypatch.setattr(cli_server.httpx, "post", fake_post)
    port = srv.server_address[1]
    # the browser registering the node from the dashboard itself
    status, text = _post(
        srv,
        "/configure",
        headers={"Host": f"127.0.0.1:{port}", "Origin": f"http://127.0.0.1:{port}"},
        body=_form(name="win-node", relay="http://r:8788"),
    )
    assert status == 200 and "Node registered" in text
    # a same-origin POST on the configured node passes the gate and reaches
    # dispatch (unknown route → 404, the multi-part route → its own handler)
    status, _text = _post(
        srv, "/nonexistent", headers={"Host": f"localhost:{port}",
                                     "Origin": f"http://localhost:{port}"}
    )
    assert status == 404
    status, text = _post(
        srv,
        "/caps/script-upload",
        headers={"Host": f"127.0.0.1:{port}", "Origin": f"http://127.0.0.1:{port}",
                 "Content-Type": "multipart/form-data; boundary=x"},
    )
    assert status == 400 and "empty body" in text, "the upload route is reachable"


def test_allowlisted_alt_hostnames_pass(gate_env):
    srv = _start(gate_env)
    port = srv.server_address[1]
    for host in (f"[::1]:{port}", f"host.docker.internal:{port}"):
        status, _text = _post(
            srv,
            "/caps/create",
            headers={"Host": host, "Origin": f"http://{host}"},
            body=_form(name="probe"),
        )
        assert status == 409, f"{host} is an operator-reachable entry point"


def test_referer_fallback(gate_env):
    srv = _start(gate_env)
    port = srv.server_address[1]
    status, text = _post(
        srv,
        "/caps/create",
        headers={"Host": f"127.0.0.1:{port}",
                 "Referer": "http://evil.example/poll"},
    )
    assert status == 403 and "evil.example" in text
    status, _text = _post(
        srv,
        "/caps/create",
        headers={"Host": f"127.0.0.1:{port}",
                 "Referer": f"http://localhost:{port}/"},
    )
    assert status == 409, "same-origin Referer without Origin stays legitimate"
    # Origin wins the check when both are present (browser behavior)
    status, _text = _post(
        srv,
        "/caps/create",
        headers={"Host": f"127.0.0.1:{port}", "Origin": CROSS_ORIGIN,
                 "Referer": f"http://localhost:{port}/"},
    )
    assert status == 403


def test_cross_port_origin_is_rejected(gate_env):
    srv = _start(gate_env)
    port = srv.server_address[1]
    status, text = _post(
        srv,
        "/caps/create",
        headers={"Host": f"localhost:{port}", "Origin": "http://localhost:9999",
                 "Referer": "http://localhost:9999/"},
    )
    assert status == 403 and "port" in text


def test_dns_rebinding_host_is_rejected(gate_env):
    srv = _start(gate_env)
    # the P2-04 vector: a rebound attacker hostname (Origin matches it, the
    # way the browser would actually send it)
    status, text = _post(
        srv,
        "/caps/create",
        headers={"Host": "rebound.evil.example:7783",
                 "Origin": "http://rebound.evil.example:7783"},
        body=_form(name="probe"),
    )
    assert status == 403 and "rebound.evil.example" in text
    # a plain rebranded Host without any Origin — same rejection
    status, _text = _post(srv, "/caps/create", headers={"Host": "8.8.8.8"})
    assert status == 403


def test_http10_without_host_header_stays_legitimate(gate_env):
    srv = _start(gate_env)
    port = srv.server_address[1]
    # curl --http1.0 has no Host header and no Origin — the local client the
    # gate must never break
    status, _text = _post_raw_http10(port, "/caps/create", body=_form(name="x"))
    assert status == 409
    # an HTTP/1.0 client that DOES send an Origin compares against the
    # server's own bound port
    status, _text = _post_raw_http10(
        port, "/caps/create", headers=[("Origin", f"http://127.0.0.1:{port}")]
    )
    assert status == 409
    status, _text = _post_raw_http10(
        port, "/caps/create", headers=[("Origin", "http://127.0.0.1:1")]
    )
    assert status == 403


def test_env_allowlist_extends_the_default(gate_env, monkeypatch, caplog):
    srv = _start(gate_env)
    port = srv.server_address[1]
    status, _text = _post(
        srv,
        "/caps/create",
        headers={"Host": f"192.168.77.30:{port}",
                 "Origin": f"http://192.168.77.30:{port}"},
        body=_form(name="probe"),
    )
    assert status == 403, "the loopback default rejects the LAN host"
    monkeypatch.setenv("IOWAP_UI_ALLOWED_HOSTS", "192.168.77.30, not@parseable")
    with caplog.at_level(logging.WARNING):
        status, _text = _post(
            srv,
            "/caps/create",
            headers={"Host": f"192.168.77.30:{port}",
                     "Origin": f"http://192.168.77.30:{port}"},
            body=_form(name="probe"),
        )
    assert status == 409, "IOWAP_UI_ALLOWED_HOSTS widens the gate without a restart"
    assert any("not@parseable" in r.getMessage() for r in caplog.records), (
        "userinfo-like junk in the allowlist warns instead of parsing away"
    )


def test_malformed_headers_reject_clean(gate_env):
    srv = _start(gate_env)
    port = srv.server_address[1]
    bad_cases = [
        {"Host": f"localhost:{port}", "Origin": "http://localhost:notaport"},
        {"Host": f"localhost:{port}", "Origin": "http://"},
        {"Host": f"localhost:{port}", "Origin": "about:blank"},
        {"Host": "localhost:99999"},  # out of range port → malformed Host
        {"Host": f"localhost:{port}", "Origin": "javascript:alert(1)"},
    ]
    for headers in bad_cases:
        status, _text = _post(
            srv, "/caps/create", headers=dict(headers), body=_form(name="probe")
        )
        assert status == 403, f"{headers} must reject, never crash"


def test_rejects_log_origin_host_route_and_explain(gate_env, caplog):
    srv = _start(gate_env)
    port = srv.server_address[1]
    with caplog.at_level(logging.WARNING):
        _post(
            srv,
            "/caps/create",
            headers={"Origin": CROSS_ORIGIN, "Host": f"127.0.0.1:{port}"},
        )
    records = [r for r in caplog.records if r.name == "node-onboarding"]
    assert records, "a rejection must leave a diagnostic line in the server log"
    message = records[-1].getMessage()
    assert "T-060" in message and "/caps/create" in message
    assert "evil.example" in message and "127.0.0.1" in message


def test_get_requests_bypass_the_gate(gate_env):
    srv = _start(gate_env)
    conn = http.client.HTTPConnection(
        "127.0.0.1", srv.server_address[1], timeout=10
    )
    try:
        conn.request(
            "GET", "/", headers={"Host": srv.server_address[1], "Origin": CROSS_ORIGIN}
        )
        resp = conn.getresponse()
        status, text = resp.status, resp.read().decode()
    finally:
        conn.close()
    assert status == 200 and "IOWAP node setup" in text, (
        "GETs are read-only renders and never hit the gate"
    )


# ---------------------------------------------------------------------------
# The pure gate — the header matrix without a server
# ---------------------------------------------------------------------------


def test_pure_gate_matrix():
    reject = onboarding.ui_csrf_reject_reason
    # both headers absent → non-browser client, always allowed
    assert reject() is None
    assert reject(origins=[], referers=[], hosts=[],
                  server_port=7783) is None
    # same-origin pairs (the browser form case)
    for host in ("localhost", "127.0.0.1", "[::1]", "host.docker.internal"):
        assert reject(
            origins=[f"http://{host}"],
            referers=[],
            hosts=[host],
            server_port=7783,
        ) is None, host
    # cross-origin / cross-port / opaque origins
    assert reject(
        origins=["http://evil.example:7783"], referers=[],
        hosts=["localhost:7783"], server_port=None,
    )
    assert reject(
        origins=["http://localhost:9999"], referers=[],
        hosts=["localhost:7783"], server_port=None,
    )
    assert reject(
        origins=["null"], referers=[], hosts=["localhost:7783"],
        server_port=None,
    )
    # rebinding Host
    assert reject(
        origins=[], referers=[], hosts=["rebound.evil.example"],
        server_port=7783,
    )
    # scheme-default ports compare equal on both sides
    assert reject(
        origins=["http://localhost"], referers=[],
        hosts=["localhost"], server_port=7783,
    ) is None
    # the server port steps in when no Host header ever arrived
    assert reject(
        origins=["http://127.0.0.1:7783"], referers=[], hosts=[],
        server_port=7783,
    ) is None
    assert reject(
        origins=["http://127.0.0.1:7777"], referers=[], hosts=[],
        server_port=7783,
    )


def test_pure_gate_normalizes_and_tolerates_weird_values():
    reject = onboarding.ui_csrf_reject_reason
    # urlsplit-normalized scheme/host case
    assert reject(
        origins=["HTTP://LOCALHOST:7783"], referers=[],
        hosts=["localhost:7783"], server_port=None,
    ) is None
    # duplicate headers: one hostile value poisons the request
    assert reject(
        origins=["http://localhost:7783", "http://evil.example:7783"],
        referers=[], hosts=["localhost:7783"], server_port=None,
    )
    assert reject(
        origins=[], referers=[], hosts=["localhost:7783", "evil.example"],
        server_port=None,
    )
    # malformed authority — a reject reason, never an exception
    assert reject(
        origins=["http://localhost:"], referers=[],
        hosts=["localhost:7783"], server_port=None,
    )
    # userinfo smuggling — a crafted "http://evil@localhost:7783" parses its
    # hostname as localhost: malformed, fail closed
    assert reject(
        origins=["http://evil@localhost:7783"], referers=[],
        hosts=["localhost:7783"], server_port=None,
    )
    assert reject(
        origins=[], referers=[], hosts=["user@localhost:7783"],
        server_port=None,
    )
    # https origin on the https default port (TLS-fronted deployments)
    assert reject(
        origins=["https://localhost"], referers=[],
        hosts=["localhost"], server_port=7783,
    )


def test_allowed_hosts_default_and_env(monkeypatch):
    monkeypatch.delenv("IOWAP_UI_ALLOWED_HOSTS", raising=False)
    hosts = set(onboarding.ui_allowed_hosts())
    assert {"localhost", "127.0.0.1", "::1", "host.docker.internal"} <= hosts
    # the env widens, never narrows — a bad entry is ignored, not fatal
    monkeypatch.setenv("IOWAP_UI_ALLOWED_HOSTS", "192.168.77.30, [fd00::2]:7783")
    hosts = set(onboarding.ui_allowed_hosts())
    assert "192.168.77.30" in hosts and "fd00::2" in hosts
    monkeypatch.setenv("IOWAP_UI_ALLOWED_HOSTS", "@@")
    assert {
        "localhost", "127.0.0.1", "::1", "host.docker.internal"
    } <= set(onboarding.ui_allowed_hosts()), "a bad entry takes nothing away"
