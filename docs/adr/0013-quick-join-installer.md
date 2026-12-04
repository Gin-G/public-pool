# ADR-0013: Quick-join installer, setup wizard, and join links

- **Status:** Proposed
- **Date:** 2026-11-16
- **Deciders:** project lead
- **Related:** ADR-0002 (enrollment), ADR-0003 (session ingress, `hubTunnel`), ADR-0004 (identity mapping), ADR-0010 (chart), ADR-0012 (credentials), [docs/quickstart.md](https://github.com/Gin-G/public-pool/blob/main/docs/quickstart.md), [docs/site-enrollment.md](https://github.com/Gin-G/public-pool/blob/main/docs/site-enrollment.md), [threat model](../security/threat-model.md)

## Context

The Helm chart serves sites that already run Kubernetes and have an admin who
knows it. Many places that hold useful data don't. A small lab, a department
server, or a single workstation next to an instrument would join if it took
minutes instead of the quickstart's 3h15m hands-on budget.

Steps 3–6 of the quickstart (datasets and identity, values, preflight, install)
take most of that time. They are also where people get stuck. Getting the
invitation from the operator to the site admin is the other source of friction.

This ADR adds a faster path **without adding a second way to install or a second
trust model**:

- The quick-join path produces the same values file and the same Helm release as
  the chart path.
- Enrollment stays invitation-only with explicit approval (ADR-0002). There is
  no auto-enrollment.

## Decision drivers

- One command from "nothing installed" to "join request submitted".
- No new trust shortcuts. Every site is still invited and approved by a human.
- Nothing hidden: the result is a values file the admin can read, keep in Git,
  and later manage with the chart directly.
- Works behind NAT with no inbound ports, DNS, or certificates at the site.
- Supply-chain safe: nothing runs unverified code from a link.
- Removable: one command leaves the pool and uninstalls cleanly.

## Options

### 1. Installer form

- **1A. Shell script only.** It installs k3s, writes values with prompts, and runs Helm. Pros: easy to read. Cons: hard to test; prompts and YAML editing in shell are fragile; it needs Helm and kubectl installed.
- **1B. Tiny shell bootstrap → signed Go CLI.** About 50 lines of POSIX shell detect the OS and architecture, download the pinned `public-pool` CLI release, and verify its checksum and signature. Then `public-pool site quick-join` does the work: preflight, cluster install, wizard, Helm (via the Helm Go SDK, with the chart embedded at the same version), and joining. Pros: testable, one code path, the same binary operators already use. Cons: a release pipeline with signing is required before this is useful.
- **1C. OS packages (deb/rpm/Homebrew).** Pros: familiar, signed by the package system. Cons: one repository per distribution to maintain. A good later addition on top of 1B.

### 2. Kubernetes when there is none

- **2A. k3s**, pinned version, single node. It is built to stay up as a service, ships local-path storage and an ingress, and has a documented uninstall.
- **2B. minikube or kind.** These are development tools: they run in a VM or container and don't survive reboots well. They are fine for trying things, wrong for a site that serves other people.
- **2C. Require an existing cluster.** Pros: least to maintain. Cons: it doesn't reach the people this path is for.

Docker Desktop, Rancher Desktop, and OrbStack clusters on macOS and Windows count as "existing clusters" under any option. TODO(verify): whether their networking and storage pass preflight.

WSL2 needs systemd enabled for k3s. TODO(verify): the current WSL2 systemd setup and whether k3s runs there without changes.

### 3. Setup wizard

- **3A. Terminal prompts.** Simple, but awkward for picking dataset folders, testing an identity map, and showing preflight results.
- **3B. Local web wizard served by the CLI.** It listens on `127.0.0.1` only. A one-time token goes in the printed URL. It shuts down when finished. It runs before the cluster exists, so "install k3s?" can be its first page. For a remote server, the admin uses an SSH port forward.
- **3C. In-cluster wizard pod.** It is reached through `kubectl port-forward` and never exposed through Ingress. Pros: needs nothing on the admin's machine besides kubectl. Cons: the cluster must already exist, and the pod needs broad permissions to install the release.
- **3D. Headless answers file.** `--answers answers.yaml`, for automation and CI. It uses the same validation as 3B.

### 4. Getting the invitation to the site

> **Superseded in part by [ADR-0014](0014-site-admin-sign-in.md) (accepted
> 2026-11-18):** there is no bundle any more. Invitations belong to a person
> and wait in their hub console account, and the cluster is confirmed with a
> short device code at `/join`. 4A and 4B below no longer apply; 4C is the main
> path. The wizard's last step becomes "sign in and enter this code".

- **4A. Copy/paste the bundle** (today's flow).
- **4B. Per-site join link and QR code.** `public-pool invite create --qr` prints a link like `https://pool.<domain>/join#<bundle>`. The bundle sits in the URL **fragment**, which browsers never send to the server, so it stays out of access logs. The join page shows the one-line install command with the bundle filled in. On a phone, the QR opens that page so it can be sent to the machine, since a phone can't install k3s itself. **The link is a secret** until it expires or is used.
- **4C. Public "host a site" link.** A public, shareable link (posters, slides, a QR in a talk) that opens a page where a person **logs in with CILogon** and asks to host a site: name, organization, what they would share. The operator approves or declines the request. Approval issues a per-site invitation (4B) to that person in the portal. The public link holds no secret, so sharing it widely is safe.

### 5. Approval

- **5A. Always two steps (today).** The operator issues an invitation, then approves the join request after comparing the fingerprint.
- **5B. Pre-approved invitation (opt-in, per invitation).** The operator approves when issuing: `invite create --pre-approve`. The first valid join request for that site name completes without a second click. Limits:
  - a TTL of at most 1h
  - single use
  - bound to one site name
  - only for invitations created directly by an operator or from an approved hosting request (4C)

  Cons: anyone holding the bundle during that hour gets an approved site. The fingerprint comparison, which catches a bundle used by the wrong machine, is skipped.

## Recommended default

- **Installer: 1B**, with 1C later. The bootstrap is short enough to read. The docs show both `curl … | sh` and "download, read, then run". The bootstrap:
  - pins the CLI version
  - verifies a SHA-256 checksum and a cosign signature (keyless, from the release workflow; TODO(verify) cosign's current keyless verification flags)
  - refuses to continue if verification fails
- **Cluster: 2A** when none is found, 2C otherwise. The k3s version is pinned in the CLI release and its download checksum verified (TODO(verify) how the k3s installer verifies its binary today). minikube and kind are not offered for sites.
- **Wizard: 3B + 3D.** 3C stays a later option for admins who can't run anything locally. The wizard asks:
  1. **Where is the data?** One or more folders or NFS mounts, each with an access rule (`public` or `group`). It's possible to choose "compute only, no datasets".
  2. **Who are users here?** Identity mapping: a static map built from a small form, or a pointer to LDAP. It shows a live `identity resolve` test and checks dataset permissions as the mapped UID (failure modes F1–F11).
  3. **How much to share?** CPU, memory, GPUs, maximum sessions per user, idle timeout and maximum lifetime. This becomes `engine.site.capacity.flavors` and per-user quotas.
  4. **How do users reach sessions?** The default for small sites is `hubTunnel`: no inbound ports, DNS, or certificates. Direct ingress is the advanced choice.
  5. **Paste the invitation** (pre-filled when launched from a join link).

  It then shows the generated values file, runs preflight, installs, and submits the join request. The values file is saved locally and printed with a hint to keep it in Git.
- **Invitations: 4A + 4B + 4C.** 4C is how "share a link to join our pool" works without making any secret public.
- **Approval: 5A stays the default.** 5B is an open question for the project lead (below). If accepted, it is off by default and enabled per invitation.
- **Leaving:** `public-pool site leave` calls `leavePool`, uninstalls the release, and optionally removes k3s if quick-join installed it.

## Consequences

- **Engine API:** add `createHostingRequest` (any logged-in user), `listHostingRequests` (operator; users see their own), and `decideHostingRequest` (operator, fresh login). Matrix rows are added. No new anonymous operation: a hosting request requires a CILogon login, so requests are rate-limited per user and attributable.
- **CLI:** new subcommands `site quick-join`, `site setup`, `site leave`, `invite create --qr [--pre-approve]`, `hosting list|approve|decline`.
- **Portal:** a `/join` page that reads the bundle from the URL fragment client-side and never posts it, and a "host a site" page.
- **Release engineering:** signed CLI releases, published checksums, and the chart embedded in the CLI at the same version. This is a hard prerequisite: the quick-join path is not offered until signing works.
- **deploy/quick-join/:** the bootstrap script lives here; Phase 0 is a dry-run stub.
- **Threat model:**
  - New entry: a leaked per-site join link or QR. Mitigations: TTL, single use, fragment-only transport, fingerprint check (5A).
  - Hosting-request spam: login required, rate limits, no side effects until approved.
  - Bootstrap tampering: signature verification.
- **Quickstart:** gains a "No Kubernetes yet?" pointer. The chart path is unchanged and remains the reference.
- **Business logic stays in the CLI and agent.** The chart gains no new install mode.

## Open questions

1. **5B (pre-approved invitations):** accept as an opt-in, or keep two steps always? It conflicts with "has to be approved" only if a human approving at issue time doesn't count as approval.
2. **Platforms for v1:** Linux x86_64 and arm64 only, with macOS and Windows supported only as existing clusters?
3. **Hosting-request eligibility:** may any CILogon user ask to host, or only users from certain IdPs or with an ACCESS account (depends on ADR-0005)?
4. **Home and residential sites:** the pool's acceptable-use policy should say whether sites on residential connections are welcome. That affects how much the wizard warns about outbound traffic from sessions. See the "other pools" entry in [roadmap.md](../roadmap.md).
