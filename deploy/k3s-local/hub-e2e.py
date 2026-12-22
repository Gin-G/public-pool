#!/usr/bin/env python3
"""End-to-end enrollment test on the local k3s hub+site (deploy/k3s-local/README.md).

Drives the real flow the way people would (ADR-0014): everyone signs in
through Dex, the operator invites the site admin, the agent prints a code,
the site admin confirms it at /join, and the operator approves. Also checks
the refusals. Needs hub-setup.sh to have run. Standard library only.

  E1  anonymous visitors are sent to sign in
  E2  someone who wasn't invited is turned away (signIn: invited)
  E3  the operator signs in and sees the operator console
  E4  the operator invites the site admin by email (gets a message to send);
      that lets them sign in, and it waits under their My sites
  E5  the agent runs preflight and prints a code; nothing reaches the operator yet
  E6  someone else can look the code up but can't confirm it
  E7  the site admin confirms it; the operator sees who did
  E8  the operator approves; the agent sees it and stores its credential
  E9  a restarted agent stays joined without asking again
  E10 a hosting request: the site admin asks, the operator declines
  E11 the public surface: internal listener hidden, old endpoint gone, proofs required
  E12 the hub's own cluster (localJoin, ADR-0015): no invitation or code, one approval
  E13 a stale sign-in (freshLogin=1m) is renewed with at most one prompt, back to the form
  E15 people and roles (ADR-0017): access by email before a first sign-in, launching
      as a site user, suspension (sessions stop, sign-in refused), restore, and an
      access request approved by the site admin
  E18 limits (ADR-0022): a site admin limits sessions per person; a launch over it
      is refused, naming the limit
  E17 sizes (ADR-0021): a site admin adds a size in the console; the site's limits
      refuse one over them; a session runs with exactly the new size
  E16 site-owned templates (ADR-0034): the site's admins add a template in the
      console and turn it off; the operator bans one and lifts the ban
  E14 the operator launches a web terminal, code-server and a desktop on the site,
      opens each through the hub tunnel, and stops it (ADR-0016, ADR-0034)
  E20 settings files (ADR-0039): a .bashrc saved on the Settings page is in the
      terminal session's home, exactly as typed, and its shell loads it
  E21 hub replicas (ADR-0038; skipped with one): every replica serves the open
      session, and it answers again after the one holding the tunnel is killed

E1-E11 run with engine.site.localJoin=false, so this hub+site cluster joins
like any other site; E12 turns it back on (the chart default).

Every check prints PASS or FAIL; exit status 1 if any failed.
--keep: don't reset enrollment state first (default: reset so the run is repeatable).
"""

import html
import http.cookiejar
import json
import os
import re
import socket
import ssl
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
os.environ.setdefault("KUBECONFIG", os.path.expanduser("~/.kube/k3s-local.yaml"))
NS, REL = "public-pool", "pp"
# The defaults are the local k3s; deploy/kind-local/e2e.sh runs the same test
# on a throwaway kind cluster by setting these.
DOMAIN = os.environ.get("PP_E2E_DOMAIN", "k3s.localhost")
PORT = int(os.environ.get("PP_E2E_PORT", "443"))  # where 127.0.0.1 serves HTTPS
CA = os.environ.get("PP_E2E_CA", os.path.join(HERE, ".pki", "ca.crt"))
EXTRA_VALUES = [f for f in os.environ.get("PP_E2E_VALUES", "").split(":") if f]
HUB = f"https://pool.{DOMAIN}"
MAIL = f"https://mail.{DOMAIN}"  # Mailpit (mail.yaml)
AGENTS = f"https://pool-agents.{DOMAIN}"
PASSWORD = "public-pool-dev"
SITE = "k3s-local"
# The site's own sessions host, a path per session (ADR-0018, ADR-0029).
SESSIONS = f"pool-sessions-{SITE}.{DOMAIN}"
AGENT = f"deploy/{REL}-public-pool-agent"
CRED = f"{REL}-public-pool-credential"

failures = 0


def ok(msg):
    print(f"  PASS  {msg}")


def bad(msg):
    global failures
    failures += 1
    print(f"  FAIL  {msg}")


def check(cond, msg, detail=""):
    ok(msg) if cond else bad(f"{msg}{': ' + detail if detail else ''}")
    return cond


def section(t):
    print(f"\n== {t}")


# *.DOMAIN -> 127.0.0.1 (Traefik), as browsers do for .localhost names; port
# 443 -> PORT when the cluster's HTTPS is published on another host port.
_real_getaddrinfo = socket.getaddrinfo


def _getaddrinfo(host, port=None, *a, **kw):
    if isinstance(host, str) and (host == DOMAIN or host.endswith("." + DOMAIN)):
        host = "127.0.0.1"
        if port in (443, "443", "https"):
            port = PORT
    return _real_getaddrinfo(host, port, *a, **kw)


socket.getaddrinfo = _getaddrinfo
TLS = ssl.create_default_context(cafile=CA)


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *a, **kw):
        return None


class Browser:
    """Cookie jar + redirects, enough for the Dex login and the console's forms."""

    def __init__(self, follow=True):
        self.jar = http.cookiejar.CookieJar()
        handlers = [
            urllib.request.HTTPSHandler(context=TLS),
            urllib.request.HTTPCookieProcessor(self.jar),
        ]
        if not follow:
            handlers.append(NoRedirect())
        self.opener = urllib.request.build_opener(*handlers)

    def req(self, method, url, form=None, headers=None):
        data = (
            urllib.parse.urlencode(form, doseq=True).encode()
            if form is not None
            else None
        )
        r = urllib.request.Request(url, data=data, method=method, headers=headers or {})
        if form is not None:
            r.add_header("Content-Type", "application/x-www-form-urlencoded")
            r.add_header("Origin", HUB)
        try:
            with self.opener.open(r, timeout=30) as resp:
                return (
                    resp.status,
                    resp.geturl(),
                    resp.read().decode(),
                    dict(resp.headers),
                )
        except urllib.error.HTTPError as e:
            return e.code, e.geturl(), e.read().decode(), dict(e.headers)

    def login(self, email):
        status, url, body, _ = self.req("GET", HUB + "/auth/login")
        m = re.search(
            r'<form[^>]*method="post"[^>]*action="([^"]+)"', body
        ) or re.search(r'action="([^"]+)"', body)
        if not m:
            return status, url, body
        action = urllib.parse.urljoin(url, html.unescape(m.group(1)))
        return self.req("POST", action, {"login": email, "password": PASSWORD})[:3]


def csrf(body):
    m = re.search(r'name="csrf" value="([^"]+)"', body)
    return m.group(1) if m else ""


