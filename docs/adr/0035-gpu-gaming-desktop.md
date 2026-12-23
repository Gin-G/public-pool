# ADR-0035: A GPU desktop for games (spike)

- **Status:** Proposed (2026-12-07; spike notes). Option A was ruled out and
  machines built instead: [ADR-0041](0041-machines.md)
- **Date:** 2026-12-07
- **Deciders:** project lead
- **Related:** ADR-0034 (sites own templates; the noVNC desktop), ADR-0007,
  ADR-0003 (session ingress), ADR-0021/0022 (GPU sizes and limits),
  ADR-0026, ADR-0028 §2 (the fence), [threat model](../security/threat-model.md)

## Context

The project lead (2026-12-07): people might want "a remote desktop via
browser which is preloaded with Steam and has GPU access for the user to
game remotely on a PC that has more power than the one at home".

Sites can already offer GPU sizes (ADR-0021): a session asks for
`nvidia.com/gpu` (or another GPU resource the site lists), the device
plugin picks the device, and the fence keeps GPUs away from pods that
didn't ask. Under ADR-0034 a site may host any image as a `desktop` or
`web` template. What's missing is a desktop that streams well enough for
games, and a clear view of what that costs a site.

## What a gaming desktop needs (spike findings)

1. **Encoding on the GPU and a low-latency stream.** noVNC (ADR-0034)
   sends compressed frames over a WebSocket. It's fine for office work and
   poor for games (tens of frames per second at best, CPU encoding).
   Game streaming in a browser means hardware video encoding (NVENC) and
   WebRTC. Selkies (formerly Selkies-GStreamer; MPL-2.0) does this for
   containers. TODO(verify): its current project name, release and license,
   and whether its newer WebSocket transport is good enough for games.
2. **A media path the tunnel doesn't carry.** WebRTC media is UDP (or TCP
   through a TURN relay). The hub tunnel carries HTTPS and WebSockets only,
   and session pods have no inbound path but the agent. Options:
   - a TURN server (coturn) at the site, reachable from the internet on
     TCP/TLS 443 and UDP: the site exposes an endpoint to users (not to the
     hub, so the outbound-only invariant holds), and the session's
     NetworkPolicy must let the pod reach it;
   - TURN at the hub, relaying through the tunnel: keeps sites closed, but
     the hub carries every game's video;
   - Selkies' WebSocket mode through the tunnel, if fast enough.
3. **Rendering, not just compute.** Games need the NVIDIA driver's graphics
   and display capabilities (Vulkan, OpenGL with EGL/GLX), i.e.
   `NVIDIA_DRIVER_CAPABILITIES` including `graphics` and `display`
   (TODO(verify) with the site's container toolkit and GPU Operator setup).
   The fence pins only `NVIDIA_VISIBLE_DEVICES`; capabilities would need a
   fence rule and agent support.
4. **Steam itself.**
   - It ships 32-bit libraries and runs games in its pressure-vessel
     container, which needs unprivileged user namespaces. Under the
     container runtime's default seccomp profile that is usually refused
     without `CAP_SYS_ADMIN` (TODO(verify) per runtime, and with Kubernetes
     user namespaces, `hostUsers: false`). Without it, many games won't
     start.
   - Game controllers need `/dev/uinput` or a virtual gamepad: a host
     device, which Pod Security `restricted` forbids. Keyboard and mouse
     from the browser work.
   - Anti-cheat in many online games refuses virtual machines and
     containers.
   - Downloads are large: a session's emptyDir is gone when it stops, so
     every session downloads its games again unless the site offers a
     cache or a persistent home (ADR-0025, design).
5. **Trust.** The site's admins control the session pod. Someone who signs
   in to Steam on another person's desktop gives that site their Steam
   session. The launch page would have to say so plainly, and Steam's
   subscriber agreement and game licences decide what's allowed.
   TODO(verify) with Valve's terms.
6. **Sharing a GPU.** Time-slicing gives no memory isolation between
   people on one GPU; MIG or whole GPUs per session do. A site chooses
   through its GPU sizes.
7. **Abuse.** GPU sessions attract mining. Per-person GPU limits
   (ADR-0022), session timeouts (ADR-0033) and bans (ADR-0034) help;
   nothing detects it.

## Options

### A. A Selkies-based `desktop-gpu` template a site builds itself

Nothing changes in Public Pool: a site hosts its own image as a `web`
template with a GPU size, inside today's fence. **Pros:** no new attack
surface. **Cons:** without the media path (2), driver capabilities (3) and
user namespaces (4) it won't run most games.

### B. A `gamingDesktop` kind with opt-in site capabilities

A kind whose pod may carry the NVIDIA graphics capabilities, a site-run
TURN server reachable by sessions, and (opt-in, documented as a reduction)
user namespaces for Steam. Each is a site chart value that the fence
encodes. **Pros:** works for real games. **Cons:** the first kind that
widens what a session pod may be; needs threat-model changes and its own
fence tests.

### C. Don't do games

Keep GPU desktops to rendering and visualisation over noVNC.

## Recommended default

Start with **A** as an experiment at one site with a GPU, to measure what
works (Selkies over WebSocket through the tunnel; which games start without
user namespaces). Decide between **B** and **C** from those numbers. Don't
loosen the fence before then.

## Open questions / TODO(verify)

- [ ] Selkies' WebSocket mode: frame rate and latency through the hub tunnel.
- [ ] Which runtimes allow unprivileged user namespaces under RuntimeDefault
      seccomp, and whether `hostUsers: false` changes that.
- [ ] Valve's terms for Steam on shared or rented hardware.
- [ ] A game cache per site, or ADR-0025's workspaces, for downloads.
