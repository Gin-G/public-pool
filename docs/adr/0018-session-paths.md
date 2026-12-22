# ADR-0018: Sessions on paths under one sessions host

- **Status:** Accepted (2026-11-19). Supersedes the "one host per session"
  part of ADR-0016 for sessions reached through the hub tunnel. **Sign-in
  amended by [ADR-0023](0023-security-hardening.md) §1**: the one-time link
  below worked in any browser, which let one person run their page in
  another's browser on this shared origin. Opening a session now goes through
  the console, for the owner's login only.
- **Date:** 2026-11-19
- **Deciders:** project lead
- **Related:** ADR-0003 (session ingress), ADR-0016 (first session slice),
  threat model T-4, docs/sessions.md

## Context

ADR-0016 gave every tunneled session its own host, `s-<route>.<baseDomain>`.
That needs a wildcard DNS record and a wildcard certificate at the hub:

- A wildcard is one per zone level. On a domain that already uses `*` for
  something else (a homelab), the pool can't have it.
- DNS wildcards can't be partial (`s-*.example.org` isn't valid DNS).
- Wildcards one level deeper need a paid certificate on Cloudflare.
- Per-session names are messy to operate at scale.

## Decision

Sessions are served on **one sessions host**, each under its own path:
`https://<engine.hub.tunnel.sessionHost>/s/<route>/`. The default host is
`pool-sessions.<baseDomain>`.

- **Not the hub's host.** The chart refuses a sessions host equal to the hub
  or agents host. If sessions shared the console's origin, any JavaScript in
  a session (notebook output, an extension, a page opened in code-server)
  could load console pages, read their CSRF tokens, and act as the signed-in
  person, operators included.
- **The sessions host serves sessions only.** Every request for it goes to
  the session proxy; anything outside `/s/<route>/` is a 404.
- **Sign-in:** the one-time link is `/s/<route>/_rp/auth?t=…`. It sets an
  HttpOnly, Secure cookie named `__Secure-rp_s_<route>` with
  `Path=/s/<route>/`. (A `__Host-` cookie must have `Path=/`.) The hub strips
  its cookies before proxying.
- **Prefixes:** an interface either serves under its prefix or has the hub
  strip it. The site says which in the running status (`stripPrefix`), so the
  engine stays product-agnostic.
  - JupyterLab: `--ServerApp.base_url=/s/<route>/`, prefix kept.
  - ttyd: `-b /s/<route>`, prefix kept.
  - code-server has no base-path setting; prefix stripped. It uses relative
    URLs. The hub sets `X-Forwarded-Prefix` and rewrites redirects to the
    session's root back under the prefix.
  - Amended by ADR-0026: for every interface, cookies are scoped under the
    prefix (no `Domain`, no names like the hub's), `Service-Worker-Allowed`
    and `Clear-Site-Data` are dropped, and cross-origin WebSockets and
    changes are refused.
- **Ingress:** one host rule for the sessions host, and no wildcard. The TLS
  Secret is `sessionsExistingSecret`, else `existingSecret`.

## Consequences

- **Same-person sessions share an origin.** One of your sessions can make
  requests to another of yours (the browser sends that session's cookie,
  because the path matches). Another person's sessions are safe: their
  cookies are never in your browser. Previously each session was its own
  origin. (This held only once ADR-0023 bound sign-in to the owner's login;
  before that, a forwarded sign-in link could put someone else's session page
  in your browser.)
- **App cookies without a path** (code-server's) apply across the sessions
  host. That matters only between one person's sessions.
- One DNS name and one certificate name, which the free Cloudflare
  certificate covers. Nothing to change per session.
- Direct-mode ingress at sites (ADR-0003, one host per session) is not built
  yet. When it is, it can make the same choice.