def kubectl(*args, check_=True, input_=None):
    p = subprocess.run(
        ["kubectl", *args], capture_output=True, text=True, input=input_, check=False
    )
    if check_ and p.returncode != 0:
        raise RuntimeError(f"kubectl {' '.join(args)}: {p.stderr.strip()}")
    return p.stdout


def agent_log():
    return kubectl("-n", NS, "logs", AGENT, check_=False)


def wait_log(pattern, timeout, since=""):
    deadline = time.time() + timeout
    while time.time() < deadline:
        m = re.search(pattern, agent_log())
        if m:
            return m
        time.sleep(3)
    return None


def psql(sql):
    return kubectl(
        "-n",
        NS,
        "exec",
        f"{REL}-public-pool-db-1",
        "-c",
        "postgres",
        "--",
        "psql",
        "-d",
        "public_pool",
        "-tAc",
        sql,
    )


def helm_local_join(on, *extra):
    """Upgrade the release with engine.site.localJoin on or off (plus extra
    --set values) and wait for it."""
    p = subprocess.run(
        [
            "helm",
            "upgrade",
            REL,
            os.path.join(HERE, "..", "..", "charts", "public-pool"),
            "-n",
            NS,
            "-f",
            os.path.join(HERE, "values.yaml"),
            *[x for f in EXTRA_VALUES for x in ("-f", f)],
            "--set",
            f"engine.site.localJoin={'true' if on else 'false'}",
            *[x for v in extra for x in ("--set", v)],
        ],
        capture_output=True,
        text=True,
        check=False,
    )
    if p.returncode != 0:
        raise RuntimeError(f"helm upgrade: {p.stderr.strip()}")
    for d in ("hub", "agent"):
        kubectl(
            "-n",
            NS,
            "rollout",
            "status",
            f"deploy/{REL}-public-pool-{d}",
            "--timeout=180s",
        )


def mailpit(method, path):
    """Call the Mailpit API; returns parsed JSON (or None)."""
    req = urllib.request.Request(MAIL + path, method=method)
    with urllib.request.urlopen(req, context=TLS, timeout=30) as resp:
        body = resp.read().decode()
    return json.loads(body) if body.strip().startswith(("{", "[")) else None


def wait_mail(to, timeout=30):
    """The newest message to `to` (subject, text), or None."""
    deadline = time.time() + timeout
    while time.time() < deadline:
        for m in (mailpit("GET", "/api/v1/messages") or {}).get("messages", []):
            if any(a.get("Address") == to for a in m.get("To", [])):
                full = mailpit("GET", f"/api/v1/message/{m['ID']}")
                return m.get("Subject", ""), full.get("Text", "")
        time.sleep(2)
    return None


def reset():
    """Forget every person, invitation, request, site, session, and caught email (operators stay); restart the agent fresh."""
    mailpit("DELETE", "/api/v1/messages")
    psql(
        "TRUNCATE engine.route_sessions, engine.session_tokens, engine.work_orders, engine.limits, engine.site_sizes, engine.site_templates, engine.template_bans, engine.site_networks, engine.maintenance_windows, engine.access_requests, engine.pending_access,"
        " engine.site_denials, engine.site_users, engine.members, engine.site_contacts, engine.sites, engine.device_enrollments, engine.enrollments, engine.invitations,"
        " engine.hosting_requests, engine.people, engine.audit, engine.web_sessions, engine.proof_jtis"
        # CASCADE: tables added later that reference these are reset too.
        " CASCADE"
    )
    kubectl(
        "-n",
        NS,
        "delete",
        "secret",
        CRED,
        f"{REL}-public-pool-local-site",
        "--ignore-not-found",
    )
    kubectl("-n", NS, "rollout", "restart", AGENT)
    kubectl("-n", NS, "rollout", "status", AGENT, "--timeout=120s")


def wait_hub(timeout=120):
    """Wait until the hub answers through the ingress (a rollout may still be finishing)."""
    deadline = time.time() + timeout
    while time.time() < deadline:
        if Browser(follow=False).req("GET", HUB + "/")[0] not in (502, 503, 504):
            return True
        time.sleep(2)
    return False


def flash(resp):
    """The flash message a redirect carried, or the page text."""
    return urllib.parse.unquote_plus(resp[1]) + resp[2]


# The site's own templates (the chart's publicPool.sessions.templates), by kind.
TEMPLATE_OF = {
    "terminal": "terminal",
    "codeServer": "code-server",
    "desktop": "desktop",
}

SESSION_CHECKS = {
    # interface: (what the page must contain, a readable name)
    "terminal": ("ttyd", "web terminal"),
    "codeServer": ("code-server", "code-server"),
    # The desktop's index.html sends noVNC to its WebSocket under the session.
    "desktop": ("vnc.html", "desktop"),
}


def order_route(oid):
    return psql(f"SELECT route_id FROM engine.work_orders WHERE id = '{oid}'").strip()


def order_state(oid):
    out = psql(
        f"SELECT state || '|' || coalesce(status->>'reason', '') || '|' || coalesce(status->>'message', '') FROM engine.work_orders WHERE id = '{oid}'"
    )
    return (out.strip().split("|") + ["", "", ""])[:3]


