# Copyright Public Pool contributors
# SPDX-License-Identifier: Apache-2.0
"""Site gauges match the console's (engine/hub/console/gauges_test.go)."""

from public_pool.gauges import mem_size, nodes, quantity, site_gauges


def test_quantity():
    assert quantity("64") == 64
    assert quantity("2500m") == 2.5
    assert quantity("16Gi") == 16 * 2**30
    assert quantity("1e3") == 1000
    assert quantity("") is None and quantity("lots") is None
    assert mem_size(512 * 2**20) == "512 MiB" and mem_size(0) == "0"


def test_site_gauges():
    use = {"sessions": 3, "cpu": "6", "memory": "24Gi", "gpus": 1}
    offer = {
        "capacity": {
            "nodes": 2,
            "cpu": "64",
            "memory": "263849472Ki",
            "gpus": {"nvidia.com/gpu": 2},
        }
    }
    g = site_gauges(offer, {**use, "limits": {"maxSessions": 4, "maxCPU": "8"}})
    assert [
        (x["label"], x["used"], x["max"], x["of"], x["pct"], x["level"]) for x in g
    ] == [
        ("CPU", "6", "64", "nodes", 9, "ok"),
        ("Memory", "24 GiB", "251.6 GiB", "nodes", 10, "ok"),
        ("GPUs", "1", "2", "nodes", 50, "ok"),
        ("Sessions", "3", "4", "limit", 75, "warn"),
    ]
    # No nodes reported: the site's total limits where set, else no cap.
    g = site_gauges({}, {**use, "limits": {"maxCPU": "6", "maxGPUs": 2}})
    assert [(x["max"], x["of"], x["pct"], x["level"]) for x in g] == [
        ("6", "limit", 100, "bad"),
        ("", "", 0, "none"),
        ("2", "limit", 50, "ok"),
        ("", "", 0, "none"),
    ]
    # An older hub without inUse: zeros against the nodes.
    g = site_gauges(offer, None)
    assert g[0]["used"] == "0" and g[0]["pct"] == 0 and g[0]["level"] == "ok"
    # A sliver for a little use; full when over.
    g = site_gauges(
        {"capacity": {"cpu": "64", "gpus": {"g": 2}}}, {"cpu": "100m", "gpus": 3}
    )
    assert g[0]["pct"] == 1 and g[2]["pct"] == 100 and g[2]["level"] == "bad"
    assert nodes(offer)["memory"] == "251.6 GiB" and nodes({}) is None
