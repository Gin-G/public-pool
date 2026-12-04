# Copyright Public Pool contributors
# SPDX-License-Identifier: Apache-2.0
"""Settings from the environment (set by the chart)."""

import os
import re
from dataclasses import dataclass
from urllib.parse import urlsplit

_LABEL = r"[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?"
_SERVICE = re.compile(rf"^{_LABEL}\.{_LABEL}\.svc(\.cluster\.local)?$")


def in_cluster(host: str) -> bool:
    """A Service's cluster DNS name: <service>.<namespace>.svc[.cluster.local]."""
    return bool(_SERVICE.match(host.lower().rstrip(".")))


@dataclass(frozen=True)
class Settings:
    # The engine's internal listener (ClusterIP), e.g. http://rp-public-pool-hub-internal.public-pool.svc
    hub_internal_url: str
    # Projected ServiceAccount token (audience public-pool-hub), re-read on every call.
    token_file: str
    # The hub's public URL, for same-origin checks and sign-in links.
    public_url: str
    display_name: str = "Public Pool"
    # Serve Prometheus metrics on this port (0: off). install/docs/metrics.md
    metrics_port: int = 0

    def __post_init__(self) -> None:
        # Nothing leaves the cluster unencrypted (ADR-0027 §3): the public URL
        # is https, and the hub is reached over https or, inside the
        # cluster, at its Service (<service>.<namespace>.svc).
        if not self.public_url.startswith("https://"):
            raise ValueError(f"RP_PUBLIC_URL must be https (got {self.public_url!r})")
        u = urlsplit(self.hub_internal_url)
        if u.scheme != "https" and not (
            u.scheme == "http" and in_cluster(u.hostname or "")
        ):
            raise ValueError(
                "RP_HUB_INTERNAL_URL must be https, or http to an in-cluster "
                f"Service (got {self.hub_internal_url!r})"
            )

    @classmethod
    def from_env(cls) -> "Settings":
        return cls(
            hub_internal_url=os.environ["RP_HUB_INTERNAL_URL"].rstrip("/"),
            token_file=os.environ.get(
                "RP_TOKEN_FILE", "/var/run/secrets/public-pool/hub/token"
            ),
            public_url=os.environ["RP_PUBLIC_URL"].rstrip("/"),
            display_name=os.environ.get("RP_DISPLAY_NAME", "Public Pool"),
            metrics_port=int(os.environ.get("RP_METRICS_PORT") or 0),
        )