def sessions_e2e():
    time.sleep(10)  # E13's upgrade restarted the hub; let the ingress catch up
    wait_hub()
    op = Browser()
    st, url, body = op.login("operator@example.org")
    if not check(
        st == 200 and "Pool operator console" in body,
        "operator signs in",
        f"{st} {url}",
    ):
        return
    deadline = time.time() + 180
    page = ""
    while time.time() < deadline:
        page = op.req("GET", f"{HUB}/app/sites/{SITE}")[2]
        if 'href="/app/apps/' in page and SITE in page:
            break
        time.sleep(5)
    if not check(
        'href="/app/apps/' in page,
        "the site's launch page offers its templates",
        page[-400:],
    ):
        return
    check(
        all(t in page for t in ("Terminal", "VS Code", "Desktop")),
        "the terminal, VS Code and the desktop are offered",
    )
    settings_save(op)
    for iface, (needle, label) in SESSION_CHECKS.items():
        token = csrf(op.req("GET", f"{HUB}/app/sites/{SITE}")[2])
        before = set(
            psql("SELECT id FROM engine.work_orders WHERE type = 'session.v1'").split()
        )
        r = op.req(
            "POST",
            HUB + "/app/sessions",
            {
                "csrf": token,
                "site": SITE,
                "template": TEMPLATE_OF[iface],
                "flavor": "small",
            },
        )
        if not check("Starting" in flash(r), f"{label}: launched", flash(r)[:200]):
            continue
        new = (
            set(
                psql(
                    "SELECT id FROM engine.work_orders WHERE type = 'session.v1'"
                ).split()
            )
            - before
        )
        if not check(len(new) == 1, f"{label}: one work order"):
            continue
        oid = new.pop()
        state = ["queued", "", ""]
        deadline = time.time() + 900  # first pulls of the images can be slow
        while time.time() < deadline and state[0] in ("queued", "delivered"):
            time.sleep(5)
            state = order_state(oid)
        if not check(
            state[0] == "running", f"{label}: running at the site", "|".join(state)
        ):
            continue
        st, url, body, _ = op.req("GET", f"{HUB}/app/sessions/{oid}/open")
        u = urllib.parse.urlparse(url)
        sess = f"https://{u.hostname}/s/{order_route(oid)}/"
        check(
            u.hostname == SESSIONS and u.path.startswith(f"/s/{order_route(oid)}/"),
            f"{label}: opened under its own path on the sessions host",
            url[:120],
        )
        check(
            st == 200 and needle in body,
            f"{label}: the real interface answers through the tunnel",
            f"{st} {body[:200]}",
        )
        # Anyone without the owner's hub login is sent to the hub to prove it
        # (ADR-0023), where only the owner gets a code.
        stranger = Browser(follow=False)
        sst, _, _, shdrs = stranger.req("GET", sess)
        check(
            sst == 303
            and (shdrs.get("Location") or "").startswith(HUB + "/sessions/authorize"),
            f"{label}: nobody else gets in (sent to the hub to sign in as the owner)",
            f"{sst} {shdrs.get('Location')}",
        )
        check(
            stranger.req("GET", f"https://{SESSIONS}/")[0] == 404
            and "Pool operator console" not in op.req("GET", f"https://{SESSIONS}/")[2],
            f"{label}: the sessions host serves sessions only, never the console",
        )
        ns = kubectl(
            "get",
            "pods",
            "-A",
            "-l",
            f"public-pool.io/work-order={oid}",
            "-o",
            "jsonpath={.items[0].spec.securityContext.runAsUser}",
        )
        where = kubectl(
            "get",
            "pods",
            "-A",
            "-l",
            f"public-pool.io/work-order={oid}",
            "-o",
            "jsonpath={.items[0].metadata.namespace}",
        )
        email = kubectl(
            "get",
            "ns",
            where,
            "-o",
            "jsonpath={.metadata.annotations.public-pool\\.io/email}",
            check_=False,
        )
        check(
            where == "pp-s-operator" and email == "operator@example.org",
            f"{label}: in the namespace named after its owner (pp-s-operator), with their email",
            f"{where} {email}",
        )
        check(
            ns == "20001",
            f"{label}: runs as the operator's mapped account (uid 20001)",
            ns,
        )
        if iface == "terminal":
            settings_check(oid)
            replicas_e2e(op, sess, needle)
        r = op.req(
            "POST",
            f"{HUB}/app/sessions/{oid}/stop",
            {"csrf": csrf(op.req("GET", f"{HUB}/app/sites/{SITE}")[2])},
        )
        deadline = time.time() + 120
        while time.time() < deadline and order_state(oid)[0] != "stopped":
            time.sleep(3)
        check(order_state(oid)[0] == "stopped", f"{label}: stopped")
        check(
            op.req("GET", sess)[0] == 410,
            f"{label}: its address says the session ended",
        )


# Characters a shell, a form or Kubernetes would change if handled carelessly.
BASHRC = """# e2e: "quotes", 'single', \\ and <html> & $$ $(HOME)
export PP_E2E_SETTING='it works'
alias ll='ls -l'
"""


def settings_save(op):
    section("E20 settings files (ADR-0039)")
    page = op.req("GET", HUB + "/settings?file=.bashrc")[2]
    form = {"csrf": csrf(page), "path": ".bashrc", "content": BASHRC}
    if 'name="new"' in page:
        form["new"] = "1"
    r = op.req("POST", HUB + "/settings", form)
    check("Saved .bashrc" in flash(r), "saved on the Settings page", flash(r)[:200])


def settings_check(oid):
    pod = f"public-pool.io/work-order={oid}"
    ns, name = kubectl(
        "get", "pods", "-A", "-l", pod,
        "-o", "jsonpath={.items[0].metadata.namespace} {.items[0].metadata.name}",
    ).split()  # fmt: skip

    def sh(*cmd):
        return kubectl("-n", ns, "exec", name, "--", *cmd, check_=False)

    got = sh("sh", "-c", 'cat "$HOME/.bashrc"')
    check(got == BASHRC, "the session has it, exactly as typed", repr(got))
    got = sh("bash", "-lc", 'echo "$PP_E2E_SETTING"').strip()
    check(got == "it works", "the terminal's shell loads it", repr(got))
    stored = psql(f"SELECT payload FROM engine.work_orders WHERE id = '{oid}'")
    check("PP_E2E_SETTING" not in stored, "the hub's record of the launch doesn't")


def replicas_e2e(op, sess, needle):
    hub = "app.kubernetes.io/component=hub"
    pods = {}
    for line in kubectl(
        "-n", NS, "get", "pods", "-l", hub, "--field-selector=status.phase=Running",
        "-o", 'jsonpath={range .items[*]}{.metadata.name} {.status.podIP}{"\\n"}{end}',
    ).splitlines():  # fmt: skip
        name, ip = line.split()
        pods[ip] = name
    section("E21 hub replicas (ADR-0038)")
    if len(pods) < 2:
        print("  skipped: one replica")
        return

    def holder():
        return pods.get(
            psql(
                "SELECT split_part(r.address, ':', 1) FROM engine.site_tunnels t JOIN engine.hub_replicas r"
                f" ON r.id = t.replica_id WHERE t.site_name = '{SITE}'"
            ).strip()
        )

    first = holder()
    check(first is not None, "the database says which replica holds the tunnel")
    answers = [op.req("GET", sess) for _ in range(20)]
    check(
        all(a[0] == 200 and needle in a[2] for a in answers),
        "20 requests across the replicas all reach the session",
        str([a[0] for a in answers]),
    )
    dead = next(ip for ip, name in pods.items() if name == first)
    kubectl("-n", NS, "delete", "pod", first, "--grace-period=0", "--force")
    killed = time.time()
    # Answers before the site has another tunnel would prove nothing: the pod
    # may not be dead yet.
    held = (
        "SELECT r.address FROM engine.site_tunnels t JOIN engine.hub_replicas r"
        f" ON r.id = t.replica_id WHERE t.site_name = '{SITE}'"
    )
    moved = took = None
    while time.time() < killed + 90 and took is None:
        if psql(held).strip().split(":")[0] not in ("", dead):
            moved = moved or time.time() - killed
            if all(op.req("GET", sess)[0] == 200 for _ in range(5)):
                took = time.time() - killed
                break
        time.sleep(0.5)
    check(moved is not None, "the site's tunnel moves to another replica")
    check(took is not None, "the session answers through it", "not within 90s")
    if took is not None:
        print(f"  (tunnel moved after {moved:.1f}s, answering after {took:.1f}s)")
    gone = kubectl("-n", NS, "get", "pod", first, "--ignore-not-found", "-o", "name")
    check(gone == "", "the killed replica is really gone", gone)
    check(op.req("GET", HUB + "/")[0] == 200, "still signed in")
    kubectl("-n", NS, "rollout", "status", f"deploy/{REL}-public-pool-hub", "--timeout=180s")  # fmt: skip


