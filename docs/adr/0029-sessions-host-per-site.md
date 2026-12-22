# ADR-0029: One sessions host per site

- **Status:** Accepted (2026-11-25); §6 added the same day
- **Date:** 2026-11-25
- **Deciders:** project lead
- **Related:** ADR-0018 (session paths), ADR-0023 §1, ADR-0026 §2,
  ADR-0028 §3, [threat model](../security/threat-model.md) T-4a

## Context

ADR-0018 serves every session on one host, `pool-sessions.<baseDomain>`,
each under `/s/<route>/`, so no wildcard DNS or certificate is needed. Since
ADR-0023 only the owner's hub login opens a session, and ADR-0026 and
ADR-0028 §3 keep what a session sends inside its path.

A path isn't an origin, though. A browser treats everything on one host as
one origin, so script in any session can fetch, frame or open the same
person's other sessions there, with their cookies, and read the result.
Sessions at every site shared that origin, so a hostile site (or a hostile
image a site runs) could read or drive a person's sessions at **other**
sites. No header the proxy adds can stop same-origin access.

One host per session would separate every session, but needs wildcard DNS,
which the project lead ruled out (any name resolves, which widens what can
be pointed at the hub). Cloudflare's free certificate (Universal SSL) covers
one level under the domain only, which is why the hub's hosts sit there.

## Decision

1. **Each site gets its own sessions host**, one level under the base
   domain: `engine.hub.tunnel.sessionHost` takes `{site}` in its first label,
   by default `pool-sessions-{site}.<baseDomain>` (e.g.
   `pool-sessions-alpha.example.org`). A `*.<baseDomain>` certificate
   covers every site.
2. **DNS stays explicit**: one record per site, added when the site is
   approved. No wildcard DNS.
3. **The Ingress routes any site without a chart change**: with no
   `engine.hub.tunnel.sessionSites`, a `*.<domain>` Ingress rule (a routing
   rule, not a DNS record) sends them to the hub's public listener; the hub's
   own hosts, listed exactly, take precedence. On a cluster whose base domain
   other apps share, list the sites instead.
4. **The hub serves a session only on its own site's host.** A request for
   a route on any other host is 404, cookie or not; the Origin check accepts
   only a page on the very host the request came to; plain-HTTP redirects go
   only to known hosts. The hub refuses a template that would match its own
   hosts, and site names that wouldn't fit in a DNS label with the template
   around them.
5. The single host stays available (`sessionHost` without `{site}`) for
   setups that can't add DNS records per site; every site's sessions then
   share an origin again.
6. **In production, ExternalDNS publishes every record**, still with no
   wildcard:
   - The hub and agent hosts come from the hub's Ingress
     (`platform.dns.externalDNS.annotations` go there).
   - The sessions hosts have their own Ingress. Whenever it holds the
     `*.<domain>` rule, it's hidden from ExternalDNS (its
     `external-dns.alpha.kubernetes.io/controller` annotation names another
     controller), since ExternalDNS would otherwise publish that rule as a
     wildcard record.
   - With `platform.dns.externalDNS.sessionRecords.enabled`, the hub keeps
     one `DNSEndpoint` per active or suspended site in its own namespace,
     `<hub>-sessions-<site>` (engine/hub/dnsrecords, every 30 seconds).
     ExternalDNS (`--source=crd`) publishes them. Approving a site publishes
     its record with no chart change, and a site that leaves or is revoked
     loses it. Every record has the same operator-set type, target (by
     default a CNAME to the hub's host), TTL and provider settings.
   - The hub gets a Role for DNSEndpoints in its namespace only. An
     admission policy (`templates/hub/dns-records.yaml`) lets its
     ServiceAccount write only records shaped exactly like the hub's: the
     object named after the site in its label, one endpoint naming that
     site's sessions host, the configured type, targets, TTL and provider
     settings, no set identifier or endpoint labels. It can't change or
     delete records it didn't label. A stolen hub token can at most add or
     remove a `pool-sessions-<name>` pointing at the hub's own ingress, which
     answers only for active sites. `deploy/k3s-local/dns-fence.sh` proves
     this on Kubernetes 1.31 and a current version.

## Consequences

- A hostile site, or image, can no longer reach a person's sessions at
  other sites. Within one site, sessions still share an origin; they run the
  operator's pinned images (ADR-0028 §1) on the site's own cluster.
- Approving a site adds an operator step, its DNS record, unless the hub
  publishes it through ExternalDNS (§6). Behind a Cloudflare tunnel, the
  tunnel's routes must also cover the hostname: a `*.<domain>` route in the
  tunnel's own config does that once (it's a routing rule, not DNS).
- With §6, the hub has a second Kubernetes API right besides TokenReview,
  fenced as above. ExternalDNS must watch the hub's namespace.
- The sessions hosts moved to their own Ingress, `<hub>-sessions`. With
  cert-manager, its certificate (`<hub>-sessions-tls`) changes owner on
  upgrade; if it isn't reissued, delete the Certificate and cert-manager
  recreates it.
- With cert-manager and no `sessionSites`, the sessions certificate is a
  wildcard, so the issuer must solve DNS-01.
- Session URLs change on upgrade: sessions running then must be opened from
  the hub again, at their new address.
