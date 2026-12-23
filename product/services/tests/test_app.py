# Copyright Public Pool contributors
# SPDX-License-Identifier: Apache-2.0
"""public-pool-services against a fake engine internal API."""

import json
from datetime import UTC, datetime

import httpx
import pytest
from fastapi.testclient import TestClient
from public_pool.app import SESSION_COOKIE, create_app
from public_pool.hub import HubClient
from public_pool.settings import Settings

PUBLIC = "https://pool.test"
USERS = {
    "op-cookie": {
        "sub": "op",
        "email": "op@example.org",
        "name": "",
        "csrf": "op-csrf",
        "operator": True,
        "contactSites": [],
        "launchSites": [],
    },
    "jane-cookie": {
        "sub": "jane",
        "email": "jane@uni.example",
        "name": "",
        "csrf": "jane-csrf",
        "operator": False,
        "contactSites": ["site-a"],
        "launchSites": ["site-a"],
    },
    "max-cookie": {
        "sub": "max",
        "email": "max@uni.example",
        "name": "",
        "csrf": "max-csrf",
        "operator": False,
        "contactSites": [],
        "launchSites": ["site-a"],
    },
    "nobody-cookie": {
        "sub": "nobody",
        "email": "n@x.example",
        "name": "",
        "csrf": "n-csrf",
        "operator": False,
        "contactSites": [],
        "launchSites": [],
    },
}