def templates_e2e():
    """E16: the site owns its templates; operators can only ban (ADR-0034)."""
    psql(
        f"DELETE FROM engine.site_templates WHERE site_name = '{SITE}' AND spec IS NOT NULL"
    )
    psql("DELETE FROM engine.template_bans")
    op = Browser()
    st, url, _ = op.login("operator@example.org")
    if not check(st == 200, "operator signs in", f"{st} {url}"):
        return
    site = op.req("GET", f"{HUB}/sites/{SITE}?tab=apps")[2]
    check(
        f"What {SITE} hosts" in site and "in the site's chart" in site,
        "the site's page lists its chart's templates",
    )

    def add(name, title, kind, image, port=""):
        page = op.req("GET", f"{HUB}/sites/{SITE}?tab=apps")[2]
        return op.req(
            "POST",
            f"{HUB}/sites/{SITE}/templates",
            {
                "csrf": csrf(page),
                "template": name,
                "title": title,
                "kind": kind,
                "image": image,
                "port": port,
                "return": f"/sites/{SITE}?tab=apps",
            },
        )

    r = add("app", "App", "web", "docker.io/tsl0922/ttyd:1.7.8", "80")
    check("1024-65535" in flash(r), "a web template on port 80 is refused")
    r = add("second-shell", "Second shell", "terminal", "docker.io/tsl0922/ttyd:1.7.8")
    check(
        "Added Second shell" in flash(r),
        "the site's admins add a template in the console",
        flash(r)[:200],
    )
    launch = op.req("GET", f"{HUB}/app/sites/{SITE}")[2]
    check("Second shell" in launch, "it's offered at once")

    # The site admin turns it off at this site; the hub then refuses it too.
    site = op.req("GET", f"{HUB}/sites/{SITE}?tab=apps")[2]
    r = op.req(
        "POST",
        f"{HUB}/sites/{SITE}/templates/second-shell",
        {"csrf": csrf(site), "size": "small", "return": f"/sites/{SITE}"},
    )
    check("Saved" in flash(r), "the site admin turns it off here", flash(r)[:200])
    launch = op.req("GET", f"{HUB}/app/sites/{SITE}")[2]
    check("Second shell" not in launch, "it's no longer offered at this site")
    r = op.req(
        "POST",
        HUB + "/app/sessions",
        {
            "csrf": csrf(launch),
            "site": SITE,
            "template": "second-shell",
            "flavor": "small",
        },
    )
    check("error=" in r[1] or "isn" in flash(r), "launching it anyway is refused")

    # The operator bans one of the site's own templates, then lifts the ban.
    tab = op.req("GET", HUB + "/?tab=templates")[2]
    check(
        "What sites host" in tab, "the operators' Templates tab lists sites' templates"
    )
    r = op.req(
        "POST",
        HUB + "/template-bans",
        {
            "csrf": csrf(tab),
            "site": SITE,
            "template": "terminal",
            "reason": "e2e",
            "return": "/?tab=templates",
        },
    )
    check("Banned" in flash(r), "the operator bans the terminal here", flash(r)[:200])
    check(
        'href="/app/apps/terminal' not in op.req("GET", f"{HUB}/app/sites/{SITE}")[2],
        "nobody is offered it",
    )
    psql("DELETE FROM engine.template_bans")
    psql(
        f"DELETE FROM engine.site_templates WHERE site_name = '{SITE}' AND spec IS NOT NULL"
    )


def sizes_e2e():
    """E17: a site admin sets sizes in the console; the site's limits cap them."""
    psql(f"DELETE FROM engine.site_sizes WHERE site_name = '{SITE}'")
    op = Browser()
    st, url, _ = op.login("operator@example.org")
    if not check(st == 200, "operator signs in", f"{st} {url}"):
        return
    page = op.req("GET", f"{HUB}/sites/{SITE}?tab=apps")[2]
    check(
        "Sizes at" in page and "come from the site" in page,
        "the site page lists the chart's sizes",
    )

    def save(name, cpu, memory="1Gi"):
        page = op.req("GET", f"{HUB}/sites/{SITE}?tab=apps")[2]
        return op.req(
            "POST",
            f"{HUB}/sites/{SITE}/sizes",
            {
                "csrf": csrf(page),
                "size": name,
                "cpu": cpu,
                "memory": memory,
                "disk": "2Gi",
                "return": f"/sites/{SITE}",
            },
        )

    r = save("huge", "99")
    check(
        "over this site" in flash(r),
        "a size over the site's limits is refused",
        flash(r)[:200],
    )
    r = save("tiny", "500m")
    check("Saved size tiny" in flash(r), "the site admin adds a size", flash(r)[:200])
    launch = "".join(
        op.req("GET", f"{HUB}/app/apps/{t}?site={SITE}")[2]
        for t in ("terminal", "desktop", "code-server")
    )
    if not check(f'value="{SITE}/tiny"' in launch, "the app pages offer it"):
        return
    r = op.req(
        "POST",
        HUB + "/app/sessions",
        {"csrf": csrf(launch), "site": SITE, "template": "terminal", "flavor": "tiny"},
    )
    check("Starting" in flash(r), "a session launches with it", flash(r)[:200])
    oid = psql(
        "SELECT id FROM engine.work_orders WHERE type = 'session.v1' ORDER BY created_at DESC LIMIT 1"
    ).strip()
    deadline = time.time() + 300
    while time.time() < deadline and order_state(oid)[0] in ("queued", "delivered"):
        time.sleep(3)
    cpu = kubectl(
        "get",
        "pods",
        "-A",
        "-l",
        f"public-pool.io/work-order={oid}",
        "-o",
        "jsonpath={.items[0].spec.containers[0].resources.limits.cpu}",
        check_=False,
    )
    check(
        order_state(oid)[0] == "running" and cpu == "500m",
        "it runs with exactly that size (500m CPU)",
        f"{order_state(oid)} {cpu}",
    )
    op.req(
        "POST",
        f"{HUB}/app/sessions/{oid}/stop",
        {"csrf": csrf(op.req("GET", f"{HUB}/app/sites/{SITE}")[2])},
    )
    # Gone before E18 counts what is running.
    deadline = time.time() + 120
    while time.time() < deadline and order_state(oid)[0] != "stopped":
        time.sleep(1)
    check(order_state(oid)[0] == "stopped", "it stops")
    psql(f"DELETE FROM engine.site_sizes WHERE site_name = '{SITE}'")


