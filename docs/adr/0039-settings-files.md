# ADR-0039: Settings files that follow a person to every site

- **Status:** Accepted (2026-12-22). The project lead: "my bash settings
  should get applied wherever I launch, so that should be a central config in
  the UI that is basically a web based text editor."
- **Date:** 2026-12-22
- **Deciders:** project lead
- **Related:** ADR-0025 (portable workspaces; its profile page is replaced by
  this), ADR-0027 (what the hub stores), ADR-0028 §2 (the fence), ADR-0036 §4
  (the dropped git-based profile), threat model T-1 and T-2

## Context

A session's home directory is empty when it starts and gone when it ends.
People want their shell, git and editor settings in every session, at whichever
site it runs. The git-based environment profile (dropped by ADR-0036) needed
credentials at each site and ran the person's install script. ADR-0025 needs
object storage before it can carry anything.

## Decision drivers

- The same environment at every site, with nothing for a site to set up.
- Edited in the browser, in one place.
- The hub must not gain a way to run things at a site or shape a pod.
- Nothing new that stores secrets.

## Options

### Option A: text files kept at the hub, sent with each launch

- **Pros:** works at every site with no storage. Small, and easy to reason about.
- **Cons:** settings only, not work: files made in a session still end with it.

### Option B: a home directory on object storage (ADR-0025)

- **Pros:** carries work as well.
- **Cons:** needs a bucket, short-lived credentials per person and a sync
  process in the pod, and a fence that allows it. Much more to build and to trust.

### Option C: a git repository the session clones

- **Pros:** people who keep dotfiles have one.
- **Cons:** private repositories need credentials at the site; public ones
  aren't for everybody. No editor.

## Decision

**Option A.** B stays a possible later step for people's work, and A doesn't
stand in its way.

- **Settings page** (`/settings` in the console) for everyone who may sign in:
  a list of files and a text editor. A person sees and changes only their own.
  At most 20 files and 64 KiB together; plain relative paths inside the home
  directory; text only.
- **Data, not instructions.** The launch order carries paths and text
  (`files`). The site decides how they get there, and checks them again. The
  agent adds an init container that runs the session's own image, as the same
  person with the same restrictions as the session, and mounts only the empty
  home. It can do nothing the session couldn't do a second later.
- **Only in the signed order.** The hub adds the files when it signs the
  launch, and not to the payload it keeps, so they are in no API answer. The
  signed copy is wiped when the site takes the order, as for ID tokens
  (ADR-0027).
- **Not for secrets.** The page says so, and refuses a file with a private
  key in it. Anyone who runs a site you launch at can read them, and so can
  the hub's operators.
- **`.bashrc` just works.** Web terminals start login shells, which don't read
  it. When someone has a `.bashrc` and no `.bash_profile`, `.bash_login` or
  `.profile`, the agent adds a `.bash_profile` that does.
- **One way.** Changes inside a session don't come back, and a running session
  doesn't change when the files do.

## Consequences

- Migration 0023 (`engine.home_files`). Orders grow by up to 64 KiB, so one
  answer to an agent now holds at most 512 KiB of them; the rest follow at its
  next pull.
- An agent from before this ignores the files: sessions start without them.
- The fence needed no change: an init container and an emptyDir, as before.
- A compromised hub could change someone's `.bashrc`, and so run commands as
  that person inside their own session at a site. It could already open
  that session (T-4a).
- Programs that insist on a file they own being writable are fine: files are
  the person's, mode 0600.

## Links

- `engine/homefiles`, `engine/hub/homestore`, `engine/hub/console/settings.go`,
  `product/sessions/native`
