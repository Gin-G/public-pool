# Copyright Public Pool contributors
# SPDX-License-Identifier: Apache-2.0
"""public-pool-services: the sessions API and launch pages (ADR-0006, ADR-0016).

Served on the hub's host under /app (pages) and /api/v1 (JSON, product/api/openapi.yaml).
Shares the console's sign-in: the console session cookie is resolved through the
engine's internal API, so there is one login.
"""

import logging
import re
from datetime import UTC, datetime, timedelta
from pathlib import Path
from urllib.parse import quote

from fastapi import FastAPI, Form, Request
from fastapi.responses import HTMLResponse, JSONResponse, RedirectResponse, Response
from fastapi.templating import Jinja2Templates

from . import gauges, metrics
from .hub import HubClient, HubError, User
from .settings import Settings

log = logging.getLogger(__name__)

SESSION_COOKIE = "__Host-pp_session"

# Launching needs a recent enough sign-in: each site checks the person's ID
# token with the identity provider (ADR-0023).
LOGIN_EXPIRED = "Your sign-in is too old to launch with. Sign in again."
# Only a Ready site runs sessions: a failing preflight check (e.g.
# NetworkPolicy not enforced) stops every launch there, at the hub and at the
# site's agent (ADR-0023 §2).
LAUNCHABLE = {"Ready"}
STARTING = {"queued", "delivered"}

templates = Jinja2Templates(directory=str(Path(__file__).parent / "templates"))


def utc(value: str | None) -> str:
    """An RFC 3339 time from the hub as "2026-11-20 14:00 UTC" (the console's format)."""
    if not value:
        return ""
    # Go sends up to nine fractional digits; minutes are all we show.
    m = re.match(
        r"(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.\d+)?(Z|[+-]\d{2}:\d{2})?$", value
    )
    if not m:
        return value
    t = datetime.fromisoformat(m.group(1) + (m.group(2) or "Z").replace("Z", "+00:00"))
    return t.astimezone(UTC).strftime("%Y-%m-%d %H:%M UTC")


templates.env.filters["utc"] = utc