def limits_e2e():
    """E18: a site admin limits each person to one session; a second launch is refused."""
    psql("DELETE FROM engine.limits")
    psql(
        "UPDATE engine.work_orders SET state = 'stopped' WHERE type = 'session.v1' AND state IN ('queued', 'delivered')"
    )
    op = Browser()
    st, url, _ = op.login("operator@example.org")
    if not check(st == 200, "operator signs in", f"{st} {url}"):
        return
    page = op.req("GET", f"{HUB}/sites/{SITE}?tab=limits")[2]
    check(
        "Limits at" in page and "In use now" in op.req("GET", f"{HUB}/sites/{SITE}")[2],
        "the site page shows limits and what's in use",
    )
    r = op.req(
        "POST",
        f"{HUB}/sites/{SITE}/limits",
        {
            "csrf": csrf(page),
            "scope": "site",
            "sessions": "1",
            "return": f"/sites/{SITE}",
        },
    )
    check(
        "Limits saved" in flash(r),
        "the site admin limits each person to one session",
        flash(r)[:200],
    )
    running = psql(
        "SELECT count(*) FROM engine.work_orders WHERE type = 'session.v1' AND state = 'running'"
        " AND owner_sub IN (SELECT sub FROM engine.operators)"
    ).strip()

    def go():
        launch = op.req("GET", f"{HUB}/app/sites/{SITE}")[2]
        return op.req(
            "POST",
            HUB + "/app/sessions",
            {
                "csrf": csrf(launch),
                "site": SITE,
                "template": "terminal",
                "flavor": "small",
            },
        )

    if running == "0":
        r = go()
        check("Starting" in flash(r), "the first session launches", flash(r)[:200])
    r = go()
    check(
        "your limit at" in flash(r) and "1 session" in flash(r),
        "the next one is refused, naming the limit",
        flash(r)[:240],
    )
    check(
        "1 of 1 session" in op.req("GET", f"{HUB}/app/sites/{SITE}")[2],
        "the site's launch page shows the person's use against their limit",
    )
    check(
        'aria-label="Sessions: ' in op.req("GET", HUB + "/app/")[2],
        "the launch page shows each site's gauges",
    )
    check(
        f'<a class="tile" href="/sites/{SITE}">' in op.req("GET", HUB + "/")[2],
        "the Pool tab shows each site as a tile",
    )
    check(
        "ready node" in op.req("GET", f"{HUB}/sites/{SITE}")[2],
        "the site page shows what the site's nodes hold",
    )
    for oid in psql(
        "SELECT id FROM engine.work_orders WHERE type = 'session.v1' AND state IN ('queued', 'delivered', 'running')"
    ).split():
        op.req(
            "POST",
            f"{HUB}/app/sessions/{oid}/stop",
            {"csrf": csrf(op.req("GET", f"{HUB}/app/sites/{SITE}")[2])},
        )
    psql("DELETE FROM engine.limits")


def maintenance_e2e():
    """E19: a cordon window closes the site to new sessions and shows everywhere; ending it reopens."""
    psql(
        "UPDATE engine.maintenance_windows SET ended_at = now() WHERE ended_at IS NULL"
    )
    op = Browser()
    st, url, _ = op.login("operator@example.org")
    if not check(st == 200, "operator signs in", f"{st} {url}"):
        return
    page = op.req("GET", f"{HUB}/sites/{SITE}?tab=maintenance")[2]
    r = op.req(
        "POST",
        f"{HUB}/sites/{SITE}/maintenance",
        {
            "csrf": csrf(page),
            "message": "e2e cluster work",
            "action": "cordon",
            "starts_in": "0",
            "return": f"/sites/{SITE}?tab=maintenance",
        },
    )
    check(
        "Cordoned now" in flash(r), "the operator cordons the site now", flash(r)[:200]
    )
    launch = op.req("GET", f"{HUB}/app/")[2]
    check(
        "e2e cluster work" in launch and "Closed for maintenance" in launch,
        "the launch page shows the notice and the site closed",
    )
    check(
        "e2e cluster work" in op.req("GET", f"{HUB}/my")[2],
        "the console shows the notice on every page",
    )
    site = op.req("GET", f"{HUB}/app/sites/{SITE}")[2]
    check(
        "closed for maintenance" in site, "the site's launch page says why it's closed"
    )
    r = op.req(
        "POST",
        HUB + "/app/sessions",
        {"csrf": csrf(site), "site": SITE, "template": "terminal", "flavor": "small"},
    )
    check("maintenance" in flash(r), "a launch there is refused", flash(r)[:200])
    wid = psql(
        f"SELECT id FROM engine.maintenance_windows WHERE site_name = '{SITE}' AND ended_at IS NULL"
    ).strip()
    page = op.req("GET", f"{HUB}/sites/{SITE}?tab=maintenance")[2]
    r = op.req(
        "POST",
        f"{HUB}/maintenance/{wid}/end",
        {"csrf": csrf(page), "return": f"/sites/{SITE}?tab=maintenance"},
    )
    check("Ended" in flash(r), "ending the window", flash(r)[:200])
    check(
        "Closed for maintenance" not in op.req("GET", f"{HUB}/app/")[2],
        "the site takes sessions again",
    )
    page = op.req("GET", f"{HUB}/?tab=maintenance")[2]
    r = op.req(
        "POST",
        f"{HUB}/maintenance",
        {
            "csrf": csrf(page),
            "message": "e2e hub upgrade",
            "starts_in": "30",
            "duration": "10",
            "return": "/?tab=maintenance",
        },
    )
    check("Scheduled" in flash(r), "a pool-wide notice for later", flash(r)[:200])
    check(
        "e2e hub upgrade" in op.req("GET", f"{HUB}/app/")[2],
        "it shows before it starts",
    )
    psql(
        "UPDATE engine.maintenance_windows SET ended_at = now() WHERE ended_at IS NULL"
    )


