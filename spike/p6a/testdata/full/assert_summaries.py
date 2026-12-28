"""Compare the standalone reference to both replays despite per-run repo names."""

import json
from pathlib import Path

for mode in ("continuous", "restart"):
    for n in range(1, 4):
        path = f"work/ready-{n}.json"
        a = json.loads((Path("direct-" + mode) / path).read_text())
        b = json.loads((Path("remote-" + mode) / path).read_text())
        for field in (
            "commit",
            "version",
            "service_key",
            "renamed",
            "service_count",
            "current_count",
            "service_paths",
        ):
            assert a[field] == b[field], (mode, n, field)
        assert len(a["cases"]) == 9 and len(b["cases"]) == 10
        for x, y in zip(a["cases"], b["cases"][:9]):
            assert x["name"] == y["name"]
            assert (x["query"], x["limit"], x["service"]) == (
                y["query"],
                y["limit"],
                y["service"],
            )
            for method in ("http", "mcp", "sse"):
                if x["name"] == "ties" and method == "sse":
                    continue
                left = x[method]["files"]
                right = y[method]["files"]
                for files, repo in ((left, a["repo"]), (right, b["repo"])):
                    for f in files:
                        assert f.pop("repo") == repo and f["ref"] == a["commit"]
                assert left == right, (mode, n, x["name"], method)
        print(mode, n, a["commit"], "direct and companion references match")