def create_app(settings: Settings, hub: HubClient | None = None) -> FastAPI:
    hub = hub or HubClient(settings.hub_internal_url, settings.token_file)
    app = FastAPI(
        title="Public Pool services", docs_url=None, redoc_url=None, openapi_url=None
    )

    app.add_middleware(metrics.Instrument)

    @app.middleware("http")
    async def headers(request: Request, call_next):
        # HTTPS only (ADR-0027 §3): the ingress says how the browser came in.
        proto = request.headers.get("x-forwarded-proto", "").split(",")[0].strip()
        if proto.lower() == "http":
            if request.method in ("GET", "HEAD"):
                return RedirectResponse(
                    settings.public_url
                    + request.url.path
                    + (("?" + request.url.query) if request.url.query else ""),
                    status_code=308,
                )
            return Response("HTTPS only", status_code=403)
        resp = await call_next(request)
        resp.headers["Strict-Transport-Security"] = "max-age=63072000"
        resp.headers["Content-Security-Policy"] = (
            "default-src 'none'; style-src 'self'; img-src 'self'; font-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"
        )
        resp.headers["X-Content-Type-Options"] = "nosniff"
        resp.headers["Referrer-Policy"] = "same-origin"
        resp.headers["Cache-Control"] = "no-store"
        return resp

    def current_user(request: Request) -> User | None:
        cookie = request.cookies.get(SESSION_COOKIE)
        return hub.resolve(cookie) if cookie else None

    def same_origin(request: Request, user: User, token: str | None) -> bool:
        origin = request.headers.get("origin")
        if origin and origin != settings.public_url:
            return False
        return bool(token) and token == user.csrf

    def page(request: Request, name: str, status: int = 200, **ctx) -> HTMLResponse:
        ctx.setdefault("hub_name", settings.display_name)
        return templates.TemplateResponse(request, name, ctx, status_code=status)

    def message(
        request: Request, title: str, text: str, status: int, user: User | None = None
    ) -> HTMLResponse:
        return page(
            request, "message.html", status=status, title=title, text=text, user=user
        )

    def sign_in(request: Request) -> RedirectResponse:
        return RedirectResponse(
            "/auth/login?return=" + quote(request.url.path), status_code=302
        )

    def launch_options(user: User) -> list[dict]:
        out = []
        for o in hub.offers():
            try:
                site = site_option(o, user)
            except (AttributeError, KeyError, TypeError, ValueError):
                # One site's unreadable offer must not break the page for
                # everyone (ADR-0028 §6): leave that site out.
                log.warning(
                    "skipping a site whose offer can't be read: %r", o.get("site")
                )
                continue
            if site is not None:
                out.append(site)
        return out

    def site_option(o: dict, user: User) -> dict | None:
        offer = o.get("offer") or {}
        if not isinstance(offer, dict):
            raise TypeError("offer")
        # The hub sends the templates launchable at this site (its own,
        # as the site configured it), each with the sizes it may use.
        # Only those the site's admins approved this person for are theirs to
        # launch; the rest they may ask for (ADR-0037).
        # The site's sizes in full (CPU, memory, GPUs), as the hub has them.
        sizes = {f.get("name"): f for f in o.get("sizes") or offer.get("flavors") or []}
        approved, askable = [], []
        for t in o.get("templates") or []:
            # A machine has one size of its own (ADR-0041).
            own = t.get("size") or {}
            mine = [
                n
                for n in t.get("sizes") or []
                if user.approved_for(o["site"], t["name"], n)
            ]
            others = [n for n in t.get("sizes") or [] if n not in mine]
            if mine:
                info = [
                    own if own.get("name") == n else sizes.get(n, {"name": n})
                    for n in mine
                ]
                approved.append(
                    {**t, "sizes": mine, "sizeInfo": info, "askable": others}
                )
            else:
                askable.append({**t, "title": t.get("title") or t["name"]})
        o["templates"], o["askable"] = approved, askable
        o["phase"] = offer.get("phase", "Unknown")
        # Why a site isn't Ready: its failing checks, as reason codes.
        o["problems"] = [
            p
            for p in offer.get("problems") or []
            if p.get("result") in ("fail", "skipped")
        ]
        # How busy the site is: everyone's sessions against its nodes.
        o["gauges"] = gauges.site_gauges(offer, o.get("inUse"))
        o["nodes"] = gauges.nodes(offer)
        # Maintenance (ADR-0024): a cordoned site takes no new sessions;
        # an upcoming window is shown so people can plan around it.
        o["maintenance"] = o.get("maintenance") or []
        o["upcoming"] = next(
            (m for m in o["maintenance"] if not m.get("inForce")), None
        )
        o["launchable"] = (
            o.get("state") == "active"
            and not o.get("cordoned")
            and o.get("connected")
            and o.get("health") in LAUNCHABLE
            and user.may_launch_at(o["site"])
            and bool(o["templates"])
        )
        # Operators see every site (to check on them); others, where they may launch.
        if user.operator or user.may_launch_at(o["site"]):
            o["access"] = user.may_launch_at(o["site"])
            return o
        return None

    def apps_of(sites: list[dict]) -> list[dict]:
        """The apps (sites' templates, by name) the person may launch, each
        with the sites offering it and its sizes there (ADR-0034)."""
        apps: dict[str, dict] = {}
        for o in sites:
            if not o.get("access"):
                continue
            for t in o["templates"]:
                a = apps.setdefault(
                    t["name"],
                    {
                        "name": t["name"],
                        "title": t.get("title") or t["name"],
                        "kind": t.get("kind", ""),
                        "icon": ICONS.get(t.get("kind", ""), "app"),
                        # The template's own icon on the hub (uploaded, or
                        # else its kind's built-in one), else the glyph by kind.
                        "icon_url": icon_url(t.get("icon", "")),
                        "description": t.get("description", ""),
                        "sites": [],
                    },
                )
                a["sites"].append(
                    {
                        "offer": o,
                        "sizes": t["sizeInfo"],
                        "askable": t["askable"],
                        "launchable": o["launchable"],
                    }
                )
        for a in apps.values():
            a["launchable"] = any(x["launchable"] for x in a["sites"])
        return list(apps.values())

    def favorites_of(user: User, apps: list[dict]) -> list[dict]:
        """The person's starred launches, each marked available or not."""
        try:
            favs = hub.favorites(user.cookie)
        except HubError:
            return []  # an older hub: no Quick launch
        by_name = {a["name"]: a for a in apps}
        out = []
        for f in favs:
            a = by_name.get(f.get("template"))
            at = next(
                (
                    x
                    for x in (a or {}).get("sites", [])
                    if x["offer"]["site"] == f.get("site")
                ),
                None,
            )
            size = next(
                (
                    z
                    for z in (at or {}).get("sizes", [])
                    if z.get("name") == f.get("flavor")
                ),
                None,
            )
            out.append(
                {
                    **f,
                    "app": a
                    or {
                        "name": f.get("template"),
                        "title": f.get("template"),
                        "icon": "app",
                    },
                    "spec": spec(size) if size else "",
                    "available": bool(at and at["launchable"] and size),
                }
            )
        return out

    def describe(s: dict) -> dict:
        # Never pass a signed order on to the browser: a launch's carries the
        # owner's ID token, which only the site may see (ADR-0027).
        s.pop("signed", None)
        payload = s.get("payload") or {}
        status = s.get("status") or {}
        tpl = payload.get("template") or {}
        s["template"] = tpl.get("name", "")
        s["interface"] = (
            tpl.get("title") or tpl.get("name") or payload.get("interface", "")
        )
        s["flavor"] = payload.get("flavor", "")
        s["reason"] = status.get("reason", "")
        s["message"] = status.get("message", "")
        return s

    def just_failed(sessions: list[dict]) -> dict | None:
        # The newest launch, if it failed in the last hour: the Launch tab
        # says why, since failed sessions are otherwise only in the history.
        s = max(sessions, key=lambda s: s["createdAt"], default=None)
        if s is None or s["state"] != "failed":
            return None
        age = datetime.now(UTC) - datetime.fromisoformat(s["createdAt"])
        return s if age < timedelta(hours=1) else None

    # --- pages ------------------------------------------------------------

    def my_usage(user: User) -> dict:
        try:
            return hub.usage(user.cookie)
        except HubError:
            return {}  # an older hub: no usage shown

    @app.get("/app/", response_class=HTMLResponse)
    @app.get("/app", response_class=HTMLResponse)
    def launch_page(request: Request):
        user = current_user(request)
        if user is None:
            return sign_in(request)
        sites = launch_options(user)
        sessions = [describe(s) for s in hub.sessions(user.cookie)]
        refresh = any(s["state"] in STARTING for s in sessions)
        usage = my_usage(user)
        for o in sites:
            o["usage"] = (usage.get("sites") or {}).get(o["site"])
        apps = apps_of(sites)
        return page(
            request,
            "launch.html",
            user=user,
            sites=sites,
            apps=apps,
            favorites=favorites_of(user, apps),
            sessions=sessions,
            failed=just_failed(sessions),
            tab=request.query_params.get("tab", ""),
            pool_usage=usage.get("pool"),
            refresh=refresh,
            flash=request.query_params.get("flash", ""),
            error=request.query_params.get("error", ""),
        )

    @app.get("/app/sites/{site}", response_class=HTMLResponse)
    def site_page(request: Request, site: str):
        # One site's cluster and what can be launched there. The same sites
        # as the launch page: operators see every one, others where they
        # may launch.
        user = current_user(request)
        if user is None:
            return sign_in(request)
        o = next((x for x in launch_options(user) if x["site"] == site), None)
        if o is None:
            return message(
                request,
                "No such site",
                "Either there's no site by that name, or you can't launch there.",
                404,
                user,
            )
        o["usage"] = (my_usage(user).get("sites") or {}).get(site)
        apps = [a for a in apps_of([o])]
        starred = {
            (f["template"], f["flavor"])
            for f in favorites_of(user, apps)
            if f.get("site") == site
        }
        return page(
            request,
            "site.html",
            title=site,
            user=user,
            o=o,
            apps=apps,
            starred={t for t, _ in starred},
            flash=request.query_params.get("flash", ""),
            error=request.query_params.get("error", ""),
        )

    @app.get("/app/apps/{template}", response_class=HTMLResponse)
    def app_page(request: Request, template: str):
        # One app: pick a site and a size together, then launch.
        user = current_user(request)
        if user is None:
            return sign_in(request)
        a = next(
            (x for x in apps_of(launch_options(user)) if x["name"] == template), None
        )
        if a is None:
            return message(
                request,
                "No such app",
                "No site offers that app to you. If one hosts it, ask for it on My sites.",
                404,
                user,
            )
        want = request.query_params.get("site", "")
        pick = next(
            (x for x in a["sites"] if x["launchable"] and x["offer"]["site"] == want),
            next((x for x in a["sites"] if x["launchable"]), None),
        )
        choice = ""
        if pick and pick["sizes"]:
            choice = pick["offer"]["site"] + "/" + pick["sizes"][0].get("name", "")
        return page(
            request,
            "app.html",
            title=a["title"],
            user=user,
            a=a,
            choice=choice,
            flash=request.query_params.get("flash", ""),
            error=request.query_params.get("error", ""),
        )

    @app.get("/app/relogin", response_class=HTMLResponse)
    def relogin(request: Request):
        # A page, not a redirect: its refresh is a plain navigation, which the
        # form-action CSP doesn't limit, so sign-in can go on to the identity
        # provider. Back to a launch page afterwards.
        back = local(request.query_params.get("return", "/app/"))
        to = "/auth/login?return=" + quote(back, safe="")
        return page(
            request,
            "message.html",
            title="Signing you in again",
            text="Your sign-in is too old to launch with: each site checks it. Taking you to sign in again (usually without a prompt); nothing was launched yet.",
            link=to,
            link_text="Sign in again",
            go_to=to,
            user=current_user(request),
        )

    @app.post("/app/favorites")
    def favorite_form(
        request: Request,
        site: str = Form(...),
        template: str = Form(...),
        flavor: str = Form(""),
        on: str = Form("1"),
        csrf: str = Form(""),
        back: str = Form("/app/", alias="return"),
    ):
        user = current_user(request)
        if user is None:
            return sign_in(request)
        if not same_origin(request, user, csrf):
            return message(
                request,
                "Request refused",
                "The form was stale or came from another site. Reload and try again.",
                403,
                user,
            )
        to = local(back)
        if not flavor:
            # Starred from a site's app tile: its first size there.
            o = next((x for x in launch_options(user) if x["site"] == site), None)
            t = next(
                (t for t in (o or {}).get("templates", []) if t["name"] == template),
                None,
            )
            flavor = ((t or {}).get("sizes") or [""])[0]
        if not flavor:
            return RedirectResponse(
                with_query(to, "error", "That app isn't offered at that site."),
                status_code=303,
            )
        try:
            hub.set_favorite(user.cookie, site, template, flavor, on == "1")
        except HubError as e:
            return RedirectResponse(with_query(to, "error", e.title), status_code=303)
        return RedirectResponse(
            with_query(
                to,
                "flash",
                "Added to quick launch." if on == "1" else "Removed from quick launch.",
            ),
            status_code=303,
        )

    @app.post("/app/sessions")
    def launch_form(
        request: Request,
        template: str = Form(...),
        site: str = Form(""),
        flavor: str = Form(""),
        choice: str = Form(""),
        favorite: str = Form(""),
        csrf: str = Form(""),
        back: str = Form("", alias="return"),
    ):
        user = current_user(request)
        if user is None:
            return sign_in(request)
        if not same_origin(request, user, csrf):
            return message(
                request,
                "Request refused",
                "The form was stale or came from another site. Reload and try again.",
                403,
                user,
            )
        if choice:
            # The app page picks a site and a size together: "site/size".
            site, _, flavor = choice.partition("/")
        # Back to where the form was on a refusal; the launch page lists sessions.
        here = local(back) if back else "/app/sites/" + quote(site, safe="")
        if not site:
            return RedirectResponse(
                with_query(here, "error", "Choose a site and a size."), status_code=303
            )
        err = launch(user, site, template, flavor)
        if err == LOGIN_EXPIRED:
            again = with_query(
                here,
                "flash",
                "You were signed in again. Nothing was launched yet: launch once more.",
            )
            # Not straight to /auth/login: that redirects on to the identity
            # provider, and this page's CSP (form-action 'self') makes the
            # browser drop a form's redirect to another origin, silently.
            return RedirectResponse(
                "/app/relogin?return=" + quote(again, safe=""), status_code=303
            )
        if err:
            return RedirectResponse(with_query(here, "error", err), status_code=303)
        note = ""
        if favorite == "1":
            o = next((x for x in launch_options(user) if x["site"] == site), None)
            t = next(
                (t for t in (o or {}).get("templates", []) if t["name"] == template),
                None,
            )
            try:
                hub.set_favorite(
                    user.cookie,
                    site,
                    template,
                    flavor or ((t or {}).get("sizes") or [""])[0],
                    True,
                )
                note = " Added to quick launch."
            except HubError as e:
                note = f" (Not added to quick launch: {e.title})"
        return RedirectResponse(
            with_query(
                "/app/",
                "flash",
                f"Starting {template} at {site}. It opens when it's ready.{note}",
            ),
            status_code=303,
        )

    @app.post("/app/sessions/{order_id}/stop")
    def stop_form(request: Request, order_id: str, csrf: str = Form("")):
        user = current_user(request)
        if user is None:
            return sign_in(request)
        if not same_origin(request, user, csrf):
            return message(
                request,
                "Request refused",
                "The form was stale or came from another site. Reload and try again.",
                403,
                user,
            )
        err = stop(user, order_id)
        if err:
            return RedirectResponse("/app/?error=" + quote(err), status_code=303)
        return RedirectResponse(
            "/app/?flash=" + quote("Stopping the session."), status_code=303
        )

    @app.get("/app/sessions/{order_id}/open")
    def open_session(request: Request, order_id: str):
        # A link, not a form: it only sends the owner to their session.
        user = current_user(request)
        if user is None:
            return sign_in(request)
        try:
            s = hub.order(user.cookie, order_id)
            if (
                s.get("owner") != user.sub
                or s.get("type") != "session.v1"
                or not s.get("routeId")
            ):
                return message(request, "No such session", "", 404, user)
            if s.get("state") != "running":
                return RedirectResponse(
                    "/app/?error=" + quote("That session isn't running."),
                    status_code=303,
                )
        except HubError as e:
            if e.status == 404:
                return message(request, "No such session", "", 404, user)
            raise
        if not s.get("url"):
            return message(
                request,
                "Sessions can't be opened",
                "This hub has no sessions host configured.",
                503,
                user,
            )
        # The sessions host sends the browser to the console, which opens the
        # session only for its owner's login (ADR-0023): nothing to mint here.
        return RedirectResponse(s["url"], status_code=303)

    # --- JSON API (product/api/openapi.yaml) -----------------------------

    def api_user(request: Request) -> User | None:
        return current_user(request)

    @app.get("/api/v1/sessions")
    def list_my_sessions(request: Request):
        user = api_user(request)
        if user is None:
            return problem(401, "Sign in first")
        return [describe(s) for s in hub.sessions(user.cookie)]

    @app.post("/api/v1/sessions")
    async def launch_session(request: Request):
        user = api_user(request)
        if user is None:
            return problem(401, "Sign in first")
        if not same_origin(request, user, request.headers.get("x-csrf-token")):
            return problem(403, "Missing or wrong X-CSRF-Token")
        body = await request.json()
        err = launch(
            user,
            body.get("site", ""),
            body.get("template", ""),
            body.get("flavor", ""),
        )
        if err == LOGIN_EXPIRED:
            return problem(401, err)
        if err:
            return problem(400, err)
        return JSONResponse({"status": "starting"}, status_code=202)

    @app.get("/api/v1/sessions/{order_id}")
    def get_session(request: Request, order_id: str):
        user = api_user(request)
        if user is None:
            return problem(401, "Sign in first")
        try:
            s = hub.order(user.cookie, order_id)
        except HubError as e:
            return problem(e.status, e.title)
        if s.get("owner") != user.sub or s.get("type") != "session.v1":
            return problem(404, "No such session")
        return describe(s)

    @app.delete("/api/v1/sessions/{order_id}")
    def stop_session(request: Request, order_id: str):
        user = api_user(request)
        if user is None:
            return problem(401, "Sign in first")
        if not same_origin(request, user, request.headers.get("x-csrf-token")):
            return problem(403, "Missing or wrong X-CSRF-Token")
        err = stop(user, order_id)
        if err:
            return problem(400, err)
        return Response(status_code=202)

    # --- actions ----------------------------------------------------------

    def problem_list(offer: dict) -> str:
        names = [
            f"{p.get('id')}: {p.get('reason')}" for p in offer.get("problems") or []
        ]
        return ", ".join(names) or f"preflight {offer.get('health', 'Unknown')}"

    def launch(user: User, site: str, template: str, flavor: str) -> str:
        err, result = launch_order(user, site, template, flavor)
        metrics.LAUNCHES.labels(result).inc()
        return err

    def launch_order(
        user: User, site: str, template: str, flavor: str
    ) -> tuple[str, str]:
        if not user.may_launch_at(site):
            return "You can't launch sessions at that site.", "refused"
        offer = next((o for o in launch_options(user) if o["site"] == site), None)
        if offer is not None and offer.get("cordoned"):
            return "That site is closed for maintenance right now.", "refused"
        if (
            offer is not None
            and offer.get("connected")
            and offer.get("health") not in LAUNCHABLE
        ):
            why = problem_list(offer)
            msg = f"That site isn't taking sessions: its safety checks are failing ({why})."
            return msg + " Its admins can see what to fix.", "refused"
        not_approved = (
            "A site admin hasn't approved you for that app at that size. Ask for it on My sites.",
            "refused",
        )
        if any(t["name"] == template for t in (offer or {}).get("askable", [])):
            return not_approved
        if offer is None or not offer["launchable"]:
            return "That site isn't available right now.", "refused"
        tpl = next((t for t in offer["templates"] if t.get("name") == template), None)
        if tpl is None:
            return "That site doesn't offer that template.", "refused"
        sizes = tpl.get("sizes") or []
        if flavor in tpl["askable"]:
            return not_approved
        if flavor and flavor not in sizes:
            return "That template can't use that size at this site.", "refused"
        try:
            hub.create_order(
                site,
                "session.v1",
                user.cookie,
                template=template,
                flavor=flavor or (sizes[0] if sizes else ""),
            )
        except HubError as e:
            if e.status == 409:
                # Over a limit (ADR-0022): the hub's message says which.
                return e.title, "limit"
            if e.status == 401:
                # The sign-in's ID token is too old for a site to accept.
                return LOGIN_EXPIRED, "login_expired"
            return f"The hub refused the launch: {e.title}", "hub_error"
        return "", "started"

    def stop(user: User, order_id: str) -> str:
        err, result = stop_order(user, order_id)
        metrics.STOPS.labels(result).inc()
        return err

    def stop_order(user: User, order_id: str) -> tuple[str, str]:
        try:
            s = hub.order(user.cookie, order_id)
            if s.get("owner") != user.sub or s.get("type") != "session.v1":
                return "No such session.", "refused"
            hub.create_order(
                s["site"],
                "session-stop.v1",
                user.cookie,
                {"routeId": s["routeId"]},
                stops=order_id,
            )
        except HubError as e:
            return f"The hub refused: {e.title}", "hub_error"
        return "", "started"

    @app.get("/app/healthz")
    def healthz():
        return {"status": "ok"}

    return app


