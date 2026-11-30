# PyPI project deletion request — `iowap-node-mcp`

Filed by Ronny (owner) directly with PyPI support. This document is the
ready-to-send text for **admin@pypi.org** (or an issue on
[pypa/pypi-support](https://github.com/pypa/pypi-support/issues)).

Status: the release-level DELETE via the PyPI API was attempted first
(see below); the project-level deletion has **no API endpoint** and must
be handled by a human at PyPI — hence this request.

---

**Subject: Full project deletion request — "iowap-node-mcp" (owner account felix/iowap-org)**

Hello PyPI team,

we request the **outright deletion of the PyPI project `iowap-node-mcp`**
(not just a release removal / yank).

- **Project name:** `iowap-node-mcp`
- **Owner account:** `felix/iowap-org`
- **Published artifact:** only version **0.1.0**, released **2026-11-25**
  (single wheel `iowap_node_mcp-0.1.0-py3-none-any.whl`; no sdists, no
  earlier releases, no pending uploads).
- **Why:** the release was **published in error during an automated
  restructure** of our package layout. The distribution of this code is
  via **Docker image builds from the source repository**
  (git-pinned submodule `universal-node/mcp` in
  `github.com/iowap-org/iowap-docker`, image
  `ghcr.io/iowap-org/iowap-universal-node`), **not via PyPI**. Upstream
  has since removed the PyPI publish workflow and any future `wheel-v*`
  release tags, so no further versions will be published for this name.
- **Please delete the project outright.** Re-registration of the name by
  us is **not intended** — if your tooling keeps deleted names
  reserved/blocked for a period, please treat `iowap-node-mcp` as such
  (squatting protection rather than re-registration).
- We can provide proof of ownership from the `felix/iowap-org` account
  on request (token-scoped API calls or account e-mail confirmation).

Thanks for your time,

Ronny, owner account `felix/iowap-org`
(project sources: `github.com/iowap-org/iowap-universal-node`)

---

## Pre-history (for the record)

1. **2026-11-25 (T-041):** release-level DELETE tried via API with the
   publish token, no force flag. Outcome documented in the project task
   report (T-041 result format, section "Yank-Ausgang"). If the DELETE
   succeeded, the request above concerns the leftover project shell
   (name reservation) only; if it did not (token scope), the request
   covers both the release and the project.
2. The API token used for the publish (repo secret `PYPI_TOKEN` on
   `iowap-org/iowap-universal-node`) is scoped to this project only and
   will be revoked after this request is processed.
