# ADR-0019: A hub template catalog, chosen per site

- **Status:** Superseded by [ADR-0034](0034-sites-own-templates.md) (2026-12-07): sites own their templates; the hub keeps only bans. Accepted 2026-11-19. Choices by the project lead:
  - a template is a known kind plus a pinned image;
  - sizes stay site-owned, chosen per template;
  - a site's own config keeps a registry allowlist as its last word.
- **Date:** 2026-11-19
- **Deciders:** project lead
- **Related:** ADR-0001 (engine/product boundary), ADR-0016 (first session
  slice), ADR-0017 (people and roles)

## Context

Until now, templates lived only in each site's chart values
(`publicPool.sessions.interfaces` and `images`). Changing what people can
launch meant a `helm upgrade` at every site, and the hub had no say in what
the pool offers. The project lead wants operators to decide what is allowed
pool-wide, and site admins to fine-tune that for their site, without adding
anything the hub doesn't allow.

## Decision

### The catalog (hub, pool operators)

A **template** has:

- a **name**;
- a **kind**: what a site's agent knows how to run, today `jupyterlab`,
  `terminal`, `codeServer` or `rstudio`;
- a **pinned image**: a tag or digest, never `latest` (since ADR-0028 §1, a digest: a tag alone is refused);
- a **title** and a **description**;
- an optional **icon**, shown on the launch pages.

The kind is how a site's agent starts the image: its command, its port, how
it's served under the session's `/s/<route>/` path (told the path, or the
hub strips it), and its own login turned off because the hub signs people
in (`product/sessions/native`, `Interfaces`). `rstudio` runs images built
like the official RStudio Server template image:
their entrypoint starts rserver as the person's uid with no root, its own
sign-in off (`CIRRUS_RSTUDIO_AUTH=none`, the image's own variable). rserver serves at `/` and
redirects to absolute URLs, so the hub strips the prefix and, as Open
OnDemand's `/rnode/` proxy does, puts it back on redirects to its own host
and on cookie paths, which also keeps one session's cookies away from
another's on the shared sessions host.

**Official templates** (JupyterLab, VS Code, Terminal, RStudio) ship with each hub
release (`templates.Official`), with pinned images and their icons
(`engine/hub/console/static/icons`, sources in `SOURCES.md`). The hub writes
them on every start, so upgrading the hub upgrades them; operators only turn
them on or off. A template that stops being official becomes an ordinary
one.

Operators manage **their own templates** in **Operator console →
Templates**: add, edit, turn on or off, delete, and upload an icon. Icons are
PNG or JPEG only (no SVG, which can carry script), at most 256 KB and
16-1024 px a side, checked by decoding them; they're stored in the hub
database and served at a content-versioned `/template-icons/<name>` to
signed-in people only, with `nosniff` and a sandboxing CSP. New kinds still
need agent code; new templates of a known kind (for example a PyTorch
notebook image) don't.

`engine.hub.templates` (default empty) adds extra templates once, the first
time the hub starts. After that the console is the source of truth.

### Per site (site admins and operators)

The site's page has a **Templates** section. For each catalog template the
site admin can:

- turn it **off** at this site (it's on by default);
- choose which of the **site's sizes** it may use.

Site admins can't add templates. The section also shows why a template can't
run at this site: a kind the site's agent doesn't run, or a registry the site
doesn't allow.

### What can be launched

At a site, people can launch the catalog templates that are:

- on in the catalog;
- not turned off at the site;
- of a kind the site's agent offers;
- from a registry the site allows;

with the sizes the site chose for them.

- **The hub enforces this.** The product services send a template name and a
  size, and the internal API resolves the template into the work order
  payload, or refuses it.
- **The site has the last word.** The agent runs a template only if its kind
  is enabled in `publicPool.sessions.interfaces`, and its image is pinned
  and comes from `publicPool.sessions.allowedRegistries`. This holds
  whatever the hub sends, so a compromised hub can run only images from
  repositories the site listed. Amended by ADR-0026: an empty list allows
  nothing, the default lists only the official templates' repositories (it
  used to be all of `ghcr.io`, `docker.io` and `quay.io`, which allowed
  nearly any public image), and `requireDigest` refuses tag-only images.
- The agent's offer now carries `kinds` and `allowedRegistries`.

### Boundary

The engine stores templates as data. `kind` is an opaque string: the engine
compares it with what sites offer and never interprets it. Image checks live
in `engine/imageref`, shared by the hub and the agent.

## Consequences

- **Removed:** `publicPool.sessions.images`. Images now come from the
  catalog: the official templates of the hub's release, and the pool's own.
- A new catalog template is offered at every site that can run it unless its
  admins turn it off. That is the opt-out the project lead asked for; a
  site's registry allowlist bounds what that can mean.
- Running sessions keep running when their template is changed, turned off,
  or deleted.

## Later

- Per-template environment options (datasets, GPUs), and per-template caps
  the hub sets.
- New kinds: a desktop (ADR-0007), batch jobs. TODO(design): kinds
  a site defines in its own chart values (command, port, path handling), so
  a new app doesn't need an agent release.
