# ADR-0033: Sessions end when they should

- **Status:** Accepted (2026-12-02)
- **Date:** 2026-12-02
- **Deciders:** project lead
- **Related:** ADR-0022 (limits), ADR-0023 §1 (sessions open only for their
  owner's login), ADR-0026 (the site's last word),
  [threat model](../security/threat-model.md) T-4, T-5

## Context

Two ways a session outlived what it should:

1. **An open connection outlived the login.** A session's WebSocket (a
   terminal) was authorized when it opened and never again, so signing out
   of the hub, or the login idling out, left it working.
2. **Sessions ran until someone stopped them.** `publicPool.sessions.
   idleTimeout` and `maxLifetime` were in the values but nothing read them.
   On clusters people lend to the pool, a forgotten session holds its CPU,
   memory and GPUs indefinitely, and one left running can mine.

## Decision

1. **Open connections are re-checked.** The hub authorizes every open
   session connection again every 10 seconds and closes it once its owner's
   console login no longer opens the session: signed out, idled out, expired,
   suspended, or the session stopped. Only what the browser sends over it
   counts as using the login, so a terminal in use keeps the login alive and
   an untouched tab lets it idle out.
2. **Every session has an idle timeout and a longest run (wall time):**
   - the pool's operators set the default in the console (Limits tab); until
     they do, the hub's chart applies (`engine.hub.sessionTimeouts`, 2h idle
     and 7d by default);
   - each site's admins (and operators) may set the site's own in the
     console (the site's Limits tab); otherwise the site inherits the pool's,
     so a new site needs nothing;
   - a site's chart may cap either (`publicPool.sessions.idleTimeout`,
     `maxLifetime`), whatever the hub says;
   - `0` is no limit; idle at least 5m, wall time at least 15m.
3. **The site enforces them.** Each launch carries the timeouts the hub
   resolved for the site; the agent applies the stricter of those and its
   chart's caps:
   - wall time as the pod's `activeDeadlineSeconds`, so Kubernetes itself
     ends it, even if the agent is down; with a chart cap, the admission
     fence refuses a session pod without one or with a longer one;
   - idle time from the tunnel: the agent sees every byte the browser sends
     to a session, and stops one that has had nothing for its idle timeout.
     A computation left running in a closed tab counts as idle, as in
     JupyterHub's culler. After an agent restart, idle time counts from the
     restart.
4. The agent reports each session it ends (reason `IdleTimeout` or
   `MaxLifetime`), and sessions whose interface exited on its own
   (`Exited`), so the hub stops showing them as running. Before, those
   stayed "running" at the hub.

## Consequences

- Signing out of the hub closes its sessions' open terminals within 10
  seconds.
- Forgotten sessions end; abandoned GPUs come back.
- A long computation with no one at the browser is stopped at the idle
  timeout. Sites where that's normal set a longer idle timeout, or 0.
- Changes apply to sessions launched afterwards; running ones keep the
  timeouts they started with.
- Tests: the tunnel test (sign-out, a busy and an untouched WebSocket at the
  edge of the login's idle limit; fails with the re-check off); the agent's
  `TestTimeouts`; the hub's `TestSessionTimeouts`, `TestLaunchCarriesTimeouts`
  and `TestTimeoutPages`; `deploy/k3s-local/fence.sh` refuses a session pod
  with no deadline or one past the site's cap.
