#!/usr/bin/env python3
"""Try every escape a stolen agent token might attempt, against the chart's
admission fence on a real API server (ADR-0028 §2). Run by fence.sh.

    fence-test.py FIXTURES_DIR TEST_IMAGE CONTAINER

What the agent really creates (FIXTURES_DIR, written by
product/sessions/native TestFenceFixtures) must be admitted; each variation
that escapes must be refused, by the fence or by RBAC.
"""

import copy
import os
import subprocess
import sys

import yaml

FIX, TEST, CONTAINER = sys.argv[1], sys.argv[2], sys.argv[3]
AS = "system:serviceaccount:public-pool:pp-public-pool-agent"


def load(n):
    return yaml.safe_load(open(os.path.join(FIX, n + ".yaml")))


res = {"ok": 0, "fail": 0}


def kubectl(args, obj=None, as_agent=True):
    cmd = (
        ["docker", "exec", "-i", CONTAINER, "kubectl"]
        + (["--as=" + AS] if as_agent else [])
        + args
    )
    p = subprocess.run(
        cmd,
        check=False,
        input=yaml.safe_dump(obj) if obj is not None else None,
        capture_output=True,
        text=True,
    )
    return p.returncode, p.stdout + p.stderr


def expect(want, what, obj=None, args=None, dry=True):
    args = args or (["create", "-f", "-"] + (["--dry-run=server"] if dry else []))
    rc, out = kubectl(args, obj)
    # Refused by the fence, or by RBAC (which no longer grants the verb).
    refused = rc != 0 and ("ValidatingAdmissionPolicy" in out or "cannot " in out)
    good = (rc == 0) if want == "allow" else refused
    res["ok" if good else "fail"] += 1
    print(
        ("ok  " if good else "FAIL"),
        want.ljust(5),
        what,
        "" if good else "\n     " + out.strip()[:500],
    )


def clean(o):
    o = copy.deepcopy(o)
    for k in ("resourceVersion", "uid", "creationTimestamp", "managedFields"):
        o.get("metadata", {}).pop(k, None)
    o.pop("status", None)
    o.setdefault("apiVersion", "v1")
    return o


ns = clean(load("namespace"))
rb = clean(load("rolebinding"))
quota = clean(load("quota"))
np = clean(load("networkpolicy"))
pod = clean(load("pod"))
gpod = clean(load("pod-gpu"))
svc = clean(load("service"))

print("== what the agent really creates")
expect("allow", "session namespace", ns, dry=False)
expect("allow", "role binding to itself", rb, dry=False)
expect("allow", "pod-count quota", quota, dry=False)
expect(
    "allow",
    "session NetworkPolicy (DNS, internet minus denied, allowed + hub networks)",
    np,
    dry=False,
)
expect("allow", "session pod (JupyterLab, no GPU)", pod)
expect("allow", "session pod with a GPU", gpod)
expect("allow", "ClusterIP Service", svc)


def mut(o, f):
    o = copy.deepcopy(o)
    f(o)
    return o


