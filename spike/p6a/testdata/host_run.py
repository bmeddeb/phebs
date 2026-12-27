"""Run the P6 comparison from a control machine with pinned SSH to all hosts.

The input is a trusted local JSON file. For each of dave, mia, rose, supply
ssh (argument array including destination), dir (private provisioned run
directory) and ip (private IPv4). See PLAN.md for provisioning and limits.
"""
import argparse
from contextlib import ExitStack
import ipaddress
import json
from pathlib import Path
import secrets
import shlex
import socket
import subprocess
import tempfile
import threading

WORKERS = {"alpha": "mia", "beta": "rose"}
TESTS = ["TestFleetComparison", "TestMonoComparison", "TestFleetRecovery", "TestMonoRecovery"]

# The test binary and both local databases run inside the same Dave scope.
# Use a separate scope per test to include descendants in CPU and memory.
DRIVER = """
set -eu
umask 077
cd "$1"
export PATH="$PWD/bin:$HOME/.local/bin:/usr/bin:/bin" TMPDIR="$PWD/tmp"
export PHEBS_ZOEKT_GIT_INDEX="$PWD/bin/zoekt-git-index" PHEBS_P6B_CTAGS="$PWD/bin"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_DATE="2026-12-27T00:00:00Z" GIT_COMMITTER_DATE="2026-12-27T00:00:00Z"
export GOMAXPROCS=4 GOMEMLIMIT=1GiB
unset PHEBS_SKIP_SURREAL_TESTS PHEBS_P6_HOSTS
if [ -n "$2" ]; then export PHEBS_P6_HOSTS="$2"; fi
cg=/sys/fs/cgroup$(cut -d: -f3 /proc/self/cgroup)
echo "test=$3 start=$(date -u +%FT%TZ) memory_limit=$(cat "$cg/memory.max") cpu_limit=$(cat "$cg/cpu.max")"
bin/p6.test -test.v -test.timeout=5m -test.run="^$3$"
echo "end=$(date -u +%FT%TZ) dave_peak_bytes=$(cat "$cg/memory.peak") dave_cpu_us=$(awk '/^usage_usec /{print $2}' "$cg/cpu.stat")"
"""


def command(host, *args):
    return host["ssh"] + [shlex.join(args)]


def launch(listener, worker, failed):
    # Forward the process control stream only. The test's mTLS socket is
    # opened on the worker's LAN interface and never crosses this relay.
    script = ("cd " + shlex.quote(worker["dir"]) +
              " && exec systemd-run --user --scope --quiet -p CPUQuota=400% "
              "-p MemoryMax=3G -- python3 -u bin/host_worker.py " + worker["ip"])
    while True:
        try:
            channel, _ = listener.accept()
        except OSError:
            return
        with channel:
            proc = subprocess.run(worker["ssh"] + [script], stdin=channel, stdout=channel)
            if proc.returncode:
                failed.append((worker["ip"], proc.returncode))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("config", type=Path)
    parser.add_argument("layout", choices=["loopback", "remote"])
    parser.add_argument("tests", nargs="*")
    args = parser.parse_args()
    hosts = json.loads(args.config.read_text())
    dave = hosts["dave"]
    if any(test not in TESTS for test in args.tests):
        parser.error("unknown test")
    for h in hosts.values():
        if not ipaddress.IPv4Address(h["ip"]).is_private or not Path(h["dir"]).is_absolute():
            parser.error("invalid endpoint")
    if len({hosts[n]["ip"] for n in ("dave","mia","rose")}) != 3:
        parser.error("hosts must be distinct")
    with tempfile.TemporaryDirectory(dir="/tmp") as root, ExitStack() as stack:
        failed, endpoints = [], {}
        forwards = ["-o", "ExitOnForwardFailure=yes"]
        config = ""
        if args.layout == "remote":
            prefix = dave["dir"] + "/" + secrets.token_hex(4)
            config = prefix + ".json"
            for owner, name in WORKERS.items():
                worker = hosts[name]
                listener = stack.enter_context(socket.socket(socket.AF_UNIX))
                local = root + "/" + owner
                listener.bind(local)
                listener.listen(2)
                remote = prefix + "-" + owner
                forwards.extend(["-R", remote + ":" + local])
                endpoints[owner] = dict(Host=name, IP=worker["ip"], Socket=remote)
                threading.Thread(target=launch, args=(listener, worker, failed), daemon=True).start()
            sockets = [e["Socket"] for e in endpoints.values()]
            stack.callback(subprocess.run, command(dave, "rm", "-f", "--", config, *sockets), check=True)
            subprocess.run(dave["ssh"] + ["umask 077; cat > " + shlex.quote(config)],
                           input=json.dumps(endpoints).encode(), check=True)
        ssh = dave["ssh"]
        for test in args.tests or TESTS:
            driver = shlex.join(["systemd-run", "--user", "--scope", "--quiet",
                                 "-p", "CPUQuota=600%", "-p", "MemoryMax=6G",
                                 "--", "bash", "-c", DRIVER, "driver", dave["dir"], config, test])
            # OpenSSH unlinks a forwarded socket when the session closes on
            # some versions only. The paths live in a unique private run dir.
            subprocess.run(ssh[:1]+forwards+ssh[1:]+[driver], check=True, timeout=335)
            if endpoints:
                subprocess.run(command(dave, "rm", "-f", "--", *(e["Socket"] for e in endpoints.values())), check=True)
            if failed:
                raise RuntimeError(f"worker launch failed: {failed}")


if __name__ == "__main__":
    main()