class FakeHub:
    def __init__(self):
        self.orders: dict[str, dict] = {}
        self.order_lookups: list[str] = []
        self.favorites: dict[str, list[dict]] = {}
        # Sign-ins whose ID token is too old to launch with.
        self.expired: set[str] = set()
        self.offers = [
            {
                "site": "site-a",
                "state": "active",
                "health": "Ready",
                "connected": True,
                "offer": {
                    "phase": "Ready",
                    "interfaces": [
                        {"name": "jupyterlab", "title": "JupyterLab"},
                        {"name": "terminal", "title": "Web terminal"},
                    ],
                    "flavors": [{"name": "small", "cpu": "2", "memory": "4Gi"}],
                    "capacity": {
                        "nodes": 2,
                        "cpu": "16",
                        "memory": "64Gi",
                        "gpus": {"nvidia.com/gpu": 2},
                    },
                },
                # Everyone's live sessions here, and the site's total limits.
                "inUse": {
                    "sessions": 3,
                    "cpu": "6",
                    "memory": "12Gi",
                    "gpus": 2,
                    "limits": {"maxSessions": 4},
                },
                # What the hub says is launchable here (ADR-0034).
                "templates": [
                    {
                        "name": "jupyterlab",
                        "kind": "jupyterlab",
                        "title": "JupyterLab",
                        "sizes": ["small"],
                        "icon": "/static/icons/jupyter.svg",
                    },
                    {
                        "name": "terminal",
                        "kind": "terminal",
                        "title": "Web terminal",
                        "sizes": ["small"],
                    },
                ],
            },
            {
                "site": "site-b",
                "state": "active",
                "health": "Unreachable",
                "connected": False,
                "offer": {"interfaces": []},
                "templates": [],
            },
        ]

    def caller(self, req: httpx.Request) -> str | None:
        """Reads are for the person signed in with X-PP-Session (ADR-0027)."""
        assert "owner" not in req.url.params, "reads never name an owner"
        u = USERS.get(req.headers.get("x-pp-session", ""))
        return u["sub"] if u else None

    def handler(self, req: httpx.Request) -> httpx.Response:
        assert req.headers["authorization"] == "Bearer sa-token"
        path = req.url.path
        if (
            req.method == "GET"
            and (
                path in ("/internal/v1/usage", "/internal/v1/favorites")
                or path.startswith("/internal/v1/work-orders")
            )
            and self.caller(req) is None
        ):
            return httpx.Response(401, json={"title": "not signed in"})
        if path == "/internal/v1/web-sessions:resolve":
            u = USERS.get(json.loads(req.content)["cookie"])
            return (
                httpx.Response(200, json=u)
                if u
                else httpx.Response(404, json={"title": "No such session"})
            )
        if path == "/internal/v1/usage":
            return httpx.Response(
                200,
                json={
                    "pool": {
                        "sessions": 0,
                        "cpu": "0",
                        "memory": "0",
                        "gpus": 0,
                        "limits": {},
                    },
                    "sites": {
                        "site-a": {
                            "sessions": 1,
                            "cpu": "2",
                            "memory": "4Gi",
                            "gpus": 0,
                            "limits": {"maxSessions": 2, "maxGPUs": 0},
                        }
                    },
                },
            )
        if path == "/internal/v1/favorites" and req.method == "GET":
            return httpx.Response(200, json=self.favorites.get(self.caller(req), []))
        if path == "/internal/v1/favorites":
            b = json.loads(req.content)
            u = USERS.get(b.pop("cookie", ""))
            if u is None:
                return httpx.Response(401, json={"title": "not signed in"})
            assert "owner" not in b, "favorites are the signed-in person's"
            mine = self.favorites.setdefault(u["sub"], [])
            f = {k: b[k] for k in ("site", "template", "flavor")}
            if b["on"] and f not in mine:
                mine.append(f)
            if not b["on"] and f in mine:
                mine.remove(f)
            return httpx.Response(204)
        if path == "/internal/v1/offers":
            return httpx.Response(200, json=self.offers)
        if path == "/internal/v1/work-orders" and req.method == "POST":
            b = json.loads(req.content)
            # The hub makes the order for the signed-in person (ADR-0023).
            u = USERS.get(b.pop("cookie", ""))
            if u is None:
                return httpx.Response(401, json={"title": "not signed in"})
            if b["type"] == "session.v1" and u["csrf"] in self.expired:
                return httpx.Response(401, json={"title": "LoginExpired"})
            assert "owner" not in b, "the services never name the owner"
            b["owner"] = u["sub"]
            oid = f"00000000-0000-4000-8000-{len(self.orders) + 1:012d}"
            o = {
                **b,
                "id": oid,
                "state": "queued",
                "status": {},
                "createdAt": "2026-11-18T12:00:00Z",
            }
            if b["type"] == "session.v1":
                o["routeId"] = f"route{len(self.orders) + 1:011d}"
                o["url"] = f"https://pool-sessions.test/s/{o['routeId']}/"
                # The hub resolves the template into the payload.
                o["payload"] = {
                    "template": {"name": b["template"]},
                    "flavor": b["flavor"],
                }
            self.orders[oid] = o
            return httpx.Response(201, json=o)
        if path == "/internal/v1/work-orders":
            owner = self.caller(req)
            return httpx.Response(
                200,
                json=[
                    o
                    for o in self.orders.values()
                    if o["owner"] == owner and o["type"] == "session.v1"
                ],
            )
        if path.startswith("/internal/v1/work-orders/"):
            self.order_lookups.append(path)
            o = self.orders.get(path.rsplit("/", 1)[1])
            return (
                httpx.Response(200, json=o)
                if o and o["owner"] == self.caller(req)
                else httpx.Response(404, json={"title": "no such work order"})
            )
        return httpx.Response(404, json={"title": "?"})


@pytest.fixture
def env(tmp_path):
    token = tmp_path / "token"
    token.write_text("sa-token\n")
    fake = FakeHub()
    hub = HubClient(
        "http://pp-hub-internal.public-pool.svc",
        str(token),
        transport=httpx.MockTransport(fake.handler),
    )
    app = create_app(
        Settings(
            hub_internal_url="http://pp-hub-internal.public-pool.svc",
            token_file=str(token),
            public_url=PUBLIC,
        ),
        hub,
    )
    return fake, TestClient(app, base_url=PUBLIC)


def as_user(client: TestClient, cookie: str) -> TestClient:
    client.cookies.set(SESSION_COOKIE, cookie)
    return client


def test_sign_in_required(env):
    _, c = env
    r = c.get("/app/", follow_redirects=False)
    assert r.status_code == 302 and r.headers["location"].startswith(
        "/auth/login?return="
    )
    assert c.get("/api/v1/sessions").status_code == 401


