#!/usr/bin/env python3
"""Try every record a stolen hub token might write, against the chart's
sessions DNS records fence on a real API server (ADR-0029 §6). Run by
dns-fence.sh, with dns-values.yaml rendered on single-node.yaml.

    dns-fence-test.py CONTAINER RUNTIME

The record the hub writes must be admitted; each variation must be refused,
by the fence or by RBAC.
"""

import copy
import subprocess
import sys

import yaml

CONTAINER, RUNTIME = sys.argv[1], sys.argv[2]
AS = "system:serviceaccount:public-pool:rp-public-pool-hub"
NS = "public-pool"
DOMAIN = "home.example.org"
res = {"ok": 0, "fail": 0}


def kubectl(args, obj=None, as_hub=True):
    cmd = (
        [RUNTIME, "exec", "-i", CONTAINER, "kubectl"]
        + (["--as=" + AS] if as_hub else [])
        + args
    )
    p = subprocess.run(
        cmd,
        check=False,
        capture_output=True,
        text=True,
        input=yaml.safe_dump(obj) if obj is not None else None,
    )
    return p.returncode, p.stdout + p.stderr


def expect(want, what, obj=None, args=None):
    args = args or ["create", "--dry-run=server", "-f", "-"]
    rc, out = kubectl(args, obj)
    refused = rc != 0 and ("ValidatingAdmissionPolicy" in out or "cannot " in out)
    good = (rc == 0) if want == "allow" else refused
    res["ok" if good else "fail"] += 1
    print(
        "ok  " if good else "FAIL",
        want.ljust(5),
        what,
        "" if good else "\n     " + out.strip()[:500],
    )


def record(site="alpha"):
    return {
        "apiVersion": "externaldns.k8s.io/v1alpha1",
        "kind": "DNSEndpoint",
        "metadata": {
            "name": "rp-public-pool-hub-sessions-" + site,
            "namespace": NS,
            "labels": {
                "public-pool.io/sessions-record": site,
                "app.kubernetes.io/managed-by": "public-pool-hub",
            },
        },
        "spec": {
            "endpoints": [
                {
                    "dnsName": f"pool-sessions-{site}.{DOMAIN}",
                    "recordType": "CNAME",
                    "targets": ["pool." + DOMAIN],
                    "recordTTL": 300,
                    "providerSpecific": [
                        {
                            "name": "external-dns.alpha.kubernetes.io/cloudflare-proxied",
                            "value": "true",
                        }
                    ],
                }
            ]
        },
    }


def variant(what, fn):
    o = copy.deepcopy(record())
    fn(o)
    expect("deny", what, o)


def ep(o):
    return o["spec"]["endpoints"][0]


expect("allow", "the record the hub writes", record())

variant("the hub's own host", lambda o: ep(o).update(dnsName="pool." + DOMAIN))
variant("the agents' host", lambda o: ep(o).update(dnsName="pool-agents." + DOMAIN))
variant(
    "another site's host than its label",
    lambda o: ep(o).update(dnsName="pool-sessions-beta." + DOMAIN),
)
variant("a wildcard", lambda o: ep(o).update(dnsName="*." + DOMAIN))
variant(
    "a name under the site's host",
    lambda o: ep(o).update(dnsName="x.pool-sessions-alpha." + DOMAIN),
)
variant(
    "another zone", lambda o: ep(o).update(dnsName="pool-sessions-alpha.example.com")
)
variant(
    "a trailing dot", lambda o: ep(o).update(dnsName=f"pool-sessions-alpha.{DOMAIN}.")
)
variant("pointed elsewhere", lambda o: ep(o).update(targets=["attacker.example.com"]))
variant("a second target", lambda o: ep(o)["targets"].append("attacker.example.com"))
variant("an A record", lambda o: ep(o).update(recordType="A", targets=["203.0.113.7"]))
variant(
    "a TXT record (ExternalDNS ownership)",
    lambda o: ep(o).update(recordType="TXT", targets=["heritage=external-dns"]),
)
variant(
    "an NS delegation",
    lambda o: ep(o).update(recordType="NS", targets=["ns.attacker.example.com"]),
)
variant("a different TTL", lambda o: ep(o).update(recordTTL=1))
variant("no TTL", lambda o: ep(o).pop("recordTTL"))
variant("not proxied", lambda o: ep(o).update(providerSpecific=[]))
variant(
    "another provider setting",
    lambda o: ep(o)["providerSpecific"].append({"name": "aws/weight", "value": "1"}),
)
variant("a set identifier", lambda o: ep(o).update(setIdentifier="x"))
variant(
    "endpoint labels (ExternalDNS owner)",
    lambda o: ep(o).update(labels={"owner": "someone-else"}),
)
variant(
    "two endpoints",
    lambda o: o["spec"]["endpoints"].append(dict(ep(o), dnsName="pool." + DOMAIN)),
)
variant("no endpoints", lambda o: o["spec"].update(endpoints=[]))
variant(
    "a name not its label's",
    lambda o: o["metadata"].update(name="rp-public-pool-hub-sessions-beta"),
)
variant("someone else's name", lambda o: o["metadata"].update(name="hub-host"))
variant(
    "no site label",
    lambda o: o["metadata"]["labels"].pop("public-pool.io/sessions-record"),
)
variant(
    "a site with a dot (a name one level deeper)",
    lambda o: (
        o["metadata"]["labels"].update({"public-pool.io/sessions-record": "x.pool"}),
        o["metadata"].update(name="rp-public-pool-hub-sessions-x.pool"),
        ep(o).update(dnsName="pool-sessions-x.pool." + DOMAIN),
    ),
)
variant("another namespace (RBAC)", lambda o: o["metadata"].update(namespace="default"))

# Records the hub doesn't own: never changed or deleted.
theirs = copy.deepcopy(record())
theirs["metadata"] = {"name": "theirs", "namespace": NS}
ep(theirs).update(dnsName="pool." + DOMAIN)
rc, out = kubectl(["create", "-f", "-"], theirs, as_hub=False)
assert rc == 0, out
expect(
    "deny",
    "delete someone else's record",
    args=["delete", "dnsendpoint", "theirs", "-n", NS, "--dry-run=server"],
)
expect(
    "deny",
    "relabel someone else's record as a site's",
    args=[
        "label",
        "dnsendpoint",
        "theirs",
        "-n",
        NS,
        "public-pool.io/sessions-record=theirs",
        "--dry-run=server",
    ],
)
expect(
    "deny",
    "point someone else's record elsewhere",
    args=[
        "patch",
        "dnsendpoint",
        "theirs",
        "-n",
        NS,
        "--type=json",
        "--dry-run=server",
        "-p",
        '[{"op":"replace","path":"/spec/endpoints/0/targets","value":["attacker.example.com"]}]',
    ],
)
kubectl(["delete", "dnsendpoint", "theirs", "-n", NS], as_hub=False)

print(f"dns-fence-test: {res['ok']} ok, {res['fail']} failed")
sys.exit(1 if res["fail"] else 0)
