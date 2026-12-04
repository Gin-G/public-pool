#!/usr/bin/env python3
"""Check that every API operation is explicitly authorized (ADR-0012, authz matrix).

Fails if any operation in engine/api/openapi.yaml or product/api/openapi.yaml:
  - has no operationId, no security requirement, no x-public-pool-roles,
    or no x-public-pool-listener;
  - allows `anonymous` without being on the allowlist below;
  - is on a listener that doesn't match its roles (agents only on `agent`,
    users only on `public`, hub-internal only on `internal`);
  - lets a site agent call a product (user) operation;
  - disagrees with docs/security/authz-matrix.md, or is missing from it
    (and every matrix row must exist in the spec).

Usage: check-api-authz.py [repo_root]
"""

import pathlib
import re
import sys

import yaml

ROOT = pathlib.Path(sys.argv[1] if len(sys.argv) > 1 else ".")
SPECS = {
    "engine": ROOT / "engine/api/openapi.yaml",
    "product": ROOT / "product/api/openapi.yaml",
}
MATRIX = ROOT / "docs/security/authz-matrix.md"
MATRIX_SECTIONS = {"engine": "## Engine API", "product": "## Product API"}
ROLE_COLUMNS = [
    "anonymous",
    "researcher",
    "site-admin",
    "pool-operator",
    "site-agent",
    "hub-internal",
]
USER_ROLES = {"researcher", "site-admin", "pool-operator"}
LISTENERS = {"public", "agent", "internal"}
# Operations that may be called without a user or site login. The enrollment
# operations are authenticated by the enrolling keypair itself (DPoP).
ANONYMOUS_ALLOWED = {
    "login",
    "authCallback",
    "getSigningKeys",
    "startDeviceEnrollment",
    "getDeviceEnrollment",
    "requestLocalEnrollment",
    "getEnrollmentStatus",
}
METHODS = {"get", "put", "post", "delete", "patch", "head", "options"}

errors = []


def err(api, op, msg):
    errors.append(f"{api}:{op}: {msg}")


def load_matrix():
    text = MATRIX.read_text()
    out = {}
    for api, heading in MATRIX_SECTIONS.items():
        start = text.index(heading)
        nxt = text.find("\n## ", start + 1)
        section = text[start : nxt if nxt != -1 else None]
        rows = {}
        for line in section.splitlines():
            m = re.match(r"^\|\s*`([A-Za-z]+)`\s*\|(.*)\|\s*$", line)
            if not m:
                continue
            cells = [c.strip() for c in m.group(2).split("|")]
            allowed = {
                role
                for role, cell in zip(ROLE_COLUMNS, cells)
                if cell and not cell.startswith("✗") and cell not in {"—", "-"}
            }
            rows[m.group(1)] = allowed
        out[api] = rows
    return out


def normalize(roles):
    # "anonymous" allowed means everyone may call it; compare on that alone.
    return {"anonymous"} if "anonymous" in roles else set(roles)


def main():
    matrix = load_matrix()
    for api, path in SPECS.items():
        spec = yaml.safe_load(path.read_text())
        global_security = spec.get("security")
        seen = set()
        for route, item in spec.get("paths", {}).items():
            for method, op in item.items():
                if method not in METHODS:
                    continue
                oid = op.get("operationId")
                if not oid:
                    err(api, f"{method.upper()} {route}", "missing operationId")
                    continue
                seen.add(oid)
                if "security" not in op and not global_security:
                    err(api, oid, "no security requirement (operation or global)")
                roles_decl = op.get("x-public-pool-roles") or []
                roles = {r.get("role") for r in roles_decl}
                if not roles:
                    err(
                        api,
                        oid,
                        "missing x-public-pool-roles (default deny means it is unusable)",
                    )
                    continue
                listeners = set(op.get("x-public-pool-listener") or [])
                if not listeners:
                    err(api, oid, "missing x-public-pool-listener")
                if listeners - LISTENERS:
                    err(
                        api, oid, f"unknown listener(s) {sorted(listeners - LISTENERS)}"
                    )
                if "anonymous" in roles and oid not in ANONYMOUS_ALLOWED:
                    err(api, oid, "anonymous access is not on the allowlist")
                if "site-agent" in roles and "agent" not in listeners:
                    err(api, oid, "site-agent role but not on the agent listener")
                if roles & USER_ROLES and "public" not in listeners:
                    err(api, oid, "user role but not on the public listener")
                if "hub-internal" in roles and "internal" not in listeners:
                    err(api, oid, "hub-internal role but not on the internal listener")
                if (
                    "internal" in listeners
                    and roles - {"hub-internal"}
                    and listeners == {"internal"}
                ):
                    err(api, oid, "internal-only listener but non-internal roles")
                if "agent" in listeners and roles & {"researcher"}:
                    err(api, oid, "researcher role on the agent listener")
                if api == "product" and "site-agent" in roles:
                    err(
                        api, oid, "site agents may never call product (user) operations"
                    )
                if oid not in matrix[api]:
                    err(api, oid, "no row in docs/security/authz-matrix.md")
                elif normalize(matrix[api][oid]) != normalize(roles):
                    err(
                        api,
                        oid,
                        f"roles differ: spec {sorted(normalize(roles))} vs matrix {sorted(normalize(matrix[api][oid]))}",
                    )
        for oid in sorted(set(matrix[api]) - seen):
            err(api, oid, "row in authz-matrix.md but no such operation in the spec")

    if errors:
        print("API authorization check FAILED:")
        for e in errors:
            print("  -", e)
        return 1
    print("API authorization check passed.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