def test_who_may_launch(env):
    _, c = env
    page = as_user(c, "nobody-cookie").get("/app/").text
    assert "access to any site yet" in page and "site-a" not in page
    assert c.get("/app/sites/site-a").status_code == 404

    # The launch page shows each site as a tile, with how busy it is.
    page = as_user(c, "jane-cookie").get("/app/").text
    assert 'href="/app/sites/site-a"' in page and "site-b" not in page
    assert 'aria-label="CPU: 6 of 16 (38%)"' in page
    assert 'aria-label="Memory: 12 GiB of 64 GiB (19%)"' in page
    assert 'aria-label="GPUs: 2 of 2 (100%)"' in page and "gauge gauge-bad" in page
    assert 'aria-label="Sessions: 3 of 4 (75%)"' in page
    assert "2 apps · you have 1 session here" in page and 'name="template"' not in page
    # Template icons from the hub (same host only); else a glyph by kind.
    assert '<img src="/static/icons/jupyter.svg" alt="">' in page
    assert "icon-term" in page
    # The apps she may launch, as tiles; no Quick launch until she stars one.
    assert 'href="/app/apps/jupyterlab"' in page and "Quick launch" not in page
    assert "My sites" in page  # she's a site admin
    # A member's nav is just Launch.
    assert "My sites" not in as_user(c, "max-cookie").get("/app/").text
    as_user(c, "jane-cookie")
    # The site's page: its apps (with stars), the cluster, her use and limits.
    page = c.get("/app/sites/site-a").text
    assert 'href="/app/apps/jupyterlab?site=site-a"' in page and "gauges large" in page
    assert 'action="/app/favorites"' in page
    assert "2 ready nodes: 16 CPU, 64 GiB memory, 2 × <code>nvidia.com/gpu</code>" in (
        page
    )
    assert "1 of 2 sessions" in page and "no GPUs allowed" in page
    assert "Manage site-a" in page  # she's one of its admins
    # The app's page: each site offering it, with its sizes to pick.
    page = c.get("/app/apps/jupyterlab").text
    assert 'name="choice" value="site-a/small" required checked' in page
    assert c.get("/app/apps/desktop").status_code == 404
    assert c.get("/app/sites/site-b").status_code == 404

    # Operators see every site; launchSites leaves out where a site admin removed them (ADR-0017).
    page = as_user(c, "op-cookie").get("/app/").text
    assert 'href="/app/sites/site-a"' in page and 'href="/app/sites/site-b"' in page
    assert "You can't launch here" in page
    page = c.get("/app/sites/site-a").text
    assert "removed you from this site" in page and "/app/apps/" not in page
    # A site that reports no nodes and has no limits: nothing to measure.
    page = c.get("/app/sites/site-b").text
    assert 'aria-label="CPU: 0, nothing to measure against"' in page
    assert "not reported by this site" in page


def test_launch_open_stop(env):
    fake, c = env
    as_user(c, "jane-cookie")
    r = c.post(
        "/app/sessions",
        data={
            "site": "site-a",
            "template": "jupyterlab",
            "flavor": "small",
            "csrf": "jane-csrf",
        },
        headers={"origin": PUBLIC},
        follow_redirects=False,
    )
    assert r.status_code == 303 and "flash=" in r.headers["location"]
    (order,) = fake.orders.values()
    assert (
        order["type"] == "session.v1"
        and order["owner"] == "jane"
        and order["template"] == "jupyterlab"
        and order["flavor"] == "small"
    )

    page = c.get("/app/").text
    assert "starting" in page and 'http-equiv="refresh"' in page

    # Not running yet: not opened.
    r = c.get(f"/app/sessions/{order['id']}/open", follow_redirects=False)
    assert r.status_code == 303 and "error=" in r.headers["location"]
    order["state"] = "running"
    # Opening goes to the session itself; the sessions host and the console
    # check it's the owner's login (ADR-0023). Nothing is minted here.
    r = c.get(f"/app/sessions/{order['id']}/open", follow_redirects=False)
    assert (
        r.status_code == 303
        and r.headers["location"] == f"https://pool-sessions.test/s/{order['routeId']}/"
    )

    # Someone else can't open or stop it.
    as_user(c, "op-cookie")
    assert (
        c.get(f"/app/sessions/{order['id']}/open", follow_redirects=False).status_code
        == 404
    )
    r = c.post(
        f"/app/sessions/{order['id']}/stop",
        data={"csrf": "op-csrf"},
        headers={"origin": PUBLIC},
        follow_redirects=False,
    )
    assert "error=" in r.headers["location"]

    as_user(c, "jane-cookie")
    r = c.post(
        f"/app/sessions/{order['id']}/stop",
        data={"csrf": "jane-csrf"},
        headers={"origin": PUBLIC},
        follow_redirects=False,
    )
    assert "flash=" in r.headers["location"]
    stop = next(o for o in fake.orders.values() if o["type"] == "session-stop.v1")
    assert stop["stops"] == order["id"] and stop["payload"] == {
        "routeId": order["routeId"]
    }


