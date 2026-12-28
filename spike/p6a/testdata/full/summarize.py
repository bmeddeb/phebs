"""Recheck retained identities and results, then report each clock separately."""

import collections
import hashlib
import json
import math
import sys
from pathlib import Path

commits = [
    "d84f49c0ea97f9c5d6ab6fcd796c1ae4253616a9",
    "c11484fd6a566601cff0020ef795cf5553e2e730",
    "67758255e398db5dc0e32804fc4b4828280091d7",
]


def read(path):
    return json.loads(path.read_text())


def p95(rows):
    return round(
        sorted(r["duration_seconds"] for r in rows)[math.ceil(len(rows) * 0.95) - 1]
        * 1000,
        3,
    )


def stats(path, epoch, mode):
    rows = [json.loads(line) for line in path.read_text().splitlines()]
    out = {}
    for name in ("root", "changed", "unchanged", "service", "all"):
        lane = [r for r in rows if name == "all" or r["name"] == name]
        by = dict(collections.Counter(r["outcome"] for r in lane))
        assert not set(by).intersection(["invalid", "unexpected_commit"])
        prev = by.get("previous", 0)
        cur = by.get("current", 0)
        good = [r for r in lane if r["outcome"] in ("current", "previous")]
        end = max(r["start_seconds"] + r["duration_seconds"] for r in lane)
        for r in good:
            prior = int(r["outcome"] == "previous")
            assert not prior or epoch > 1
            assert (
                r["returned_commit"] == commits[epoch - 1 - prior]
                and r["http_status"] == 200
            )
        assert cur, (str(path), name, by)
        first = min(
            r["start_seconds"] + r["duration_seconds"]
            for r in good
            if r["outcome"] == "current"
        )
        out[name] = {
            "counts": by,
            "total": len(lane),
            "failures": len(lane) - prev - cur,
            "p95_ms": p95(lane),
            "completed_per_s": round(len(lane) / end, 4),
            "hits_per_s": round(len(good) / end, 4),
            "hit_p95_ms": p95(good),
            "first_current_s": round(first, 3),
            "end_s": round(end, 3),
        }
    return out


def resource(directory, label):
    assert (directory / (label + "-exit")).read_text().strip() == "0"
    values = {}
    for row in (directory / (label + "-resources")).read_text().splitlines():
        p = row.split()
        if len(p) == 2 and p[0] in ("usage_usec", "peak", "oom", "oom_kill"):
            values[p[0]] = int(p[1])
        elif len(p) == 2 and p[0].isdigit():
            values["disk_bytes"] = int(p[0])
    series = [
        list(map(int, line.split()))
        for line in (directory / (label + "-series")).read_text().splitlines()
    ]
    assert (
        min(x[1] for x in series) > 20 * 2**30
        and values["oom_kill"] == values["oom"] == 0
    )
    return {
        "cpu_s": round(values["usage_usec"] / 1e6, 3),
        "memory_peak": values["peak"],
        "disk_bytes": values["disk_bytes"],
        "disk_sampled_peak": max(x[4] for x in series),
    }


def load_checkpoint(path, root):
    def fetch(key):
        raw = (path / (key + ".json")).read_bytes()
        assert len(raw) <= 32768 and hashlib.sha256(raw).hexdigest() == key
        return json.loads(raw)

    h = fetch(root)
    receipts = {}
    for key in h["Pages"]:
        page = fetch(key)
        for i, owner in enumerate(page["Receipts"]):
            for r in owner or []:
                assert r["Bucket"] % 2 == i and r["ID"] not in receipts
                assert (
                    r["Commit"] == h["Plan"]["Commit"]
                    and r["Policy"] == h["Plan"]["Policy"]
                )
                receipts[r["ID"]] = r
    assert len(h["Pages"]) == 6 and sorted(receipts) == list(
        range(89 + h["Plan"]["Epoch"])
    )
    return receipts