def people_e2e():
    """E15: an operator gives a researcher access from the console; roles take effect at once."""
    wait_hub()
    op = Browser()
    st, url, body = op.login("operator@example.org")
    if not check(st == 200, "operator signs in", f"{st} {url}"):
        return
    psql(
        "DELETE FROM engine.people WHERE email IN ('researcher@example.org', 'other@example.org') AND sub NOT IN (SELECT sub FROM engine.operators)"
    )

    st, _, body = Browser().login("researcher@example.org")
    check(
        st == 403 and "Not invited" in body,
        "the researcher is refused before anyone gives access",
        str(st),
    )

    page = op.req("GET", f"{HUB}/sites/{SITE}?tab=access")[2]
    if not check(
        "Give someone access" in page,
        "the operator opens the site's access page",
        page[-300:],
    ):
        return
    r = op.req(
        "POST",
        f"{HUB}/sites/{SITE}/access",
        {
            "csrf": csrf(page),
            "who": "researcher@example.org",
            "role": "user",
            # The site's admin approves one app at one size (ADR-0037).
            "approve": "terminal/small",
            "return": f"/sites/{SITE}",
        },
    )
    check(
        "applies when they first sign in" in flash(r),
        "access waits for the researcher's first sign-in",
        flash(r)[:200],
    )
    check(
        "researcher@example.org" in op.req("GET", f"{HUB}/sites/{SITE}?tab=access")[2],
        "it's listed as waiting",
    )

    res = Browser()
    st, _, _ = res.login("researcher@example.org")
    body = res.req("GET", HUB + "/my")[2]
    check(
        st == 200 and SITE in body and "Sites you can use" in body,
        "the researcher signs in and sees the site",
        str(st),
    )
    page = res.req("GET", f"{HUB}/app/sites/{SITE}")[2]
    if not check(
        'href="/app/apps/' in page and SITE in page,
        "the researcher may launch there",
        page[-300:],
    ):
        return
    check(
        re.findall(r'href="/app/apps/([\w-]+)', page) == ["terminal"],
        "and only what was approved",
    )
    r = res.req(
        "POST",
        HUB + "/app/sessions",
        {
            "csrf": csrf(page),
            "site": SITE,
            "template": "code-server",
            "flavor": "small",
        },
    )
    check("Starting" not in flash(r), "another app is refused", flash(r)[:200])
    r = res.req(
        "POST",
        HUB + "/app/sessions",
        {"csrf": csrf(page), "site": SITE, "template": "terminal", "flavor": "small"},
    )
    check(
        "Starting" in flash(r), "the researcher launches a web terminal", flash(r)[:200]
    )
    r = res.req(
        "POST",
        HUB + "/app/favorites",
        {"csrf": csrf(page), "site": SITE, "template": "terminal", "on": "1"},
    )
    check(
        "Added to quick launch" in flash(r)
        and "Quick launch" in res.req("GET", HUB + "/app/")[2],
        "the researcher stars it, and it's in Quick launch",
        flash(r)[:200],
    )
    oid = psql(
        "SELECT w.id FROM engine.work_orders w JOIN engine.people p ON p.sub = w.owner_sub"
        " WHERE p.email = 'researcher@example.org' AND w.type = 'session.v1' ORDER BY w.created_at DESC LIMIT 1"
    ).strip()
    deadline = time.time() + 300
    while time.time() < deadline and order_state(oid)[0] in ("queued", "delivered"):
        time.sleep(3)
    check(
        order_state(oid)[0] == "running",
        "the researcher's session runs",
        "|".join(order_state(oid)),
    )
    uid = kubectl(
        "get",
        "pods",
        "-A",
        "-l",
        f"public-pool.io/work-order={oid}",
        "-o",
        "jsonpath={.items[0].spec.securityContext.runAsUser}",
        check_=False,
    )
    check(uid == "20002", "as the researcher's own mapped account (uid 20002)", uid)

    sub = psql(
        "SELECT sub FROM engine.people WHERE email = 'researcher@example.org'"
    ).strip()
    people = op.req("GET", HUB + "/?tab=people")[2]
    check(
        "researcher@example.org" in people and "Manage access" in people,
        "the People tab lists the researcher",
    )
    people = op.req("GET", HUB + "/people/access?sub=" + urllib.parse.quote(sub))[2]
    check(
        f'aria-label="Access at {SITE}"' in people and "Suspend" in people,
        "Manage access shows their site roles and hub actions",
    )
    r = op.req(
        "POST",
        HUB + "/people/suspend",
        {"csrf": csrf(people), "sub": sub, "return": "/?tab=people"},
    )
    check(
        "Suspended" in flash(r), "the operator suspends the researcher", flash(r)[:200]
    )
    check(
        psql(f"SELECT count(*) FROM engine.web_sessions WHERE sub = '{sub}'").strip()
        == "0",
        "the researcher's console session ended",
    )
    deadline = time.time() + 120
    while time.time() < deadline and order_state(oid)[0] != "stopped":
        time.sleep(3)
    check(
        order_state(oid)[0] == "stopped",
        "their running session is stopped",
        "|".join(order_state(oid)),
    )
    st, _, body = Browser().login("researcher@example.org")
    check(
        st == 403 and "suspended" in body, "a suspended person can't sign in", str(st)
    )

    people = op.req("GET", HUB + "/?tab=people")[2]
    r = op.req(
        "POST",
        HUB + "/people/restore",
        {"csrf": csrf(people), "sub": sub, "return": "/?tab=people"},
    )
    check("Restored" in flash(r), "the operator restores them", flash(r)[:200])
    st, _, body = Browser().login("researcher@example.org")
    check(
        st == 200 and SITE in body, "restored, with their site access intact", str(st)
    )

    people = op.req("GET", HUB + "/?tab=people")[2]
    r = op.req(
        "POST",
        HUB + "/people",
        {"csrf": csrf(people), "who": "other@example.org", "return": "/?tab=people"},
    )
    check(
        "first sign in" in flash(r),
        "the operator adds another person as a member",
        flash(r)[:200],
    )
    other = Browser()
    st, _, body = other.login("other@example.org")
    check(
        st == 200 and "access to any site yet" in body,
        "the member signs in, with no site yet",
        str(st),
    )
    r = other.req(
        "POST",
        HUB + "/my/access-requests",
        {"csrf": csrf(body), "want": f"{SITE}/terminal/small", "note": "e2e"},
    )
    check(
        "Asked for" in flash(r),
        "the member asks the site for the terminal, small",
        flash(r)[:200],
    )
    page = op.req("GET", f"{HUB}/sites/{SITE}?tab=access")[2]
    rid = re.search(r"/access-requests/([0-9a-f-]+)/approve", page)
    if check(rid is not None, "the site admin sees the request"):
        r = op.req(
            "POST",
            f"{HUB}/access-requests/{rid.group(1)}/approve",
            {"csrf": csrf(page), "return": f"/sites/{SITE}"},
        )
        check("may launch terminal" in flash(r), "and approves it", flash(r)[:200])
        page = other.req("GET", f"{HUB}/app/sites/{SITE}")[2]
        check('href="/app/apps/' in page, "the member may launch now")