def test_refusals(env):
    fake, c = env
    as_user(c, "jane-cookie")
    form = {"site": "site-a", "template": "jupyterlab", "csrf": "jane-csrf"}
    # Wrong CSRF, or another origin.
    assert (
        c.post(
            "/app/sessions", data={**form, "csrf": "nope"}, headers={"origin": PUBLIC}
        ).status_code
        == 403
    )
    assert (
        c.post(
            "/app/sessions", data=form, headers={"origin": "https://evil.example"}
        ).status_code
        == 403
    )
    # A site she isn't a contact for, a template not offered, a disconnected site.
    for f in (
        {**form, "site": "site-b"},
        {**form, "template": "desktop"},
        {**form, "flavor": "huge"},
    ):
        r = c.post(
            "/app/sessions", data=f, headers={"origin": PUBLIC}, follow_redirects=False
        )
        assert r.headers["location"].startswith(f"/app/sites/{f['site']}?error="), f
    assert fake.orders == {}


def test_api(env):
    _, c = env
    as_user(c, "jane-cookie")
    assert (
        c.post(
            "/api/v1/sessions", json={"site": "site-a", "template": "terminal"}
        ).status_code
        == 403
    )
    r = c.post(
        "/api/v1/sessions",
        json={"site": "site-a", "template": "terminal"},
        headers={"x-csrf-token": "jane-csrf"},
    )
    assert r.status_code == 202
    (s,) = c.get("/api/v1/sessions").json()
    assert s["template"] == "terminal" and s["flavor"] == "small"
    assert c.get(f"/api/v1/sessions/{s['id']}").json()["site"] == "site-a"
    assert (
        c.delete(
            f"/api/v1/sessions/{s['id']}", headers={"x-csrf-token": "jane-csrf"}
        ).status_code
        == 202
    )
    as_user(c, "op-cookie")
    assert c.get(f"/api/v1/sessions/{s['id']}").status_code == 404


def test_security_headers(env):
    _, c = env
    r = as_user(c, "jane-cookie").get("/app/")
    assert (
        "default-src 'none'" in r.headers["content-security-policy"]
        # The console's stylesheet brings its fonts along.
        and "font-src 'self'" in r.headers["content-security-policy"]
        and r.headers["cache-control"] == "no-store"
    )


def test_metrics(env):
    from prometheus_client import REGISTRY, generate_latest

    def value(name, **labels):
        return REGISTRY.get_sample_value(name, labels) or 0

    _, c = env
    as_user(c, "jane-cookie")
    before = {
        "started": value("public_pool_services_launches_total", result="started"),
        "refused": value("public_pool_services_launches_total", result="refused"),
        "detail": value(
            "public_pool_services_http_requests_total",
            route="/api/v1/sessions/{order_id}",
            method="GET",
            code="404",
        ),
        "resolve": value(
            "public_pool_services_hub_requests_total", op="resolve", code="200"
        ),
    }
    for site in ("site-a", "site-b"):
        c.post(
            "/app/sessions",
            data={"site": site, "template": "jupyterlab", "csrf": "jane-csrf"},
            headers={"origin": PUBLIC},
            follow_redirects=False,
        )
    c.get("/api/v1/sessions/no-such-order")
    c.get("/nowhere")

    assert (
        value("public_pool_services_launches_total", result="started")
        == before["started"] + 1
    )
    assert (
        value("public_pool_services_launches_total", result="refused")
        == before["refused"] + 1
    )
    # Routes are templates, never IDs; hub calls are named, not paths.
    assert (
        value(
            "public_pool_services_http_requests_total",
            route="/api/v1/sessions/{order_id}",
            method="GET",
            code="404",
        )
        == before["detail"] + 1
    )
    assert (
        value(
            "public_pool_services_http_requests_total",
            route="unmatched",
            method="GET",
            code="404",
        )
        >= 1
    )
    assert (
        value("public_pool_services_hub_requests_total", op="resolve", code="200")
        == before["resolve"] + 3
    )
    text = generate_latest(REGISTRY).decode()
    assert "no-such-order" not in text and "jane" not in text
    # The app itself doesn't serve /metrics (the Ingress routes this port).
    assert c.get("/metrics").status_code == 404


