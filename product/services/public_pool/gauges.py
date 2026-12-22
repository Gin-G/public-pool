# Copyright Public Pool contributors
# SPDX-License-Identifier: Apache-2.0
"""Site gauges for the launch pages: what everyone's sessions use at a site
against what its nodes hold, else the site's limits for everyone together
(ADR-0022). Mirrors the console's engine/hub/console/gauges.go."""

import re

_SUFFIX = {
    "": 1,
    "m": 1e-3,
    "k": 1e3,
    "M": 1e6,
    "G": 1e9,
    "T": 1e12,
    "P": 1e15,
    "E": 1e18,
    "Ki": 2**10,
    "Mi": 2**20,
    "Gi": 2**30,
    "Ti": 2**40,
    "Pi": 2**50,
    "Ei": 2**60,
}
_QUANTITY = re.compile(
    r"^([+-]?[0-9.]+)(?:[eE]([+-]?[0-9]+)|(Ki|Mi|Gi|Ti|Pi|Ei|m|k|M|G|T|P|E)?)$"
)


def quantity(s) -> float | None:
    """A Kubernetes quantity ("64", "2500m", "16Gi") as a number, or None."""
    if s is None or s == "":
        return None
    m = _QUANTITY.match(str(s).strip())
    if not m:
        return None
    try:
        v = float(m.group(1))
    except ValueError:
        return None
    if m.group(2):
        return v * 10 ** int(m.group(2))
    return v * _SUFFIX[m.group(3) or ""]


def _trim(v: float) -> str:
    s = f"{v:.1f}"
    return s.removesuffix(".0")


def cores(v: float) -> str:
    return _trim(v)


def mem_size(v: float) -> str:
    if v == 0:
        return "0"
    units = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"]
    i = 0
    while v >= 1024 and i < len(units) - 1:
        v /= 1024
        i += 1
    return f"{_trim(v)} {units[i]}"


def _gauge(label: str, used: float, shown: str) -> dict:
    return {
        "label": label,
        "used": shown,
        "max": "",
        "of": "",
        "pct": 0,
        "level": "none",
        "_v": used,
    }


def _measure(g: dict, cap: float, shown: str, of: str) -> None:
    used = g["_v"]
    g["max"], g["of"] = shown, of
    if cap <= 0:
        pct = 100 if used > 0 else 0
    else:
        pct = int(used / cap * 100 + 0.5)
    if used > 0 and pct == 0:
        pct = 1  # something is running: show a sliver
    g["pct"] = min(pct, 100)
    g["level"] = "bad" if g["pct"] >= 90 else "warn" if g["pct"] >= 70 else "ok"


def site_gauges(offer: dict, in_use: dict | None) -> list[dict]:
    """CPU, memory, GPUs and sessions at one site, for the gauge macro.

    offer is the site's published offer (its "capacity", if it reports its
    nodes); in_use is the hub's inUse for the site (everyone's live sessions
    and the site's total limits)."""
    u = in_use or {}
    limits = u.get("limits") or {}
    cap = (offer or {}).get("capacity") or {}
    cpu_used = quantity(u.get("cpu")) or 0.0
    mem_used = quantity(u.get("memory")) or 0.0
    gpus_used = int(u.get("gpus") or 0)
    sessions = int(u.get("sessions") or 0)

    cpu = _gauge("CPU", cpu_used, cores(cpu_used))
    mem = _gauge("Memory", mem_used, mem_size(mem_used))
    gpu = _gauge("GPUs", gpus_used, str(gpus_used))
    ses = _gauge("Sessions", sessions, str(sessions))

    if (q := quantity(cap.get("cpu"))) is not None:
        _measure(cpu, q, cores(q), "nodes")
    if (q := quantity(cap.get("memory"))) is not None:
        _measure(mem, q, mem_size(q), "nodes")
    if (n := sum((cap.get("gpus") or {}).values())) > 0:
        _measure(gpu, n, str(n), "nodes")

    if not cpu["max"] and (q := quantity(limits.get("maxCPU"))) is not None:
        _measure(cpu, q, cores(q), "limit")
    if not mem["max"] and (q := quantity(limits.get("maxMemory"))) is not None:
        _measure(mem, q, mem_size(q), "limit")
    if not gpu["max"] and limits.get("maxGPUs") is not None:
        n = int(limits["maxGPUs"])
        _measure(gpu, n, str(n), "limit")
    if limits.get("maxSessions") is not None:
        n = int(limits["maxSessions"])
        _measure(ses, n, str(n), "limit")

    out = [cpu, mem, gpu, ses]
    for g in out:
        del g["_v"]
    return out


def nodes(offer: dict) -> dict | None:
    """What the site's Ready nodes hold, for people; None when not reported."""
    cap = (offer or {}).get("capacity")
    if not cap:
        return None
    cpu, mem = quantity(cap.get("cpu")), quantity(cap.get("memory"))
    return {
        "nodes": int(cap.get("nodes") or 0),
        "cpu": cores(cpu) if cpu is not None else cap.get("cpu", ""),
        "memory": mem_size(mem) if mem is not None else cap.get("memory", ""),
        "gpus": dict(sorted((cap.get("gpus") or {}).items())),
    }