def summarize(run):
    folder = Path(run)
    is_remote = run.startswith("remote")
    mode = run.split("-")[1]
    result = read(folder / "result.json")
    assert result["regular_files"] == 2031604 and result["services"] == 10000
    assert not result.get("failure") and len(result["epochs"]) == 3
    assert result["runtime_commit"] == Path("identity/commit").read_text().strip()
    snapshots = [
        json.loads(line)
        for line in (folder / "direct-shards.jsonl").read_text().splitlines()
    ]
    resources = {"native": resource(folder, "native")}
    if is_remote:
        resources["coordinator"] = resource(folder, "coord")
        for host in ("mia", "rose"):
            resources[host] = resource(folder / host, "worker")
        assert "fault build entered" in (folder / "mia/worker.log").read_text()
        assert (folder / "coord.log").read_text().count(
            "for four candidates, both owners"
        ) == 3
    epochs = []
    prior = set()
    old = {}
    for i, ref in enumerate(result["epochs"]):
        n = i + 1
        m = read(folder / f"work/ready-{n}.json")
        assert m["epoch"] == n and m["commit"] == ref["commit"] == commits[i]
        assert (
            m["current_count"]
            == m["service_count"]
            == ref["live_service_count"]
            == 10000
        )
        assert (
            m["renamed"] == ["svc.load-05000", "svc.load-05000-b", "svc.load-05000"][i]
        )
        at = m["at_ns"]
        files = next(paths for ns, paths in reversed(snapshots) if ns <= at)
        direct = {
            tuple(v)
            for k, v in files.items()
            if k.startswith("work/data/index/phebs-whole-")
        }
        assert len(direct) == 89 + i, (n, len(direct))
        row = {
            "epoch": n,
            "commit": commits[i],
            "renamed": m["renamed"],
            "current": m["current_count"],
            "import_s": ref["import_seconds"],
            "native_index_s": ref["index_seconds"],
            "evidence_s": m["evidence_seconds"],
            "catalog_s": m["catalog_seconds"],
            "native_declared_search_s": m["search_seconds"],
            "native_elapsed_s": ref["converge_seconds"],
            "native_data": ref["data_root_bytes"],
            "direct_bytes": sum(t[1] for t in direct),
            "direct_same_inode_bytes": sum(t[1] for t in direct & prior),
            "direct_new_bytes": sum(t[1] for t in direct - prior),
            "native_probes": stats(folder / f"work/monitor-{n}.jsonl", n, mode),
        }
        prior = direct
        if is_remote:
            p = folder / "partition"
            x = read(p / f"metric-{n}.json")
            assert (
                x["Commit"] == m["commit"]
                and x["Paths"] == 2031604
                and x["Source"] == m["source_generation"]
            )
            assert x["Services"] == x["Current"] == 10000
            rc = load_checkpoint(p / f"checkpoint-{n}", x["Root"])
            for sid, r in old.items():
                assert (
                    rc[sid]["Digest"] == r["Digest"]
                    and rc[sid]["Reused"] == r["Bytes"]
                    and rc[sid]["Metadata"] != r["Metadata"]
                )
            old = rc
            assert sum(a["Input"] for a in x["Nodes"]) == [387379218, 4770, 4770][i]
            row.update(remote=x, probes=stats(p / f"monitor-{n}.jsonl", n, mode))
            sets = [read(p / f"results-{n}.json")]
            if n == 3:
                assert x["Recovery"] > 0
                sets.append(read(p / "recovered-3.json"))
            for got in sets:
                assert len(got) == len(m["cases"]) == 10
                for a, b in zip(m["cases"], got):
                    assert a["name"] == b["Name"]
                    for method in ("HTTP", "SSE", "MCP"):
                        assert a["http"]["files"] == b[method]["files"]
        epochs.append(row)
    return {
        "mode": mode,
        "commit": result["runtime_commit"],
        "elapsed_s": result["elapsed_seconds"],
        "resources": resources,
        "epochs": epochs,
    }


if __name__ == "__main__":
    for run in sys.argv[1:]:
        result = summarize(run)
        Path(run, "summary.json").write_text(json.dumps(result, indent=2) + "\n")
        print(run, result["resources"])
        for x in result["epochs"]:
            q = x.get("probes", x["native_probes"])
            print(
                x["epoch"],
                [
                    q[k]["first_current_s"]
                    for k in ("root", "changed", "unchanged", "service")
                ],
                x["direct_new_bytes"],
                q["all"]["counts"],
                q["all"]["p95_ms"],
                q["root"]["completed_per_s"],
            )
