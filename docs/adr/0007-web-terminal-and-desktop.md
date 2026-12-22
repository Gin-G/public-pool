# ADR-0007: Web terminal and desktop technology

- **Status:** Proposed. The desktop is decided by [ADR-0034](0034-sites-own-templates.md): TigerVNC + noVNC (option F).
- **Date:** 2026-11-16
- **Related:** docs/sessions.md, ADR-0003, ADR-0004 (name consistency), threat model T-4, T-5

## Context

Sessions run one pod with one interface behind the auth proxy. Phase 1 ships
**terminal** and **code-server**. JupyterLab and a Linux desktop follow the
same pattern in Phase 3.

Every interface must:

- run as a non-root mapped UID with no added capabilities, under Pod Security `restricted`
- work over WebSockets through both direct ingress and the hub tunnel
- serve on one per-session origin
- delegate authentication to the auth proxy (interfaces run with their own auth disabled and listen on localhost only)

## Decision drivers

- Runs unprivileged as an arbitrary UID with a generated passwd entry.
- Works through the auth proxy and tunnel; WebSocket only, no extra ports.
- License compatible with Apache-2.0 distribution of our images.
- Maintained upstream; pinned versions.
- Small image size for slow-pulling sites.

## Options

### Web terminal

- **A. ttyd** (C, xterm.js frontend). Pros: tiny, single binary. Cons: TODO(verify) current maintenance and license (believed MIT).
- **B. GoTTY / maintained forks.** Cons: original upstream believed unmaintained. TODO(verify).
- **C. Our own small Go server** (xterm.js + a PTY). Pros: full control; one fewer dependency; could live in the auth proxy binary. Cons: we maintain the terminal plumbing.
- **D. code-server's built-in terminal only** (no separate terminal interface). Cons: heavy for "just a shell".

### Desktop

- **E. KasmVNC.** Pros: browser-native, modern codecs. Cons: TODO(verify) license terms and whether it runs fully unprivileged as an arbitrary UID.
- **F. TigerVNC/Xvnc + noVNC + websockify.** Pros: long-established components. Cons: more processes; TODO(verify) license of each component.
- Window manager (both): lightweight (e.g. XFCE). TODO(verify) image size and rootless compatibility.

### code-server and JupyterLab

- code-server: TODO(verify) license and its unauthenticated mode for proxy-delegated auth.
- JupyterLab: run as a single server with token auth disabled behind the proxy. TODO(verify) the current config option names.

## Recommended default

- **Terminal: A (ttyd)**, pinned, if verification confirms maintenance and license. Otherwise **C**.
- **code-server:** the upstream release pinned by version and digest, auth `none`, bound to `127.0.0.1`, behind the auth proxy.
- **Desktop (Phase 3): spike E vs. F** for rootless operation and tunnel performance. Decide then.
- Each interface is a small "interface spec" (image, port, health path, required env) in the site's session templates. Adding one never changes the work-order format.

## Consequences

- `product/images/base/` provides terminal and code-server Dockerfile stubs that both support ADR-0004's passwd/group overlay.
- Interface health checks feed `Session` readiness.
- The desktop interface may need `restricted` PSS exceptions (e.g. shared memory size). Any exception needs a threat-model update (T-5).

## Open questions / TODO(verify)

- [ ] Licenses and maintenance status of ttyd, code-server, KasmVNC, noVNC, TigerVNC.
- [ ] Bandwidth needs of the desktop through the hub tunnel (ADR-0003).
- [ ] Clipboard and file transfer: allow, or leave to site policy?

## Links

- docs/sessions.md; ADR-0003