def test_login_expired(env):
    fake, c = env
    as_user(c, "jane-cookie")
    fake.expired.add("jane-csrf")
    r = c.post(
        "/app/sessions",
        data={"site": "site-a", "template": "jupyterlab", "csrf": "jane-csrf"},
        headers={"origin": PUBLIC},
        follow_redirects=False,
    )
    # Off to sign in again through a same-site page (a form's redirect to the
    # identity provider would be dropped by form-action 'self'), then back to
    # the site's page; nothing launched.
    loc = r.headers["location"]
    assert r.status_code == 303 and loc.startswith(
        "/app/relogin?return=%2Fapp%2Fsites%2Fsite-a%3Fflash%3D"
    )
    page = c.get(loc).text
    assert (
        '<meta http-equiv="refresh" content="0; url=/auth/login?return=%2Fapp%2Fsites%2Fsite-a%3Fflash%3D'
        in page
    )
    # The return stays on the launch pages.
    assert (
        'url=/auth/login?return=%2Fapp%2F"'
        in c.get("/app/relogin?return=https://evil.example/").text
    )
    assert not fake.orders


def test_app_page_and_quick_launch(env):
    fake, c = env
    as_user(c, "jane-cookie")
    # Launch from the app's page: site and size as one choice, and star it.
    r = c.post(
        "/app/sessions",
        data={
            "template": "terminal",
            "choice": "site-a/small",
            "favorite": "1",
            "return": "/app/apps/terminal",
            "csrf": "jane-csrf",
        },
        headers={"origin": PUBLIC},
        follow_redirects=False,
    )
    assert r.status_code == 303 and "Added+to+quick+launch" in r.headers[
        "location"
    ].replace("%20", "+")
    (order,) = fake.orders.values()
    assert order["site"] == "site-a" and order["flavor"] == "small"
    assert fake.favorites["jane"] == [
        {"site": "site-a", "template": "terminal", "flavor": "small"}
    ]
    # Quick launch shows it, with a one-click launch and an unstar.
    page = c.get("/app/").text
    assert "Quick launch" in page and 'name="flavor" value="small"' in page
    assert (
        page.index("Running sessions")
        < page.index("Quick launch")
        < page.index("<h2>Sites</h2>")
    )
    # The starting session is up top, and on the history tab; once it's
    # stopped, only the history shows it.
    stop = "/app/sessions/00000000-0000-4000-8000-000000000001/stop"
    history = c.get("/app/?tab=history").text
    assert page.count(stop) == 1 and history.count(stop) == 1
    assert "<h2>Session history</h2>" in history and "Quick launch" not in history
    order["state"] = "stopped"
    page = c.get("/app/").text
    assert "Running sessions" not in page and ">stopped<" not in page
    assert ">stopped<" in c.get("/app/?tab=history").text
    # A launch that just failed says why on the first tab; an old one doesn't.
    order.update(state="failed", status={"message": "no account here"})
    assert "no account here" not in c.get("/app/").text
    order["createdAt"] = datetime.now(UTC).isoformat()
    assert "no account here" in c.get("/app/").text
    order.update(state="stopped", status={})
    assert "/app/sessions/00000000-0000-4000-8000-000000000001/stop" not in page
    # Star from the site's page (its first size), and unstar.
    r = c.post(
        "/app/favorites",
        data={
            "site": "site-a",
            "template": "jupyterlab",
            "on": "1",
            "return": "/app/sites/site-a",
            "csrf": "jane-csrf",
        },
        headers={"origin": PUBLIC},
        follow_redirects=False,
    )
    assert r.headers["location"].startswith("/app/sites/site-a?flash=")
    assert {
        "site": "site-a",
        "template": "jupyterlab",
        "flavor": "small",
    } in fake.favorites["jane"]
    assert "★" in c.get("/app/sites/site-a").text
    c.post(
        "/app/favorites",
        data={
            "site": "site-a",
            "template": "jupyterlab",
            "flavor": "small",
            "on": "0",
            "csrf": "jane-csrf",
        },
        headers={"origin": PUBLIC},
    )
    assert len(fake.favorites["jane"]) == 1
    # A favorite that's no longer launchable stays, marked, without a Launch.
    fake.offers[0]["connected"] = False
    page = c.get("/app/").text
    assert (
        "not available now" in page
        and 'title="Launch Web terminal at site-a"' not in page
    )
    # Returns stay on the launch pages; a missing choice is refused.
    r = c.post(
        "/app/sessions",
        data={
            "template": "terminal",
            "return": "https://evil.example/",
            "csrf": "jane-csrf",
        },
        headers={"origin": PUBLIC},
        follow_redirects=False,
    )
    assert r.headers["location"].startswith("/app/?error=")
    # Stale forms are refused.
    assert (
        c.post(
            "/app/favorites",
            data={"site": "site-a", "template": "terminal", "csrf": "nope"},
            headers={"origin": PUBLIC},
        ).status_code
        == 403
    )


