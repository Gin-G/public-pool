# ADR-0034: Sites own their templates; a browser desktop ships built in

- **Status:** Accepted (2026-12-07)
- **Date:** 2026-12-07
- **Deciders:** project lead
- **Supersedes:** ADR-0019 (a hub template catalog, chosen per site) and
  ADR-0028 §1 (templates belong to the hub operator). Decides the desktop
  part of ADR-0007.
- **Related:** ADR-0016, ADR-0026 (deny by default), ADR-0032 (image pins),
  ADR-0035 (a GPU gaming desktop, proposed),
  [threat model](../security/threat-model.md) T-1, T-4, T-5

## Context

Research Pool gave the hub's operators the template catalog: they chose
exactly which image each template ran, pinned by digest, and site admins
could only turn templates off or suggest changes. For research that is
right: labs get the same environment at every site.

Public Pool is for general users. The project lead (2026-12-07): "for
general users they can host whatever they want on their own clusters", and
the sites "should be able to control their templates and what they host".
RStudio is niche for this audience; a desktop in the browser and VS Code
are what people want, and some may want a desktop with a GPU (games on
someone else's PC; ADR-0035).

## Decision

### 1. A site's templates are its own

- **In the site's chart values** (`publicPool.sessions.templates`): each is
  `{ name, kind, image, title, description }`. The agent runs them exactly
  as written: any registry, a tag or a digest. They come to the hub in the
  site's offer; the hub can't change them. An order naming one of them runs
  the site's own definition, whatever kind or image the order carries.
- **In the hub console** (the site's Apps tab), if the site allows it
  (`publicPool.sessions.console.enabled`, default on): its admins, and
  operators acting for the site, add templates. The agent runs them only
  within the site's chart: kinds (`console.kinds`, empty for any it runs),
  registries (`allowedRegistries`, `*` for any, the default) and digests
  (`requireDigest`, default off). The hub checks the same before saving.
- A site's admins turn any of its templates off at the site, choose its
  sizes, and upload an icon (PNG or JPEG).
- Image pins (ADR-0032) still apply to every template, and may now name any
  registry: they are the site's own choice too.
- A new kind, **`web`**: any image that serves HTTP on the port its template
  names (1024-65535; the session is non-root with no capabilities), with
  its own entrypoint, served with or without the hub stripping
  `/s/<route>/` (`stripPrefix`, default true).
- The admission fence admits the images of the site's chart templates and
  pins, and otherwise images from `allowedRegistries` (`*`: any), by digest
  when `requireDigest`. Pods stay Pod Security `restricted`, unprivileged,
  with emptyDir volumes and closed session networks: nothing here widens
  what a session pod may be, only which image it runs.

### 2. Operators can only ban

The hub keeps no catalog. Its operators see every site's templates
(Operator console → Templates & bans) and may **ban** one site's template,
or an image repository at one site or all, with a reason the site's admins
see. A banned template isn't listed and the hub won't launch it; the site's
own cluster may still run it outside the pool. Bans are audited as alerts.

### 3. What ships built in

The chart's default templates are **VS Code** (code-server), **Terminal**
(ttyd) and **Desktop**. RStudio is gone (the kind, its template, its icon).
JupyterLab stays a kind a site may use, not a default template.

**Desktop** (kind `desktop`) is a new Public Pool image,
`public-pool-desktop` (`product/images/desktop`): Debian, XFCE and Firefox,
TigerVNC's Xvnc on localhost with no VNC password, and noVNC served by
websockify on 6080. It runs as any non-root uid with every capability
dropped, keeps its state in `$HOME` and `/tmp`, has no login of its own (the
hub signs people in; only the agent reaches the pod), and works through the
hub tunnel unchanged: noVNC is WebSocket only. The release builds and signs
it with the other images; the chart's `images.desktop` names it, and a
`desktop` template with no image runs it. This settles ADR-0007's desktop
spike for now: noVNC + TigerVNC (option F); KasmVNC wasn't needed.

### 4. Removed

The hub catalog, official templates, catalog seeding (`engine.hub.templates`)
and template suggestions, with their console pages and tables (migration
0020). `engine.site_templates` now holds a site's settings for its chart
templates and its console templates; `engine.template_bans` the bans.

### 5. Fixed on the way

The chart passed the agent only `interfaces`, `allowedRegistries`,
`requireDigest` and `podSecurityLevel` from `publicPool.sessions`, so
`imagePins`, `pinnedOnly`, `idleTimeout` and `maxLifetime` never reached it:
the agent neither reported pins nor applied the site's idle cap (the fence
did enforce pins and wall time). It now gets all of them.

## Consequences

- **Security.** The hub can no longer decide what runs anywhere: it names
  one of the site's templates, and the site runs its own definition. But
  with the console on and `allowedRegistries: ["*"]` (the defaults), a
  compromised hub can save a console template at every site and run any
  image there, as a restricted, unprivileged pod with no route into the
  cluster, using the site's sizes, GPUs included. A site that wants the
  hub to choose nothing turns `console.enabled` off (only its chart's
  templates run), or narrows `console.kinds`, `allowedRegistries` and
  `requireDigest`, or sets `pinnedOnly`. The threat model (T-1) says so.
- **Consistency.** Two sites may host different things under the same
  name; the launch pages group apps by name and show the sites offering
  each. Nothing promises the same environment everywhere any more.
- **Operators** moderate instead of curating: bans, plus the existing
  site suspend and remove (ADR-0024).
- Metrics: `templates{source}` and `template_bans` replace
  `templates{enabled}`.

## Open questions / TODO(verify)

- [ ] Clipboard and file transfer in the desktop: TODO(verify) noVNC's
      clipboard panel with Xvnc; there is no file transfer. Leave it to the
      site's image?
- [ ] Desktop bandwidth through the hub tunnel on slow links (ADR-0003).
- [ ] Should a site be able to require approval for console templates
      (one admin adds, another approves)?

## Links

- `product/images/desktop`, `product/sessions/native` (`desktop`, `web`)
- `engine/hub/templates`, `engine/hub/console/templates.go`
- `charts/public-pool/templates/site/admission-policy.yaml`
