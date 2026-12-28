"""Collect only non-secret PHEBS-127 evidence from the three private roots."""

import argparse
import io
import json
import pathlib
import shlex
import subprocess
import tarfile

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument(
    "run",
    choices=[
        "direct-continuous",
        "direct-restart",
        "remote-continuous",
        "remote-restart",
    ],
)
parser.add_argument("--hosts", type=pathlib.Path, default=pathlib.Path("hosts.json"))
args = parser.parse_args()
hosts = json.loads(args.hosts.read_text())
run = args.run


def get(host, where, patterns, out):
    entry = hosts[host]
    command = (
        "set -e; cd "
        + shlex.quote(entry["dir"] + "/" + where)
        + "; shopt -s nullglob; tar -czf - "
        + patterns
    )
    data = subprocess.check_output(entry["ssh"] + ["bash -c " + shlex.quote(command)])
    out.mkdir(parents=True, exist_ok=True)
    with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz") as tf:
        for f in tf:
            if not f.isfile():
                continue
            p = pathlib.PurePosixPath(f.name)
            if (
                p.is_absolute()
                or ".." in p.parts
                or any(
                    x in p.name
                    for x in (
                        "credentials",
                        "worker.json",
                        "clients",
                        "grants",
                        "config",
                        "selection",
                    )
                )
            ):
                raise ValueError(f.name)
            raw = tf.extractfile(f).read()
            if p.name.startswith("server-"):
                raw = b"".join(
                    line
                    for line in raw.splitlines(keepends=True)
                    if b"first-run setup token:" not in line.lower()
                )
            if any(
                t in raw.lower()
                for t in (
                    b"token:",
                    b"private key",
                    b"bearer ",
                    b"api_key:",
                    b"password=",
                    b'"credential":',
                )
            ):
                raise ValueError(f.name)
            dest = out / p
            dest.parent.mkdir(parents=True, exist_ok=True)
            dest.write_bytes(raw)


get(
    "dave",
    ".",
    "commit version runtime.sha256 tools.sha256 probes.sha256 p6-check.log controls.log",
    pathlib.Path("identity"),
)
files = (
    "native-* result.json measurement.log direct-shards.jsonl work/monitor*.jsonl "
    "work/import*.json work/launch*.json work/ready*.json work/failed*.json work/server*.log"
)
if run.startswith("remote"):
    files += " coord-* coord.log partition/*.json partition/*.jsonl partition/checkpoint-*/*.json"
    for h in ("mia", "rose"):
        get(h, run.split("-")[1], "worker-* worker.log", pathlib.Path(run) / h)
if run.startswith("direct-"):
    files += " probes.sha256 tools.sha256"
get("dave", run, files, pathlib.Path(run))
