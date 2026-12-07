# Researcher guide

> Status: **Phase 0 draft.** Describes intended behavior.

Public Pool lets you open a terminal, VS Code (code-server), a Linux desktop
in your browser, or whatever else a site hosts, **right next to large
datasets**, at whichever participating site hosts them. Each site decides
what it offers, so two sites' apps of the same name may differ. You don't need to copy the data anywhere.

## First time

1. Go to the portal and **log in** with ACCESS through CILogon.
2. Open **My sites** in the hub console and note your pool ID (`sub`), shown
   there. A site admin needs it to give you an account mapping at their site. Sites only let you in if they know
   who you are there.
3. **(design)** Environment profiles (a `public-pool.yaml` in a git repo you
   own, pointing at your base image, dotfiles, and shell;
   [user-environment-profile.md](user-environment-profile.md)) aren't built
   yet.

## Launch a session

1. **Search** for a dataset (design), or open **Launch**. At the top are
   **Quick launch** (the setups you starred, one click each; hidden until you
   star one) and **Apps** (VS Code, the terminal, a desktop, and whatever else
   the sites host, as tiles). Below them, each site you may use is a tile with gauges for how
   busy it is. Sessions that are starting or running are at the very top,
   with **Open** and **Stop**; the full session history (stopped and failed
   ones too) is at the bottom.
   - Click an app to pick a site and a size together (each site shows how
     busy it is), tick **★ Add to quick launch** if you'll want it again, and
     launch.
   - Click a site for its details and its apps; ☆ on an app there stars it
     at that site with its first size.
2. The dataset page lists the sites that host it and that you can use. A site
   you can't use says why (e.g. "no account at this site").
3. Choose an **interface** (Terminal or VS Code in Phase 1) and a **size**.
4. Click **Launch**. When it's ready, it opens in a new tab at its own address.
5. `id` shows your account at that site. Your home directory and scratch
   space in a session are temporary: they go when the session stops.
   **(design)** Datasets mounted at `/data/<dataset-id>`, read-only.

## Stop a session

Use **Stop** next to the session on the Launch page. A session runs until you
stop it, or a site's maintenance window drains it. **(design)** Stopping on
their own after a period of inactivity or a maximum lifetime set by each site.
Save your work somewhere permanent: everything in the session is deleted when
it stops.

## Maintenance

When a site (or the whole hub) has maintenance coming, a yellow notice shows
at the top of every hub page, from the moment it's scheduled. If you have a
session running there, you also get an email (when the hub sends email). The
notice says what happens at the start:

- **notice**: nothing changes; it's information (for example, a hub upgrade:
  sessions keep running, but your connection to them through the hub drops for
  a few minutes).
- **cordon**: no new sessions at that site; running ones keep going. The
  site shows "Closed for maintenance" on the launch page.
- **drain**: sessions running at that site are stopped at the start. Save
  your work before then.

## What sites can see

The site runs your session on its hardware, under your account there. Each
launch carries your **ID token** from the identity provider, so the site can
check for itself that you signed in (ADR-0023): it holds your pool ID and the
claims in that token (typically your name and email) until it expires. Its
audience is this pool's hub, so it can't be used to sign in anywhere else.
Your access and refresh tokens are never sent to sites. The hub also sends
your email so the site can name and reach you. Your session namespace at the
site records your pool ID, account and email.

## Common problems

| Message | Meaning |
|---|---|
| `unmapped` | The site doesn't have an account mapping for you. Contact the site. |
| `dataset-denied` | Your account there isn't in the group that can read this dataset. |
| Files show owner `nobody` | A site configuration problem. Report it to the site. |
| Site "unreachable" | The site is offline. Try another site that hosts the data. |
| Site "Closed for maintenance" | A maintenance window cordons it. The notice at the top of the page says until when; launch at another site meanwhile. |
| Session stopped with reason `Maintenance` | The site was drained for maintenance. |
| Session shows "Lost" | The site stopped reporting. Your session may still be running there, or may be gone. |