# Tile icons by template kind (templates/icons.html draws them); a site's
# "web" templates and unknown kinds get the generic one.
ICONS = {
    "jupyterlab": "jupyter",
    "terminal": "term",
    "codeServer": "code",
    "desktop": "desktop",
    "machine": "machine",
}


def spec(size: dict) -> str:
    """A size for people: "2 CPU, 4Gi, 1 GPU"."""
    parts = []
    if size.get("cpu"):
        parts.append(f"{size['cpu']} CPU")
    if size.get("memory"):
        parts.append(size["memory"])
    n = (size.get("gpu") or {}).get("count") or 0
    if n:
        parts.append(f"{n} GPU" + ("s" if n > 1 else ""))
    return ", ".join(parts)


def icon_url(url: str) -> str:
    """A template icon URL from the hub: same-host paths only."""
    if url.startswith(("/static/icons/", "/template-icons/")) and "//" not in url:
        return url
    return ""


def local(path: str) -> str:
    """A return path on the launch pages only; anything else goes to /app/."""
    if (
        not path.startswith("/app/")
        or path.startswith("//")
        or "\\" in path
        or any(c in path for c in "\r\n")
    ):
        return "/app/"
    return path


def with_query(path: str, key: str, value: str) -> str:
    return path + ("&" if "?" in path else "?") + key + "=" + quote(value)


def problem(status: int, title: str) -> JSONResponse:
    return JSONResponse(
        {"title": title, "status": status},
        status_code=status,
        media_type="application/problem+json",
    )


def main() -> FastAPI:  # uvicorn --factory public_pool.app:main
    settings = Settings.from_env()
    if settings.metrics_port:
        metrics.serve(settings.metrics_port)
    return create_app(settings)