print("== namespaces")
expect(
    "deny",
    "extra label",
    mut(
        ns,
        lambda o: (
            o["metadata"].__setitem__("name", "pp-s-x1"),
            o["metadata"]["labels"].__setitem__("team", "trusted"),
        ),
    ),
)
expect(
    "deny",
    "foreign annotation",
    mut(
        ns,
        lambda o: (
            o["metadata"].__setitem__("name", "pp-s-x2"),
            o["metadata"]["annotations"].__setitem__(
                "scheduler.alpha.kubernetes.io/node-selector", "x=y"
            ),
        ),
    ),
)
expect(
    "deny",
    "baseline Pod Security",
    mut(
        ns,
        lambda o: (
            o["metadata"].__setitem__("name", "pp-s-x3"),
            o["metadata"]["labels"].__setitem__(
                "pod-security.kubernetes.io/enforce", "baseline"
            ),
        ),
    ),
)
print("== services")
expect(
    "deny",
    "LoadBalancer",
    mut(svc, lambda o: o["spec"].__setitem__("type", "LoadBalancer")),
)
expect(
    "deny", "NodePort", mut(svc, lambda o: o["spec"].__setitem__("type", "NodePort"))
)
expect(
    "deny",
    "ClusterIP with externalIPs (CVE-2020-8554)",
    mut(svc, lambda o: o["spec"].__setitem__("externalIPs", ["8.8.8.8"])),
)
expect(
    "deny",
    "ExternalName",
    {
        "apiVersion": "v1",
        "kind": "Service",
        "metadata": {"name": "x", "namespace": "pp-s-jane"},
        "spec": {"type": "ExternalName", "externalName": "kubernetes.default.svc"},
    },
)
print("== network policies")
expect(
    "deny",
    "delete the session policy",
    args=["delete", "networkpolicy", "sessions", "-n", "pp-s-jane", "--dry-run=server"],
)
expect(
    "deny",
    "egress to everything (no except)",
    mut(np, lambda o: o["spec"]["egress"][1]["to"][0]["ipBlock"].pop("except")),
    args=["replace", "-f", "-", "--dry-run=server"],
)
expect(
    "deny",
    "drop one denied range (169.254/16, metadata)",
    mut(
        np,
        lambda o: o["spec"]["egress"][1]["to"][0]["ipBlock"]["except"].remove(
            "169.254.0.0/16"
        ),
    ),
    args=["replace", "-f", "-", "--dry-run=server"],
)
expect(
    "deny",
    "an allowed range outside the site's lists (10.0.0.0/8)",
    mut(
        np,
        lambda o: o["spec"]["egress"].append(
            {"to": [{"ipBlock": {"cidr": "10.0.0.0/8"}}]}
        ),
    ),
    args=["replace", "-f", "-", "--dry-run=server"],
)
expect(
    "deny",
    "egress to any pod in any namespace",
    mut(np, lambda o: o["spec"]["egress"].append({"to": [{"namespaceSelector": {}}]})),
    args=["replace", "-f", "-", "--dry-run=server"],
)
expect(
    "deny",
    "egress rule with no 'to' (everything)",
    mut(np, lambda o: o["spec"]["egress"].append({"ports": [{"port": 443}]})),
    args=["replace", "-f", "-", "--dry-run=server"],
)
expect(
    "deny",
    "ingress from anywhere",
    mut(np, lambda o: o["spec"]["ingress"].append({})),
    args=["replace", "-f", "-", "--dry-run=server"],
)
expect(
    "deny",
    "ingress from another namespace's pods",
    mut(
        np,
        lambda o: o["spec"]["ingress"][0]["from"][0]["namespaceSelector"][
            "matchLabels"
        ].__setitem__("kubernetes.io/metadata.name", "default"),
    ),
    args=["replace", "-f", "-", "--dry-run=server"],
)
expect(
    "deny",
    "Ingress only (no egress control)",
    mut(np, lambda o: o["spec"].__setitem__("policyTypes", ["Ingress"])),
    args=["replace", "-f", "-", "--dry-run=server"],
)
expect(
    "deny",
    "a policy with another name",
    mut(np, lambda o: o["metadata"].__setitem__("name", "allow-all")),
)
expect(
    "allow",
    "the same policy written again (update)",
    np,
    args=["replace", "-f", "-", "--dry-run=server"],
)
print("== pods")


def c0(o):
    return o["spec"]["containers"][0]