def test_icon_urls_stay_on_the_hub():
    from public_pool.app import icon_url

    assert (
        icon_url("/template-icons/site-a/steam?v=ab12")
        == "/template-icons/site-a/steam?v=ab12"
    )
    assert icon_url("/static/icons/code.svg") == "/static/icons/code.svg"
    for bad in (
        "https://evil.example/x.png",
        "//evil.example/x.png",
        "/static/icons//evil",
        "javascript:alert(1)",
        "",
    ):
        assert icon_url(bad) == "", bad


def test_maintenance(env):
    """ADR-0024: notices on every page; a cordoned site takes no new sessions."""
    fake, c = env
    USERS["jane-cookie"]["notices"] = [
        {
            "message": "Hub upgrade",
            "action": "notice",
            "startsAt": "2026-11-20T12:00:00.123456789Z",
            "inForce": True,
        },
        {
            "site": "site-a",
            "message": "Cluster work",
            "action": "drain",
            "startsAt": "2026-11-21T08:30:00Z",
            "endsAt": "2026-11-21T10:00:00Z",
            "inForce": False,
        },
    ]
    try:
        upcoming = USERS["jane-cookie"]["notices"][1]
        fake.offers[0]["maintenance"] = [upcoming]
        page = as_user(c, "jane-cookie").get("/app/").text
        assert "Hub upgrade" in page and "Maintenance at site-a" in page
        assert "from 2026-11-21 08:30 UTC to 2026-11-21 10:00 UTC" in page
        assert "stop at the start" in page
        # Upcoming: still launchable, with a warning on the site's page.
        page = c.get("/app/sites/site-a").text
        assert "Maintenance from 2026-11-21 08:30 UTC" in page
        assert 'href="/app/apps/jupyterlab?site=site-a"' in page
        # In force: the site is closed for maintenance.
        fake.offers[0]["cordoned"] = True
        page = c.get("/app/").text
        assert "Closed for maintenance" in page
        page = c.get("/app/sites/site-a").text
        assert "closed for maintenance" in page and "/app/apps/jupyterlab?" not in page
        r = c.post(
            "/app/sessions",
            data={"csrf": "jane-csrf", "site": "site-a", "template": "terminal"},
            follow_redirects=False,
        )
        assert "closed%20for%20maintenance" in r.headers["location"].replace(
            "+", "%20"
        ), r.headers["location"]
        assert not fake.orders
    finally:
        USERS["jane-cookie"].pop("notices", None)
        fake.offers[0].pop("cordoned", None)
        fake.offers[0].pop("maintenance", None)


