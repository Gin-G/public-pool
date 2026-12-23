# User guide

Public Pool lets you run things on computers in other places, from your
browser: VS Code, a terminal, a Linux desktop, or whatever else a site hosts.
A **site** is a Kubernetes cluster someone has added to the pool. Each site
decides what it offers and who may use it, so two sites' apps of the same name
may differ.

## First time

1. Get access. Someone who runs the pool, or one of its sites, adds you by
   email.
2. Open the pool's address and **sign in**. It uses the sign-in the pool's
   operator chose (for example your organization's account). Use the account
   with the email you were added by.
3. Open **Launch**. You see the sites you have access to, and the apps their
   admins approved for you.

**Ask for an app.** Each site's admins decide who may run which app, at which
size: they might give you VS Code with 2 CPU and 8 GB, and not a larger size or
another app. To ask for one, open **My sites**, choose the app, size and site
under **Ask for an app**, and add a note. The answer shows there too. Launch
pages also link to the form for apps and sizes you don't have.

If a launch says you have no account at a site, send the site's admin your
**subject**, shown at the top of **My sites**. Some sites map each person to an
existing account by hand.

## Launch a session

The Launch page shows, on the left:

- sessions that are starting or running, with **Open** and **Stop**;
- **Quick launch**: the setups you starred, one click each (hidden until you
  star one);
- **Apps** approved for you, as tiles.

On the right (below, on a phone) are the **sites** you may use, with gauges for
how busy each one is. The **Session history** tab lists every session you've
started; a launch that just failed is also explained at the top of the page.

Then:

1. Click an app to pick a site and a size together, or click a site to see
   its apps.
2. Tick **★ Add to quick launch** if you'll want it again.
3. Click **Launch**. The first launch of an app at a site can take a few
   minutes while the site downloads it. When it's ready, click **Open**.

A session opens only for you. A link to it doesn't work for anyone else.

**Your files are temporary.** Everything in a session, your home directory
included, is deleted when it stops. Push your work to git or copy it somewhere
else first.

**Your settings can follow you.** See [Settings](#settings-in-every-session).

**Machines.** Some sites offer a whole computer, such as a gaming PC running
Steam. It has one size, `machine`, and one person uses it at a time: if it's
taken, your launch fails and says so. Your home directory on it is deleted when
you stop, sign-ins included, but installed games stay for everyone. The site's
admins control the machine, so sign in to Steam only on one whose owner you
trust. Stop it when you're done, so the next person can play.

**The network.** Unless the site turned it off, a session can reach the public
internet. It can't reach the site's own network, except where the site's admin
opened it.

## Settings in every session

**Settings**, at the top of every page, holds text files you want in every
session, whichever site it runs at: `.bashrc` with your aliases and prompt,
`.gitconfig` with your name, editor settings. Pick a file, or start a new one,
edit it in the browser and click **Save**.

- They're written into your home directory when a session starts. Sessions
  already running keep what they had.
- It goes one way: a change you make to `.bashrc` inside a session is lost with
  the session. Copy it into Settings to keep it.
- `.bashrc` works in web terminals as it is. If you also have a
  `.bash_profile` or `.profile`, load `.bashrc` from it yourself.
- VS Code's settings are `.local/share/code-server/User/settings.json`.
- Up to 20 files, 64 KiB together, text only.

**Don't put passwords, tokens or keys there.** The people who run a site you
launch at can read these files, and so can the people who run the hub.

## When a session ends

- You click **Stop**.
- It sat idle: nothing was sent to it from your browser for a while (2 hours
  unless the pool or site set another time). A computation left running in a
  closed tab counts as idle.
- It reached the longest it may run there (7 days unless set otherwise).
- The site is drained for maintenance.

Signing out of the pool closes your open connections, but the session keeps
running until you sign in again or one of the above happens.

## Maintenance

When a site, or the whole pool, has maintenance coming, a yellow notice shows
at the top of every page from the moment it's scheduled. If you have a session
running there you also get an email, when the pool sends email. The notice says
what happens at the start:

- **notice**: nothing changes. For example, during a hub upgrade sessions keep
  running, but your connection to them drops for a few minutes.
- **cordon**: no new sessions at that site; running ones keep going.
- **drain**: sessions at that site are stopped. Save your work before then.

## What a site can see

A session runs on someone else's computer. **The people who run the site can
see everything in it**, as with any computer you don't own. Don't put secrets
in a session at a site you don't trust.

Each launch also gives the site:

- your **ID token** from the sign-in, so the site can check for itself that you
  signed in. It holds your subject and usually your name and email. It can't be
  used to sign in anywhere, and it expires. Your access and refresh tokens are
  never sent.
- your [settings files](#settings-in-every-session), if you have any.
- your email, so the site can name your session and reach you. The site keeps
  your subject, email and account name with your session.

Traffic to a session passes through the hub, so the people who run the hub
could see it too.

## Common problems

| Message | Meaning |
|---|---|
| Not invited to this hub | Nobody has added this account. Give the operator the email and subject the page shows. |
| Nothing approved for you yet, or "a site admin hasn't approved you for that app at that size" | Ask for it under **My sites**. |
| Stopped with `AccessRevoked` | The site's admins took away your access, or your approval for that app or size. |
| `Unmapped` | The site has no account for you. Ask its admin to add you. |
| `ErrImagePull`, `ImagePullBackOff` | The site couldn't download the app. Tell the site's admin. |
| `SiteNotReady` | The site is failing one of its own checks and runs nothing until it's fixed. Try another site. |
| Site "Unreachable" | The site is offline. Try another site. |
| Site "Closed for maintenance" | The notice at the top of the page says until when. |
| Stopped with `IdleTimeout` or `MaxLifetime` | It reached a time limit (above). |
| Stopped with `Maintenance` | The site was drained. |