def main():
    kubectl(
        "-n",
        NS,
        "rollout",
        "status",
        f"deploy/{REL}-public-pool-hub",
        "--timeout=180s",
    )
    print(
        "engine.site.localJoin=false for E1-E11 (this cluster joins like any other site)"
    )
    helm_local_join(False)
    if "--keep" not in sys.argv:
        print("resetting enrollment state (use --keep to skip)")
        reset()
    if not wait_hub():
        bad("hub not answering at " + HUB)
        sys.exit(1)

    section("E1 anonymous")
    status, url, _, hdrs = Browser(follow=False).req("GET", HUB + "/")
    check(
        status == 302 and hdrs.get("Location", "").startswith("/auth/login"),
        "console redirects to sign-in",
        f"{status} {hdrs.get('Location')}",
    )

    section("E2 uninvited people are turned away (engine.hub.signIn: invited)")
    status, url, body = Browser().login("researcher@example.org")
    check(
        status == 403
        and "Not invited to this hub" in body
        and "researcher@example.org" in body,
        "the future site admin is refused before being invited, and shown what to send the operator",
        f"{status} {url}",
    )

    section("E3 operator")
    op = Browser()
    status, url, body = op.login("operator@example.org")
    if not check(
        status == 200 and "Pool operator console" in body,
        "operator signs in",
        f"{status} {url} {body[:200]}",
    ):
        print(
            "  (if the subject differs, set engine.hub.bootstrapOperators; see the hub log for console.login)"
        )
        return
    token = csrf(body)
    check(
        "No active requests" in op.req("GET", HUB + "/?tab=requests")[2],
        "no join requests yet",
    )

    section("E4 invitation")
    r = op.req(
        "POST",
        HUB + "/invitations",
        {
            "csrf": token,
            "site": SITE,
            "owner": "researcher@example.org",
            "ttl": "24h",
            "note": "e2e",
        },
    )
    check(
        r[0] == 200 and "Invited researcher@example.org" in flash(r),
        "operator invites the site admin by email",
        str(r[0]),
    )
    check(
        "Let them know" in r[2] and f"{HUB}/my" in r[2],
        "the operator gets a message to send (the hub sends no email)",
    )
    check(
        "Emailed to researcher@example.org" in flash(r),
        "the hub emails the invitation",
        flash(r)[:200],
    )
    got = wait_mail("researcher@example.org")
    if check(got is not None, "the email arrives (Mailpit)"):
        subject, text = got
        check(
            f'as site "{SITE}"' in subject and "Public Pool (k3s-local)" in subject,
            "subject names the pool and the site",
            subject,
        )
        check(
            f"{HUB}/my" in text
            and f"{HUB}/join" in text
            and "researcher@example.org" in text,
            "it says where to sign in and where to enter the code",
        )
    admin = Browser()
    status, url, my = admin.login("researcher@example.org")
    check(
        status == 200 and url.endswith("/my") and "Operator console" not in my,
        "the invitation lets them sign in, to My sites",
        f"{status} {url}",
    )
    check(
        f"name: {SITE}" in my
        and f"hubURL: {AGENTS}" in my
        and "recoveryKeyFingerprint:" in my,
        "invitation and install values under the site admin's My sites",
    )
    status = admin.req("GET", HUB + "/requests/00000000-0000-0000-0000-000000000000")[0]
    check(status == 403, "operator pages refused", str(status))
    # Someone invited for a different site: may sign in, sees nothing of this one.
    op.req(
        "POST",
        HUB + "/invitations",
        {"csrf": token, "site": "k3s-other", "owner": "other@example.org", "ttl": "1h"},
    )
    other = Browser()
    other.login("other@example.org")
    check(
        f"name: {SITE}" not in other.req("GET", HUB + "/my")[2], "nobody else sees it"
    )

    section("E5 agent asks for a code")
    m = wait_log(r'msg="to join the pool.*?code=([A-Z]{4}-[A-Z]{4})', 240)
    if not check(
        m is not None, "agent ran preflight and printed a code", agent_log()[-600:]
    ):
        return
    code = m.group(1)
    check("/join" in agent_log(), "the log says where to enter it")
    check(
        "No active requests" in op.req("GET", HUB + "/?tab=requests")[2],
        "operator sees nothing until someone confirms",
    )

    section("E6 someone else enters the code")
    _, _, page, _ = other.req(
        "POST",
        HUB + "/join",
        {"csrf": csrf(other.req("GET", HUB + "/join")[2]), "code": code},
    )
    check(
        SITE in page
        and "don't have an unused invitation" in page
        and "Yes, this is my cluster" not in page,
        "sees the cluster but can't confirm it",
    )

    section("E7 site admin confirms")
    atoken = csrf(admin.req("GET", HUB + "/join")[2])
    _, _, page, _ = admin.req(
        "POST", HUB + "/join", {"csrf": atoken, "code": code.lower()}
    )
    uid = kubectl("get", "namespace", "kube-system", "-o", "jsonpath={.metadata.uid}")
    check(uid and uid in page, "confirm page shows this cluster's kube-system UID")
    inv = re.search(r'name="invitation" value="([^"]+)"', page)
    if not check(
        inv is not None and "Yes, this is my cluster" in page,
        "offered to confirm with their invitation",
    ):
        return
    r = admin.req(
        "POST",
        HUB + "/join/confirm",
        {"csrf": atoken, "code": code, "invitation": inv.group(1), "return": "/join"},
    )
    check("Confirmed." in flash(r), "confirmed", f"{r[0]} {r[1]}")
    m = wait_log(r'msg="the site admin confirmed this cluster', 60)
    check(m is not None, "agent sees the confirmation")
    dash = op.req("GET", HUB + "/?tab=requests")[2]
    rid = re.search(r'href="/requests/([0-9a-f-]+)"', dash)
    if not check(rid is not None, "join request appears in the console"):
        return
    page = op.req("GET", HUB + "/requests/" + rid.group(1))[2]
    check(
        "<strong>researcher@example.org</strong> signed in and confirmed" in page,
        "request page says who confirmed it",
    )
    check(
        'class="phase Ready"' in page,
        "preflight summary from the site is shown (Ready)",
    )

    section("E8 approve")
    r = op.req(
        "POST",
        f"{HUB}/requests/{rid.group(1)}/approve",
        {"csrf": token, "note": "e2e", "return": "/"},
    )
    check(
        f"Approved {SITE}" in flash(r),
        "approved, no fingerprint needed",
        f"{r[0]} {r[1]}",
    )
    m = wait_log(
        r'msg="approved: this site is now part of the pool".*?siteID=(\S+)', 60
    )
    check(m is not None, "agent sees the approval")
    state = kubectl("-n", NS, "get", "secret", CRED, "-o", "jsonpath={.data.state}")
    import base64

    check(
        base64.b64decode(state).decode() == "approved",
        "credential Secret records the approval",
    )
    check(
        f"<strong>{SITE}</strong>" in admin.req("GET", HUB + "/my")[2],
        "site admin sees the site under My sites",
    )
    check(
        "researcher@example.org" in op.req("GET", HUB + "/")[2],
        "operator sees the site admin as its contact",
    )

    section("E9 restart")
    kubectl("-n", NS, "rollout", "restart", AGENT)
    kubectl("-n", NS, "rollout", "status", AGENT, "--timeout=120s")
    m = wait_log(r'msg="joined the pool"', 60)
    log = agent_log()
    check(
        m is not None and "to join the pool" not in log,
        "rejoins from its credential without a new code",
    )
    n = psql("SELECT count(*) FROM engine.enrollments").strip()
    check(n == "1", "still exactly one join request at the hub", n)

    section("E10 hosting request")
    atoken = csrf(admin.req("GET", HUB + "/my")[2])
    r = admin.req(
        "POST",
        HUB + "/my/hosting-requests",
        {
            "csrf": atoken,
            "site": "k3s-extra",
            "organization": "e2e",
            "note": "spare GPUs",
        },
    )
    check(
        "Request to host k3s-extra sent" in flash(r),
        "site admin asks to host another site",
        str(r[0]),
    )
    dash = op.req("GET", HUB + "/?tab=requests")[2]
    hid = re.search(r'action="/hosting-requests/([0-9a-f-]+)/decline"', dash)
    if check(hid is not None and "spare GPUs" in dash, "operator sees it"):
        r = op.req(
            "POST",
            f"{HUB}/hosting-requests/{hid.group(1)}/decline",
            {"csrf": token, "return": "/"},
        )
        check("declined" in flash(r), "operator declines")
        check(
            "declined" in admin.req("GET", HUB + "/my?tab=requests")[2],
            "site admin sees the decision",
        )

    section("E11 public surface")
    anon = Browser(follow=False)
    for url, want, what in [
        (AGENTS + "/healthz", 404, "internal listener not reachable on the agent host"),
        (HUB + "/healthz", 404, "internal listener not reachable on the public host"),
        (
            HUB + "/engine/v1/device-enrollments",
            405,
            "agent API not served on the public host",
        ),
    ]:
        status = anon.req("GET", url)[0]
        check(status in (want, 404), what, str(status))
    status = anon.req("POST", AGENTS + "/engine/v1/enrollments", {})[0]
    check(status in (404, 405), "the old activation-key endpoint is gone", str(status))
    status, _, body, _ = anon.req("POST", AGENTS + "/engine/v1/device-enrollments", {})
    check(
        status == 401 and "InvalidProof" in body,
        "agent API refuses a request without a proof",
        str(status),
    )

    section("E12 the hub's own cluster (localJoin)")
    helm_local_join(True)
    reset()
    wait_hub()
    m = wait_log(r'msg="asked to join as this hub.s own cluster', 300)
    if check(
        m is not None,
        "agent asks as the hub's own cluster, with no invitation or code",
        agent_log()[-600:],
    ):
        check("code=" not in agent_log(), "no code printed")
        op = Browser()
        _, _, body = op.login("operator@example.org")
        token = csrf(body)
        dash = op.req("GET", HUB + "/?tab=requests")[2]
        rid = re.search(r'href="/requests/([0-9a-f-]+)"', dash)
        if check(
            rid is not None and re.search(r"this hub(&#39;|')s own cluster", dash),
            "operator sees it, marked as this hub's own cluster",
        ):
            page = op.req("GET", HUB + "/requests/" + rid.group(1))[2]
            check(
                re.search(r"This is the hub(&#39;|')s own cluster", page),
                "request page explains it",
            )
            r = op.req(
                "POST",
                f"{HUB}/requests/{rid.group(1)}/approve",
                {"csrf": token, "return": "/"},
            )
            check(f"Approved {SITE}" in flash(r), "one approval", f"{r[0]} {r[1]}")
            check(
                wait_log(r'msg="approved: this site is now part of the pool"', 60)
                is not None,
                "agent sees the approval",
            )
            check(
                "operator@example.org" in op.req("GET", HUB + "/")[2],
                "the approving operator is the site's contact",
            )
            n = psql("SELECT count(*) FROM engine.invitations").strip()
            check(n == "0", "no invitation was involved", n)

    section("E13 a stale sign-in is renewed, then back to the form")
    helm_local_join(True, "engine.hub.freshLogin=1m")
    time.sleep(10)  # let the ingress stop routing to the old pod
    wait_hub()
    op = Browser()
    _, _, body = op.login("operator@example.org")
    token = csrf(body)
    print("  (waiting 70s for the sign-in to go stale)")
    time.sleep(70)
    st, url, body, _ = op.req(
        "POST",
        HUB + "/invitations",
        {
            "csrf": token,
            "site": "stale-x",
            "owner": "someone@example.org",
            "return": "/",
        },
    )
    prompts = 0
    while 'name="password"' in body and prompts < 4:
        m = re.search(
            r'<form[^>]*method="post"[^>]*action="([^"]+)"', body
        ) or re.search(r'action="([^"]+)"', body)
        st, url, body, _ = op.req(
            "POST",
            urllib.parse.urljoin(url, html.unescape(m.group(1))),
            {"login": "operator@example.org", "password": PASSWORD},
        )
        prompts += 1
    check(prompts <= 1, "at most one sign-in prompt (no loop)", str(prompts))
    check(
        urllib.parse.urlparse(url).path == "/" and "Nothing was changed yet" in body,
        "back on the form, told nothing was submitted",
        url[:120],
    )
    check(
        "stale-x"
        not in psql("SELECT string_agg(site_name, ',') FROM engine.invitations"),
        "the stale submission did not go through",
    )
    st, url, body, _ = op.req(
        "POST",
        HUB + "/invitations",
        {
            "csrf": csrf(body),
            "site": "stale-x",
            "owner": "someone@example.org",
            "return": "/",
        },
    )
    check(
        "Invited someone@example.org" in urllib.parse.unquote_plus(url) + body,
        "submitting again works",
        f"{st} {url[:120]}",
    )
    helm_local_join(True)

    section("E14 launch sessions from the site's templates (ADR-0016)")
    sessions_e2e()

    section("E15 people and roles (ADR-0017)")
    people_e2e()

    section("E16 sites own their templates; operators ban (ADR-0034)")
    templates_e2e()

    section("E17 sizes set in the console (ADR-0021)")
    sizes_e2e()

    section("E18 limits (ADR-0022)")
    limits_e2e()

    section("E19 maintenance windows (ADR-0024)")
    maintenance_e2e()

    print()
    if failures:
        print(f"{failures} FAILED")
        sys.exit(1)
    print("hub e2e: all passed")


if __name__ == "__main__":
    main()
    # main() returns early when a step can't continue; a failure still fails the run.
    if failures:
        print(f"{failures} FAILED")
        sys.exit(1)
