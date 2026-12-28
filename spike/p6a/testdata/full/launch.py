"""Launch one full comparison over existing pinned SSH connections.

The trusted hosts.json names dave, mia and rose. Each entry supplies
the fixed LAN ip, a new private absolute dir and the SSH argv. The
package and scripts must already be staged on Dave. The local
supervisor keeps a session open to both remote user managers.
"""

import argparse
import json
import pathlib
import re
import shlex
import subprocess
import time

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("mode", choices=["continuous", "restart"])
parser.add_argument("--hosts", type=pathlib.Path, default=pathlib.Path("hosts.json"))
parser.add_argument("--layout", choices=["direct", "remote"], default="remote")
args = parser.parse_args()
mode = args.mode
hosts = json.loads(args.hosts.read_text())
owners = ("mia", "rose")
for name in (*owners, "dave"):
    if not re.fullmatch(r"/[a-zA-Z0-9_./-]+", hosts[name]["dir"]):
        raise ValueError("invalid scratch path")


def command(name, script):
    h = hosts[name]
    return h["ssh"] + [
        "bash -ec " + shlex.quote("umask 077; D=" + h["dir"] + "; cd $D; " + script)
    ]


def run(name, script, data=b""):
    return subprocess.run(
        command(name, script),
        input=data,
        capture_output=False,
        stdout=subprocess.PIPE,
        timeout=120,
        check=True,
    ).stdout


def launch(role, script, maximum, cpu):
    unit = f"phebs127-{role}-{mode}"
    run(
        "dave",
        f'systemd-run --user --unit={unit} -p WorkingDirectory="$D" '
        f"-p CPUQuota={cpu}% -p MemoryMax={maximum}G -p LimitNOFILE=65536 "
        f'-p RuntimeMaxSec=4h /bin/bash "$D"/{script} {mode}',
    )


def audit():
    name = args.layout + "-" + mode
    run(
        "dave",
        f"systemd-run --user --unit=phebs127-audit-{name} -p RuntimeMaxSec=4h "
        f'bash -c \'until test -d "$1"; do sleep 1; done; exec python3 "$2" "$1"\' '
        f'_ "$D/{name}" "$D/audit.py"',
    )


def main():
    if args.layout == "direct":
        launch("direct", "native.sh direct", 10, 800)
        audit()
        root = "direct-" + mode
        run("dave", f"cp probes.sha256 tools.sha256 {root}/")
        deadline = time.monotonic() + 4 * 3600
        while time.monotonic() < deadline:
            rc = run(
                "dave", f"test ! -f {root}/native-exit || cat {root}/native-exit"
            ).strip()
            if rc == b"0":
                return
            if rc:
                raise RuntimeError(f"direct control failed {rc!r}")
            time.sleep(10)
        raise TimeoutError(root)
    root = "remote-" + mode
    # No persistent deployment credentials. Only each worker's test leaf
    # and public peer pin cross its respective SSH channel.
    peers = [{"IP": hosts[h]["ip"], "Host": h, "Mode": mode} for h in owners]
    run(
        "dave",
        f"mkdir {root} {root}/sync; cat > {root}/targets.json; "
        f'PHEBS127_SEED="$D/{root}" bin/p6.test -test.run "^TestFullCredentials$"',
        json.dumps(peers).encode(),
    )
    tools = run("dave", "head -2 tools.sha256")
    bundle = run(
        "dave", "tar -czf - bin/p6.test bin/universal-ctags worker.sh watch.sh"
    )
    sessions = []
    for h in owners:
        run(h, f"mkdir {mode}; tar -xzf -", bundle)
        run(h, "sha256sum -c --quiet -", tools)
        run(h, f"cat > {mode}/worker.json", run("dave", f"cat {root}/{h}.json"))
        run("dave", f"unlink {root}/{h}.json")
        proc = subprocess.Popen(
            command(
                h,
                "systemd-run --user --scope --quiet -p CPUQuota=800% -p MemoryMax=10G "
                f'bash "$D/worker.sh" {mode}',
            ),
            stdin=subprocess.DEVNULL,
        )
        sessions.append(proc)
    addresses = []
    for h, proc in zip(owners, sessions):
        raw = run(
            h,
            f"timeout 40 bash -c 'until test -s {mode}/addr.json; do sleep 0.25; done'; cat {mode}/addr.json",
        )
        entry = json.loads(raw)
        ip, port = entry["Addr"].split(":")
        if (
            entry["Host"] != h
            or ip != hosts[h]["ip"]
            or not 1023 < int(port) <= 65535
            or proc.poll() is not None
        ):
            raise ValueError("invalid worker endpoint")
        addresses.append(entry["Addr"])
    patch = """import json,sys
p='clients.json'
d=json.load(open(p))
for peer,addr in zip(d,json.load(sys.stdin)):
    peer['Addr']=addr
with open(p,'w') as f:
    json.dump(d,f)
"""
    run(
        "dave",
        f"cd {root}; python3 -c " + shlex.quote(patch),
        json.dumps(addresses).encode(),
    )
    launch("coord", "coord.sh", 2, 300)
    time.sleep(2)
    run("dave", f"cd {root}; test ! -e coord-exit; test -s coord.log")
    launch("remote", "native.sh remote", 10, 800)
    audit()
    print(f"{mode} native and remote coordinators launched", flush=True)
    deadline = time.monotonic() + 4 * 3600
    while time.monotonic() < deadline:
        line = run(
            "dave",
            f"cd {root}; for f in native-exit coord-exit; do if test -e $f; then cat $f; else echo active; fi; done",
        ).split()
        if any(x not in [b"active", b"0"] for x in line):
            raise RuntimeError(f"measurement stopped {line!r}")
        if line == [b"0", b"0"]:
            break
        if any(p.poll() not in [None, 0] for p in sessions):
            raise RuntimeError("worker failed")
        time.sleep(10)
    else:
        raise TimeoutError(root)
    if any(p.wait(timeout=60) for p in sessions):
        raise RuntimeError("worker supervisor failed")
    print(f"{mode} exited cleanly")


if __name__ == "__main__":
    main()