def test_degraded_site_takes_no_sessions(env):
    """Only a Ready site runs sessions; the reason is shown (ADR-0023 §2)."""
    fake, c = env
    a = fake.offers[0]
    a["health"] = "Degraded"
    a["offer"]["phase"] = "Degraded"
    a["offer"]["problems"] = [
        {"id": "PF-NETPOL-ENFORCED", "result": "fail", "reason": "NotEnforced"},
        {"id": "PF-INGRESS-CLASS", "result": "warn", "reason": "NotFound"},
    ]
    as_user(c, "jane-cookie")
    page = c.get("/app/sites/site-a").text
    assert "isn't taking sessions (Degraded)" in page
    assert "<code>PF-NETPOL-ENFORCED</code> (NotEnforced)" in page
    assert "PF-INGRESS-CLASS" not in page  # a warning isn't why
    assert 'href="/app/apps/jupyterlab?site=site-a"' not in page
    assert "safety checks failing" in c.get("/app/").text
    r = c.post(
        "/app/sessions",
        data={
            "site": "site-a",
            "template": "jupyterlab",
            "flavor": "small",
            "csrf": "jane-csrf",
        },
        headers={"origin": PUBLIC},
        follow_redirects=False,
    )
    assert r.status_code == 303 and "error=" in r.headers["location"]
    assert "PF-NETPOL-ENFORCED" in httpx.URL(r.headers["location"]).params["error"]
    assert not fake.orders


def test_unreadable_offer_skips_one_site(env):
    """ADR-0028 §6: one site's malformed offer leaves that site out; the
    launch page still works for everyone else."""
    import copy

    fake, c = env
    good = fake.offers[0]
    for bad in (
        {"problems": ["x"]},
        {"capacity": []},
        [1],
        {"capacity": {"gpus": ["a"]}},
    ):
        broken = copy.deepcopy(good)
        broken["site"] = "site-broken"
        broken["offer"] = bad
        fake.offers = [broken, good]
        as_user(c, "jane-cookie")
        r = c.get("/app/")
        assert r.status_code == 200, bad
        assert "site-a" in r.text and "site-broken" not in r.text, bad
    fake.offers = [good]


def test_order_ids_cant_reach_other_paths(env):
    """ADR-0027 §2: an order ID is a UUID or "not found"; it never changes
    which hub path is asked, and reads are only ever the caller's."""
    fake, c = env
    as_user(c, "jane-cookie")
    c.post(
        "/app/sessions",
        data={
            "site": "site-a",
            "template": "terminal",
            "flavor": "small",
            "csrf": "jane-csrf",
        },
        headers={"origin": PUBLIC},
    )
    (oid,) = fake.orders
    for bad in [
        "%2e",
        "%2E",
        ".",
        "..",
        "%2e%2e",
        "x/../..",
        oid + "/..",
        oid.upper(),
        "wo-1",
    ]:
        for path in (
            f"/api/v1/sessions/{bad}",
            f"/app/sessions/{bad}/open",
        ):
            r = c.get(path, follow_redirects=False)
            # Some of these the client itself normalises onto her own list;
            # nothing may come back but her own sessions.
            if r.status_code == 200:
                body = r.json()
                body = body if isinstance(body, list) else [body]
                assert all(s["owner"] == "jane" for s in body), (path, body)
            else:
                assert r.status_code in (303, 307, 404, 405), (path, r.status_code)
    assert all(p == "/internal/v1/work-orders/" + oid for p in fake.order_lookups), (
        fake.order_lookups
    )
    # Her own order: found. Max asking for it: not found.
    assert c.get(f"/api/v1/sessions/{oid}").status_code == 200
    as_user(c, "max-cookie")
    assert c.get(f"/api/v1/sessions/{oid}").status_code == 404
    assert c.get("/api/v1/sessions").json() == []


