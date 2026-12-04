# Copyright Public Pool contributors
# SPDX-License-Identifier: Apache-2.0
"""Prometheus metrics for the product services (install/docs/metrics.md).

Served on their own port (RP_METRICS_PORT, 9090 in the chart), never on the
port the hub's Ingress routes to. Labels never carry people or session IDs:
routes are the path templates (/api/v1/sessions/{order_id}).
"""

import time

from prometheus_client import (
    Counter,
    Gauge,
    Histogram,
    disable_created_metrics,
    start_http_server,
)
from starlette.types import ASGIApp, Receive, Scope, Send

REQUESTS = Counter(
    "public_pool_services_http_requests_total",
    "HTTP requests served, by route template, method and status code.",
    ["route", "method", "code"],
)
DURATION = Histogram(
    "public_pool_services_http_request_duration_seconds",
    "Time to serve an HTTP request, by route template and method.",
    ["route", "method"],
    buckets=(0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30),
)
IN_FLIGHT = Gauge(
    "public_pool_services_http_requests_in_flight",
    "HTTP requests being served now.",
)
HUB_CALLS = Counter(
    "public_pool_services_hub_requests_total",
    "Calls to the engine's internal API, by call and status code (error: no response).",
    ["op", "code"],
)
HUB_DURATION = Histogram(
    "public_pool_services_hub_request_duration_seconds",
    "Time for a call to the engine's internal API, by call.",
    ["op"],
    buckets=(0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 15),
)
LAUNCHES = Counter(
    "public_pool_services_launches_total",
    "Session launches asked for, by result: started, refused (not allowed or not "
    "available; the person was told why), limit (over a limit, ADR-0022) or "
    "hub_error (the hub refused it).",
    ["result"],
)
STOPS = Counter(
    "public_pool_services_stops_total",
    "Session stops asked for, by result: started, refused, hub_error.",
    ["result"],
)

METHODS = {"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}


class Instrument:
    """ASGI middleware: counts and times HTTP requests by route template."""

    def __init__(self, app: ASGIApp):
        self.app = app

    async def __call__(self, scope: Scope, receive: Receive, send: Send) -> None:
        if scope["type"] != "http":
            await self.app(scope, receive, send)
            return
        status = {"code": 500}

        async def send_wrapper(message):
            if message["type"] == "http.response.start":
                status["code"] = message["status"]
            await send(message)

        start = time.perf_counter()
        IN_FLIGHT.inc()
        try:
            await self.app(scope, receive, send_wrapper)
        finally:
            IN_FLIGHT.dec()
            # The router records the matched route in the scope it was given.
            route = getattr(scope.get("route"), "path", None) or "unmatched"
            method = scope.get("method", "")
            method = method if method in METHODS else "other"
            REQUESTS.labels(route, method, str(status["code"])).inc()
            DURATION.labels(route, method).observe(time.perf_counter() - start)


def serve(port: int) -> None:
    """Serve /metrics on port in a background thread."""
    disable_created_metrics()  # no *_created series: noise for Prometheus
    start_http_server(port)
