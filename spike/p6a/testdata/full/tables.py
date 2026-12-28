"""Convert independently checked summary.json files into three small tables."""

import csv
import json
from pathlib import Path

probes = []
stages = []
resources = []
for mode in ("continuous", "restart"):
    for layout in ("direct", "remote"):
        run = layout + "-" + mode
        data = json.loads(Path(run, "summary.json").read_text())
        r = data["resources"]
        for host, m in r.items():
            resources.append(
                {
                    "mode": mode,
                    "layout": layout,
                    "scope": host,
                    "cpu_s": m["cpu_s"],
                    "peak_bytes": m["memory_peak"],
                    "disk_bytes": m["disk_bytes"] if host != "coordinator" else 0,
                    "disk_peak_sample_bytes": max(
                        m["disk_sampled_peak"], r["coordinator"]["disk_sampled_peak"]
                    )
                    if host == "native" and layout == "remote"
                    else 0
                    if host == "coordinator"
                    else m["disk_sampled_peak"],
                }
            )
        resources.append(
            {
                "mode": mode,
                "layout": layout,
                "scope": "sum",
                "cpu_s": round(sum(a["cpu_s"] for a in r.values()), 3),
                "peak_bytes": sum(a["memory_peak"] for a in r.values()),
                "disk_bytes": sum(
                    a["disk_bytes"] for k, a in r.items() if k != "coordinator"
                ),
                "disk_peak_sample_bytes": sum(
                    a["disk_peak_sample_bytes"]
                    for a in resources
                    if a["mode"] == mode and a["layout"] == layout
                ),
            }
        )
        prev = {}
        for row in data["epochs"]:
            tag = {
                "mode": mode,
                "layout": layout,
                "epoch": row["epoch"],
                "commit": row["commit"],
            }
            for lane, stats in row.get("probes", row["native_probes"]).items():
                times = stats["counts"]
                probes.append(
                    {
                        **tag,
                        "lane": lane,
                        **{
                            k: stats[k]
                            for k in (
                                "total",
                                "failures",
                                "p95_ms",
                                "hit_p95_ms",
                                "completed_per_s",
                                "hits_per_s",
                                "first_current_s",
                                "end_s",
                            )
                        },
                        **{
                            k: times.get(k, 0)
                            for k in (
                                "previous",
                                "current",
                                "warming",
                                "empty",
                                "http_error",
                                "request_error",
                            )
                        },
                    }
                )
                assert (
                    sum(
                        probes[-1][k]
                        for k in (
                            "previous",
                            "current",
                            "warming",
                            "empty",
                            "http_error",
                            "request_error",
                        )
                    )
                    == stats["total"]
                )
            common = {
                **tag,
                **{
                    k: row[k]
                    for k in (
                        "import_s",
                        "native_index_s",
                        "evidence_s",
                        "catalog_s",
                        "direct_bytes",
                        "direct_same_inode_bytes",
                        "direct_new_bytes",
                    )
                },
            }
            if "remote" not in row:
                stages.append({**common, "owner": "dave"})
                continue
            m = row["remote"]
            common.update(
                {
                    k: m[k]
                    for k in (
                        "Census",
                        "Prepared",
                        "Published",
                        "Bound",
                        "Recovery",
                        "Restore",
                        "Final",
                        "Manifest",
                        "Root",
                    )
                }
            )
            common["largest_bucket"] = max(m["Buckets"])
            for node in m["Nodes"]:
                owner = node["Host"]
                stages.append(
                    {
                        **common,
                        "owner": owner,
                        **{
                            k: node[k]
                            for k in (
                                "Transfer",
                                "Build",
                                "Verify",
                                "Admission",
                                "Queue",
                                "Wall",
                                "Input",
                                "Built",
                                "Reused",
                            )
                        },
                        "worker_restore_s": node["Restore"],
                        "tls_bytes": node["Wire"] - prev.get(owner, 0),
                    }
                )
                if mode == "continuous":
                    prev[owner] = node["Wire"]
for name, rows in (("probes", probes), ("stages", stages), ("resources", resources)):
    with open(name + ".csv", "w", newline="") as f:
        writer = csv.DictWriter(
            f,
            fieldnames=list(dict.fromkeys(k for r in rows for k in r)),
            lineterminator="\n",
        )
        writer.writeheader()
        writer.writerows(rows)