def test_https_only(env):
    """ADR-0027 §3: plain HTTP is redirected (page loads) or refused."""
    _, c = env
    r = c.get(
        "/app/?x=1", headers={"x-forwarded-proto": "http"}, follow_redirects=False
    )
    assert r.status_code == 308 and r.headers["location"] == PUBLIC + "/app/?x=1"
    r = c.post(
        "/app/sessions", headers={"x-forwarded-proto": "http"}, follow_redirects=False
    )
    assert r.status_code == 403
    r = c.get("/app/", follow_redirects=False)
    assert r.headers["strict-transport-security"].startswith("max-age=")


def test_settings_refuse_plain_http_outside_the_cluster(tmp_path):
    ok = {"token_file": "t", "public_url": PUBLIC}
    for url in (
        "http://pp-hub-internal.public-pool.svc",
        "http://pp-hub-internal.public-pool.svc.cluster.local:8080",
        "https://hub.example.org",
    ):
        Settings(hub_internal_url=url, **ok)
    for url in (
        "http://hub.example.org",
        "http://x.svc.evil.example",
        "http://hub-internal",
    ):
        with pytest.raises(ValueError):
            Settings(hub_internal_url=url, **ok)
    with pytest.raises(ValueError):
        Settings(
            hub_internal_url="http://pp-hub-internal.public-pool.svc",
            token_file="t",
            public_url="http://pool.test",
        )


def test_only_approved_apps(env, monkeypatch):
    """The pages offer what a site's admins approved, and a way to ask for
    the rest (ADR-0037)."""
    hub, client = env
    small, large = (
        {"name": "small", "cpu": "2", "memory": "4Gi"},
        {"name": "large", "cpu": "8", "memory": "32Gi"},
    )
    hub.offers[0]["sizes"] = [small, large]
    hub.offers[0]["templates"][0]["sizes"] = ["small", "large"]
    approved = {
        **USERS["max-cookie"],
        "launchApps": {"site-a": {"jupyterlab": ["small"]}},
    }
    monkeypatch.setitem(USERS, "max-cookie", approved)
    as_user(client, "max-cookie")

    page = client.get("/app/").text
    assert 'href="/app/apps/jupyterlab"' in page
    assert "/app/apps/terminal" not in page
    page = client.get("/app/sites/site-a").text
    assert "Not approved for you" in page
    assert "ask=site-a/terminal#ask" in page
    page = client.get("/app/apps/jupyterlab").text
    assert 'value="site-a/small"' in page
    assert 'value="site-a/large"' not in page
    assert "ask=site-a/jupyterlab/large#ask" in page
    assert client.get("/app/apps/terminal").status_code == 404
    # A hand-written launch gets the same answer (and the hub's own refusal
    # behind it).
    for template, flavor in (("terminal", "small"), ("jupyterlab", "large")):
        r = client.post(
            "/app/sessions",
            data={
                "csrf": "max-csrf",
                "site": "site-a",
                "template": template,
                "flavor": flavor,
            },
            follow_redirects=False,
        )
        assert "hasn%27t+approved" in r.headers["location"] or (
            "hasn%27t%20approved" in r.headers["location"]
        )
    assert not hub.orders

    # Every app at one size; then nothing at all.
    approved["launchApps"] = {"site-a": {"*": ["large"]}}
    page = client.get("/app/apps/jupyterlab").text
    assert 'value="site-a/large"' in page
    assert 'value="site-a/small"' not in page
    approved["launchApps"] = {"site-a": {}}
    assert "Nothing approved for you yet" in client.get("/app/").text
    assert "approved for you yet" in client.get("/app/sites/site-a").text


def test_machine_shows_its_own_size(env):
    """A machine's size comes with its template, not the site's (ADR-0041)."""
    hub, client = env
    hub.offers[0]["templates"].append(
        {
            "name": "steam",
            "kind": "machine",
            "title": "Steam",
            "sizes": ["machine"],
            "size": {
                "name": "machine",
                "cpu": "6",
                "memory": "12Gi",
                "gpu": {"count": 1, "resourceName": "nvidia.com/gpu"},
            },
        }
    )
    as_user(client, "max-cookie")
    page = client.get("/app/apps/steam").text
    assert "site-a/machine" in page
    assert "6 CPU, 12Gi, 1 GPU" in page
