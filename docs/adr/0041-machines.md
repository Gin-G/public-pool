# ADR-0041: Machines: privileged workloads a site defines and the agent only switches

- **Status:** Accepted (project lead, 2026-12-23: "Yeah let's build it and run
  it on my homelab setup.")
- **Date:** 2026-12-23
- **Deciders:** project lead
- **Related:** ADR-0035 (GPU gaming desktop spike), ADR-0034 (sites own their
  templates), ADR-0028 §2 (the fence), ADR-0033 (timeouts), ADR-0037
  (approvals), [threat model](../security/threat-model.md) T-13

## Context

The project lead (2026-12-23) asked for a Steam template based on
[Steam Headless](https://github.com/Steam-Headless/docker-steam-headless), "to
just test functionality for this kind of thing in public pool. We'd need a new
template to orchestrate it through an abstracted layer in public pool. This
could be used with friends too. Maybe I have a nice gaming PC, but my buddy
doesn't, or a group of friends. Let's leave out the renting."

It can't be a session. Its entrypoint must be root, and its documented setups
are `privileged` or `SYS_ADMIN` with seccomp off, with `/dev/uinput` and
`/dev/fuse`. Nor can a locked-down image of our own: Steam's sandbox needs user
namespaces, and `unshare --user` in a session pod is refused ("Operation not
permitted", containerd's default seccomp profile, k3s 1.36). That settles
ADR-0035's option A.

## Decision drivers

- Ordinary sessions, the fence and the agent's rights in session namespaces
  don't change.
- A stolen agent token, or a compromised hub, still can't create privileged
  code (T-1, T-12).
- One GPU, one player at a time, and nothing of one person's left for the next.
- Not tied to Steam.

## Options

### A. Let the agent create privileged pods

A `gamingDesktop` kind, with a fence that admits its shape (ADR-0035 B).

- **Pros:** fits the session code; a pod per launch.
- **Cons:** the agent's token could then make privileged pods. The fence would
  have to pin every field of a pod that is root on its node, and one mistake
  gives away the cluster.

### B. The chart defines the machine; the agent switches it on and off

The site writes a **machine** in its values: image, privileges, GPU, storage.
The chart renders it as a StatefulSet in a namespace of its own. The agent may
scale it between 0 and 1, and nothing else.

- **Pros:** no new right to create anything. The site's values are the only
  place a privileged spec comes from. Works for any image with a VNC server.
- **Cons:** adding a machine takes a chart change. Machines have a fixed size.
  Whoever uses a privileged one can still take over its node.

### C. A virtual machine per person (KubeVirt)

- **Pros:** a real boundary around root.
- **Cons:** needs KubeVirt, and a GPU passed through whole, which the host can't
  use meanwhile. Too much to find out whether this is wanted.

## Decision

**B**, off unless a site lists a machine. Look at **C** before offering
machines to people the site's owner doesn't know.

- **Template.** Each entry of `publicPool.machines` is a template of kind
  `machine`, with approvals, bans and an icon like any other. It has one size,
  `machine`, with the resources the site gave it, which count against limits.
  Console templates can't be machines.
- **One at a time.** A ConfigMap the chart makes holds the claim: route, work
  order, a hash of the owner, since when, and the time limits. The agent
  claims, switches off, waits until no pod is left, then switches on. Someone
  else's launch fails with `MachineBusy`.
- **Clean.** Home is an emptyDir. `storage` is kept and shared (games).
- **Screen.** A second, unprivileged container from the desktop image serves
  noVNC and connects to the machine's own VNC server on localhost. Steam
  Headless's own page can't be used: its sound goes to a second port, and the
  tunnel carries one.
- **Ending.** Stop, idle timeout and longest run, all by the agent. It also
  switches off any machine nobody has claimed, from its start.
- **No `replicas` in the chart**, so an upgrade or Argo CD sync doesn't end a
  session. Kubernetes therefore starts a new machine once, until the agent
  switches it off.

## Consequences

- The invariant "session pods stay Pod Security `restricted`" holds, and now
  says that machines aren't session pods.
- New values `publicPool.machines`; a namespace `<system>-machines`, labelled
  `privileged` when a machine is; new agent rights there. The admission fence
  is unchanged. Installed pools change only if they list a machine.
- T-13 records what isn't prevented.
- Kubernetes doesn't enforce a machine's longest run, as it does a session's.
- Settings files (ADR-0039) aren't written into machines.
- `deploy/k3s-local/machines.sh` proves the switching and the agent's rights on
  a real cluster, with a stand-in for the machine.

## Open questions / TODO(verify)

- [x] Steam Headless on a GPU node: its `debian` image starts (about 50 s with
      the image present) and renders on an NVIDIA T1000, time-sliced with
      another workload (2026-12-23, k3s 1.36).
- [ ] Do games run? None was tried.
- [ ] Its `latest` image is a rewrite with no VNC server: its own web page
      streams over WebRTC, with sound. Can a machine use that instead?
- [ ] How playable noVNC is. Sound, controllers and a proper game stream
      (Sunshine and Moonlight, or WebRTC) need a media path the tunnel doesn't
      carry (ADR-0035 §2).
- [x] Its X server uses the node's GPU and a virtual terminal. On a laptop whose
      screen is on another GPU, the person's desktop stayed in front.
- [ ] Valve's terms for sharing a machine and its installed games.
- [ ] Show on the Launch page that a machine is in use, before someone tries.

## Links

- [Steam Headless compose files](https://github.com/Steam-Headless/docker-steam-headless/tree/master/docs/compose-files)
