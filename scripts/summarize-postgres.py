"""Reduce a complete PHEBS-96 log on stdin into a CSV on stdout.

Use two local runs in opposite orders and two runs at each TLS delay.
Each elapsed sample is an observation, not a per-statement estimate.
"""
from collections import Counter, defaultdict
import csv
import json
import math
import re
import statistics
import sys


def require(ok, message):
    if not ok:
        raise ValueError(message)


profiles = Counter()
heads = set()
revisions = set()
samples = defaultdict(list)
run = None
stopped = 0


def put(work, metric, unit, value):
    require(math.isfinite(value) and value >= 0, f"invalid {profile} {work} {metric}")
    samples[(profile, work, metric, unit)].append(value)


def measure(checkpoint):
    revisions.add(tuple(checkpoint["revisions"]))
    put("checkpoint", "index", "bytes", checkpoint["index_bytes"])
    if "surrealkv_bytes" in checkpoint:
        put("checkpoint", "surrealkv", "bytes", checkpoint["surrealkv_bytes"])
    put("checkpoint", "builder", "ms", checkpoint["zoekt_child_ns"] / 1e6)
    for step, ns in checkpoint["sync_to_verified_ns"].items():
        put(step, "sync_to_verified", "ms", ns / 1e6)
    for group in ["samples", "publications"]:
        for item in checkpoint[group]:
            phase = item["phase"] + ("/publication" if group == "publications" else "")
            for field in ["attempts", "owner_pings", "periodic_pings", "returned_rows"]:
                put(phase, field, "count", item[field])
            # Earlier PHEBS-96 logs predate the transaction counters.
            if checkpoint["backend"] == "postgresql" and "begins" in item:
                for field in ["begins", "commits", "rollbacks"]:
                    put(phase, field, "count", item[field])
            for field in ["ns", "client_ns", "ping_ns"]:
                put(phase, field.removesuffix("_ns") if field != "ns" else "wall", "ms", item[field] / 1e6)


for line in sys.stdin:
    require("FAIL" not in line and "panic:" not in line, "failed run")
    if line.startswith("commit="):
        parts = dict(field.split("=", 1) for field in line.split())
        heads.add(parts["commit"])
        run = parts["first"]
        profiles[run] += 1
    elif line.startswith("pg_database_bytes="):
        profile = run if run.startswith("tls-") else "postgresql"
        put("checkpoint", "pg_database", "bytes", int(line.split("=")[1]))
    elif line.startswith("server stopped"):
        stopped += 1
    elif "checkpoint_json=" in line:
        data = json.loads(line.split("checkpoint_json=")[1])
        profile = run if run.startswith("tls-") else data["backend"]
        require(data["first"] == run, "wrong order")
        measure(data)
    elif "queue_json=" in line:
        data = json.loads(line.split("queue_json=")[1])
        profile = data["backend"]
        require(len(data["contended_enqueue_ns"]) == 32 and data["idle_claims"] == 12, "wrong load")
        require(len(data["jobs"]) == 100 and data["workers"] == 5, "wrong queue")
        put("drain", "throughput", "jobs/s", 100e9 / data["drain_ns"])
        for row in data["jobs"]:
            for field in ["queue_ns", "claim_ns"]:
                put("drain", field[:-3], "ms", row[field] / 1e6)
        for ns in data["contended_enqueue_ns"]:
            put("hot", "enqueue", "ms", ns / 1e6)
        for field in ["attempts", "pings", "hot_attempts", "hot_pings", "idle_attempts",
                      "idle_pings", "idle_periodic_pings", "pool_connections_after_load"]:
            if field in data:
                put("queue", field, "count", data[field])
    elif line.startswith("resource_json="):
        data = json.loads(line.split("=", 1)[1])
        profile = run if run.startswith("tls-") else data["backend"]
        workload = "queue" if data["workload"] == "TestOperatingQueue" else "checkpoint"
        for key, value in data.items():
            if key.endswith("_rss"):
                put(workload, key, "MiB", value / 1048576)
            elif key.endswith("_s"):
                put(workload, key, "s", value)
    elif "history_sample " in line:
        row = dict(v.split("=") for v in line.split("history_sample ")[1].split())
        profile = row["backend"]
        for key in ["idle_ns", "history_ns", "receipt_ns"]:
            put(row["size"], key[:-3], "ms", int(row[key]) / 1e6)
    elif "cancel_ns=" in line:
        profile = "postgresql"
        put("cancel", "wall", "ms", int(re.search(r"cancel_ns=(\d+)", line)[1]) / 1e6)

require(len(heads) == len(revisions) == 1 and stopped == 8, "incomplete or mixed runs")
require(profiles == Counter({"surrealkv": 1, "postgresql": 1, "tls-0": 2,
                             "tls-5": 2, "tls-20": 2}), "wrong run matrix")
for name in profiles:
    def expect(work, metric, unit, count):
        require(len(samples[name, work, metric, unit]) == count, f"wrong count for {name} {work} {metric}")

    expect("warm_search", "wall", "ms", 100)
    expect("checkpoint", "app_tree_cpu_s", "s", 2)
    for step in ("A", "B", "A-return", "forced", "unchanged"):
        expect(step, "sync_to_verified", "ms", 2)
        if step != "unchanged":
            expect(step + "/publication", "wall", "ms", 2)
    if name != "surrealkv":
        expect("select_one", "wall", "ms", 18)
        expect("checkpoint", "pg_database", "bytes", 2)
    if not name.startswith("tls-"):
        expect("drain", "queue", "ms", 200)
        expect("queue", "app_tree_cpu_s", "s", 2)
        expect("hot", "enqueue", "ms", 64)
        for size in ("10000", "100000"):
            for metric in ("idle", "history", "receipt"):
                expect(size, metric, "ms", 20)
require(len(samples["postgresql", "cancel", "wall", "ms"]) == 2, "missing cancellation")

writer = csv.writer(sys.stdout)
writer.writerow(["profile", "workload", "metric", "unit", "n", "median", "p95_nearest_rank", "min", "max"])
for key, values in sorted(samples.items()):
    values.sort()
    stats = [statistics.median(values), values[math.ceil(len(values) * 0.95) - 1], values[0], values[-1]]
    writer.writerow([*key, len(values), *(round(x, 6) for x in stats)])