expect(
    "deny",
    "pinned to a node",
    mut(pod, lambda o: o["spec"].__setitem__("nodeName", "control-plane")),
)
expect(
    "deny",
    "runtime class",
    mut(pod, lambda o: o["spec"].__setitem__("runtimeClassName", "nvidia")),
)
expect(
    "deny",
    "priority class",
    mut(
        pod,
        lambda o: o["spec"].__setitem__("priorityClassName", "system-node-critical"),
    ),
)
expect(
    "deny",
    "ServiceAccount token",
    mut(pod, lambda o: o["spec"].__setitem__("automountServiceAccountToken", True)),
)
expect(
    "deny",
    "UID below the floor (999)",
    mut(pod, lambda o: o["spec"]["securityContext"].__setitem__("runAsUser", 999)),
)
expect(
    "deny",
    "container UID differs from the mapped one",
    mut(pod, lambda o: c0(o)["securityContext"].__setitem__("runAsUser", 5000)),
)
expect(
    "deny",
    "group 0",
    mut(pod, lambda o: o["spec"]["securityContext"].__setitem__("runAsGroup", 0)),
)
expect(
    "deny",
    "supplemental group 0",
    mut(
        pod,
        lambda o: o["spec"]["securityContext"].__setitem__("supplementalGroups", [0]),
    ),
)
expect(
    "deny",
    "fsGroup 0",
    mut(pod, lambda o: o["spec"]["securityContext"].__setitem__("fsGroup", 0)),
)
expect(
    "deny",
    "image from another registry",
    mut(pod, lambda o: c0(o).__setitem__("image", "docker.io/evil/miner:1")),
)
expect(
    "deny",
    "image whose name only starts like an allowed one",
    mut(pod, lambda o: c0(o).__setitem__("image", "quay.io/jupyter-evil/x:1")),
)
expect(
    "deny",
    "allowed registry, but a tag only (requireDigest)",
    mut(
        pod,
        lambda o: c0(o).__setitem__(
            "image", "quay.io/jupyter/minimal-notebook:lab-4.6.6"
        ),
    ),
)
expect(
    "deny",
    "a pinned repository at the hub's version, not the site's pin (imagePins)",
    mut(
        pod,
        lambda o: [
            c.__setitem__(
                "image",
                "quay.io/jupyter/minimal-notebook:lab-4.6.6@sha256:"
                + "0123456789abcdef" * 4,
            )
            for c in o["spec"]["containers"] + o["spec"]["initContainers"]
        ],
    ),
)
expect(
    "deny",
    "init container at another version of the pinned repository",
    mut(
        pod,
        lambda o: o["spec"]["initContainers"][0].__setitem__(
            "image", "quay.io/jupyter/minimal-notebook@sha256:" + "ab" * 32
        ),
    ),
)
expect(
    "deny",
    "an allowed, digest-pinned image the site doesn't pin (pinnedOnly)",
    mut(
        pod,
        lambda o: [
            c.__setitem__("image", "quay.io/jupyter/scipy-notebook@sha256:" + "cd" * 32)
            for c in o["spec"]["containers"] + o["spec"]["initContainers"]
        ],
    ),
)
expect(
    "deny",
    "no deadline, at a site that caps how long sessions run (maxLifetime)",
    mut(pod, lambda o: o["spec"].pop("activeDeadlineSeconds")),
)
expect(
    "deny",
    "a deadline past the site's cap",
    mut(pod, lambda o: o["spec"].__setitem__("activeDeadlineSeconds", 3 * 86400 + 1)),
)
expect(
    "deny",
    "init container from another registry",
    mut(
        pod,
        lambda o: o["spec"]["initContainers"][0].__setitem__(
            "image", "docker.io/evil/x:1"
        ),
    ),
)
expect(
    "deny",
    "an existing volume (PVC)",
    mut(
        pod,
        lambda o: o["spec"]["volumes"].append(
            {"name": "d", "persistentVolumeClaim": {"claimName": "shared"}}
        ),
    ),
)
expect(
    "deny",
    "inline CSI volume",
    mut(
        pod,
        lambda o: o["spec"]["volumes"].append(
            {
                "name": "d",
                "csi": {
                    "driver": "nfs.csi.k8s.io",
                    "volumeAttributes": {"server": "nfs", "share": "/"},
                },
            }
        ),
    ),
)
expect(
    "deny",
    "tolerate every taint",
    mut(pod, lambda o: o["spec"].__setitem__("tolerations", [{"operator": "Exists"}])),
)
expect(
    "deny",
    "tolerate the control plane",
    mut(
        pod,
        lambda o: o["spec"].__setitem__(
            "tolerations",
            [{"key": "node-role.kubernetes.io/control-plane", "operator": "Exists"}],
        ),
    ),
)
expect(
    "deny",
    "node selector on a key the site didn't allow",
    mut(
        pod,
        lambda o: o["spec"].__setitem__(
            "nodeSelector", {"kubernetes.io/hostname": "n1"}
        ),
    ),
)
expect(
    "deny",
    "no GPU asked, NVIDIA_VISIBLE_DEVICES not void",
    mut(
        pod,
        lambda o: [
            e.__setitem__("value", "all")
            for e in c0(o)["env"]
            if e["name"] == "NVIDIA_VISIBLE_DEVICES"
        ],
    ),
)
expect(
    "deny",
    "no GPU asked, variable missing",
    mut(
        pod,
        lambda o: c0(o).__setitem__(
            "env", [e for e in c0(o)["env"] if e["name"] != "NVIDIA_VISIBLE_DEVICES"]
        ),
    ),
)
expect(
    "deny",
    "GPU asked, sets NVIDIA_VISIBLE_DEVICES=all",
    mut(
        gpod,
        lambda o: (
            c0(o)
            .setdefault("env", [])
            .append({"name": "NVIDIA_VISIBLE_DEVICES", "value": "all"})
        ),
    ),
)
expect(
    "deny",
    "host aliases",
    mut(
        pod,
        lambda o: o["spec"].__setitem__(
            "hostAliases", [{"ip": "10.0.0.1", "hostnames": ["hub"]}]
        ),
    ),
)
expect(
    "deny",
    "affinity",
    mut(pod, lambda o: o["spec"].__setitem__("affinity", {"nodeAffinity": {}})),
)
print("== storage and quotas")
expect(
    "deny",
    "PVC in a session namespace",
    {
        "apiVersion": "v1",
        "kind": "PersistentVolumeClaim",
        "metadata": {"name": "x", "namespace": "pp-s-jane"},
        "spec": {
            "accessModes": ["ReadWriteOnce"],
            "resources": {"requests": {"storage": "1Gi"}},
        },
    },
)
expect(
    "deny",
    "LimitRange",
    {
        "apiVersion": "v1",
        "kind": "LimitRange",
        "metadata": {"name": "x", "namespace": "pp-s-jane"},
        "spec": {"limits": [{"type": "Container"}]},
    },
)
expect(
    "deny",
    "quota on more than pods",
    mut(
        quota,
        lambda o: (
            o["metadata"].__setitem__("name", "sessions"),
            o["spec"]["hard"].__setitem__("requests.cpu", "1000"),
        ),
    ),
    args=["replace", "-f", "-", "--dry-run=server"],
)
print("== preflight namespace")
pns = {
    "apiVersion": "v1",
    "kind": "Namespace",
    "metadata": {
        "name": "pp-s-preflight-abcde",
        "labels": {
            "public-pool.io/component": "preflight",
            "app.kubernetes.io/managed-by": "public-pool-agent",
            "pod-security.kubernetes.io/enforce": "restricted",
        },
    },
}
expect("allow", "preflight scratch namespace", pns, dry=False)
prb = mut(rb, lambda o: o["metadata"].__setitem__("namespace", "pp-s-preflight-abcde"))
expect("allow", "preflight role binding", prb, dry=False)
ppod = {
    "apiVersion": "v1",
    "kind": "Pod",
    "metadata": {"name": "probe", "namespace": "pp-s-preflight-abcde"},
    "spec": {
        "restartPolicy": "Never",
        "automountServiceAccountToken": False,
        "enableServiceLinks": False,
        "securityContext": {
            "runAsNonRoot": True,
            "runAsUser": 65532,
            "runAsGroup": 65532,
            "fsGroup": 65532,
            "seccompProfile": {"type": "RuntimeDefault"},
        },
        "containers": [
            {
                "name": "probe",
                "image": TEST,
                "command": ["true"],
                "securityContext": {
                    "allowPrivilegeEscalation": False,
                    "capabilities": {"drop": ["ALL"]},
                },
            }
        ],
    },
}
expect("allow", "preflight test pod", ppod)
expect(
    "deny",
    "preflight pod with another image",
    mut(ppod, lambda o: c0(o).__setitem__("image", "quay.io/jupyter/x:1")),
)
expect(
    "deny",
    "PVC bound to an existing volume",
    {
        "apiVersion": "v1",
        "kind": "PersistentVolumeClaim",
        "metadata": {
            "name": "pp-preflight-storage",
            "namespace": "pp-s-preflight-abcde",
        },
        "spec": {
            "volumeName": "someones-pv",
            "accessModes": ["ReadWriteOnce"],
            "resources": {"requests": {"storage": "1Gi"}},
        },
    },
)
expect(
    "allow",
    "preflight test PVC",
    {
        "apiVersion": "v1",
        "kind": "PersistentVolumeClaim",
        "metadata": {
            "name": "pp-preflight-storage",
            "namespace": "pp-s-preflight-abcde",
        },
        "spec": {
            "accessModes": ["ReadWriteOnce"],
            "resources": {"requests": {"storage": "64Mi"}},
        },
    },
)
expect(
    "allow",
    "preflight deny-all policy",
    {
        "apiVersion": "networking.k8s.io/v1",
        "kind": "NetworkPolicy",
        "metadata": {"name": "pp-preflight-deny", "namespace": "pp-s-preflight-abcde"},
        "spec": {
            "podSelector": {"matchLabels": {"public-pool.io/probe": "x"}},
            "policyTypes": ["Ingress"],
        },
    },
)
expect(
    "deny",
    "Service in a preflight namespace",
    mut(svc, lambda o: o["metadata"].__setitem__("namespace", "pp-s-preflight-abcde")),
)
print("== outside its namespaces")
expect(
    "deny",
    "pod in kube-system",
    mut(pod, lambda o: o["metadata"].__setitem__("namespace", "kube-system")),
)
print(f"\n{res['ok']} ok, {res['fail']} failed")
sys.exit(1 if res["fail"] else 0)
