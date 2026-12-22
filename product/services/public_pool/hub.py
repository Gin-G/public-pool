# Copyright Public Pool contributors
# SPDX-License-Identifier: Apache-2.0
"""Client for the engine's internal API (ADR-0016). Never imports engine code (ADR-0001)."""

import time
import uuid
from dataclasses import dataclass, field
from pathlib import Path
from urllib.parse import quote

import httpx

from . import metrics

SESSION_HEADER = "X-PP-Session"


def valid_order_id(order_id: str) -> bool:
    """Work order IDs are UUIDs (canonical, lowercase)."""
    try:
        return str(uuid.UUID(order_id)) == order_id
    except (ValueError, AttributeError, TypeError):
        return False


class HubError(Exception):
    def __init__(self, status: int, title: str):
        super().__init__(f"{status} {title}")
        self.status = status
        self.title = title


@dataclass
class User:
    sub: str
    email: str
    name: str
    csrf: str
    operator: bool
    # Sites this person is a site admin of, and where they may launch
    # (site admins and site users; ADR-0017). The hub decides; it also
    # refuses session orders for anyone else.
    admin_sites: list[str] = field(default_factory=list)
    launch_sites: list[str] = field(default_factory=list)
    # What they may launch at each: site -> template -> sizes, "*" for every
    # one (ADR-0037). None from a hub that doesn't say; it still refuses.
    launch_apps: dict[str, dict[str, list[str]]] | None = None
    style_url: str = "/static/style.css"
    # Maintenance windows to show on every page (ADR-0024): pool-wide ones
    # and those at sites this person may use, as the hub sends them.
    notices: list[dict] = field(default_factory=list)
    # The browser's console sign-in cookie: orders are made for this login,
    # and launch orders carry its ID token to the site (ADR-0023).
    cookie: str = field(default="", repr=False)

    @property
    def display(self) -> str:
        return self.email or self.name or self.sub

    def may_launch_at(self, site: str) -> bool:
        return site in self.launch_sites

    def approved_for(self, site: str, template: str, size: str) -> bool:
        """A site admin approved them for this app at this size. For showing
        the right choices: the hub checks every launch itself."""
        if self.launch_apps is None:
            return self.may_launch_at(site)
        apps = self.launch_apps.get(site) or {}
        return any(s in (size, "*") for t in (template, "*") for s in apps.get(t) or [])

    @property
    def may_launch(self) -> bool:
        return bool(self.launch_sites)


class HubClient:
    def __init__(
        self,
        base_url: str,
        token_file: str,
        transport: httpx.BaseTransport | None = None,
    ):
        self._token_file = Path(token_file)
        self._http = httpx.Client(base_url=base_url, transport=transport, timeout=15.0)

    def _headers(self) -> dict[str, str]:
        return {"Authorization": "Bearer " + self._token_file.read_text().strip()}

    def _call(self, op: str, method: str, path: str, session: str = "", **kw):
        # op names the call in metrics (path templates, never IDs). session:
        # the browser's console cookie, for reads the hub answers only for
        # that person (ADR-0027 §2).
        start = time.perf_counter()
        code = "error"
        headers = self._headers()
        if session:
            headers[SESSION_HEADER] = session
        try:
            r = self._http.request(method, path, headers=headers, **kw)
            code = str(r.status_code)
        finally:
            metrics.HUB_CALLS.labels(op, code).inc()
            metrics.HUB_DURATION.labels(op).observe(time.perf_counter() - start)
        if r.status_code >= 300:
            title = ""
            try:
                title = r.json().get("title", "")
            except ValueError:
                pass
            raise HubError(r.status_code, title or r.reason_phrase)
        return r.json() if r.content else None

    def resolve(self, cookie: str) -> User | None:
        try:
            d = self._call(
                "resolve",
                "POST",
                "/internal/v1/web-sessions:resolve",
                json={"cookie": cookie},
            )
        except HubError as e:
            if e.status == 404:
                return None
            raise
        return User(
            sub=d["sub"],
            email=d.get("email", ""),
            name=d.get("name", ""),
            csrf=d["csrf"],
            operator=bool(d.get("operator")),
            admin_sites=list(d.get("adminSites") or d.get("contactSites") or []),
            launch_sites=list(d.get("launchSites") or []),
            launch_apps=d.get("launchApps"),
            style_url=d.get("styleURL") or "/static/style.css",
            notices=list(d.get("notices") or []),
            cookie=cookie,
        )

    def offers(self) -> list[dict]:
        return self._call("offers", "GET", "/internal/v1/offers")

    def create_order(
        self,
        site: str,
        typ: str,
        cookie: str,
        payload: dict | None = None,
        stops: str = "",
        template: str = "",
        flavor: str = "",
    ) -> dict:
        # session.v1: the hub resolves the site's template into the payload
        # and refuses one that isn't launchable at the site (ADR-0034). The
        # order is for the person signed in with cookie, never anyone else.
        body = {
            "site": site,
            "type": typ,
            "cookie": cookie,
            "payload": payload or {},
            "stops": stops,
            "template": template,
            "flavor": flavor,
        }
        return self._call("create_order", "POST", "/internal/v1/work-orders", json=body)

    # Reads are for the person signed in with cookie: the hub resolves it
    # and never answers for anyone else (ADR-0027 §2).

    def usage(self, cookie: str) -> dict:
        """The person's live sessions and resources against their limits:
        per site and across the pool (ADR-0022)."""
        return self._call("usage", "GET", "/internal/v1/usage", session=cookie)

    def sessions(self, cookie: str) -> list[dict]:
        return self._call("sessions", "GET", "/internal/v1/work-orders", session=cookie)

    def order(self, cookie: str, order_id: str) -> dict:
        """One of the person's orders. Anything but a UUID is "not found",
        so an ID can never change which hub path is asked."""
        if not valid_order_id(order_id):
            raise HubError(404, "no such work order")
        return self._call(
            "order",
            "GET",
            "/internal/v1/work-orders/" + quote(order_id, safe=""),
            session=cookie,
        )

    def favorites(self, cookie: str) -> list[dict]:
        """The person's starred launches: [{site, template, flavor}]."""
        return self._call("favorites", "GET", "/internal/v1/favorites", session=cookie)

    def set_favorite(
        self, cookie: str, site: str, template: str, flavor: str, on: bool
    ) -> None:
        # For the person signed in with cookie, never one the caller names.
        self._call(
            "set_favorite",
            "POST",
            "/internal/v1/favorites",
            json={
                "cookie": cookie,
                "site": site,
                "template": template,
                "flavor": flavor,
                "on": on,
            },
        )
