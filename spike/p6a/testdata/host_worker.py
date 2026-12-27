"""One bounded P6 worker lifetime. Only the pinned SSH session carries control."""
import base64
import hashlib
import ipaddress
import json
import os
from pathlib import Path
import re
import shutil
import signal
import socket
import stat
import subprocess
import sys
import tempfile
import threading


RUN = Path.cwd()
BIN = RUN / "bin"
ENV = dict(PATH=f"{BIN}:/usr/bin:/bin", GIT_CONFIG_NOSYSTEM="1",
           GIT_CONFIG_GLOBAL="/dev/null", GIT_TERMINAL_PROMPT="0")
LIMIT = 4 << 20


def require(ok):
    if not ok:
        raise ValueError("invalid worker control or fixture")


def emit(**reply):
    print(json.dumps(reply), flush=True)


def digest(name):
    h = hashlib.sha256()
    with (BIN / name).open("rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def disk(path):
    seen = set()
    size = 0
    for directory, _, files in os.walk(path):
        for name in files:
            try:
                info = os.lstat(os.path.join(directory, name))
            except FileNotFoundError:
                continue  # A concurrent build or retirement won the race.
            inode = info.st_dev, info.st_ino
            if stat.S_ISREG(info.st_mode) and inode not in seen:
                seen.add(inode)
                size += info.st_size
    return size


def git(path, *args):
    return subprocess.check_output(["/usr/bin/git", *args], cwd=path,
                                   env=ENV, stdin=subprocess.DEVNULL, timeout=10)


def remove_origins(tree):
    for directory, _, _ in os.walk(tree):
        os.chmod(directory, 0o700)
    shutil.rmtree(tree)


def stage(pool, sources, prior):
    require(0 < len(sources) <= 8)
    total, origins = 0, {}
    version = Path(tempfile.mkdtemp(dir=pool))
    current = pool / "current"
    for source in sources:
        repo, head, stable = source["repo"], source["head"], source["stable"]
        require(re.fullmatch(r"example\.org/p6/r[0-7]", repo) and repo not in origins)
        require(all(re.fullmatch("[0-9a-f]{40}", rev) for rev in (head, stable)))
        name = repo.rsplit("/", 1)[1] + ".git"
        bundle = pool / "source.bundle"
        total += bundle.write_bytes(base64.b64decode(source["pack"], validate=True))
        git(pool, "clone", "--bare", "--quiet", "--template=", "--branch", "main",
            str(bundle), str(version / name))
        bundle.unlink()
        git(version / name, "fsck", "--full", "--strict", "--no-dangling")
        refs = git(version / name, "show-ref", "--head").decode().splitlines()
        require(refs == [f"{head} HEAD", f"{head} refs/heads/main",
                         f"{stable} refs/tags/stable"])
        origins[repo] = (current / name).as_uri()
    require(not prior or prior.keys() == origins.keys())
    # Atomically switch the entire read-only set between reconciliation ticks.
    for directory, _, files in os.walk(version):
        for name in files:
            os.chmod(os.path.join(directory, name), 0o400)
        os.chmod(directory, 0o500)
    old = current.resolve() if prior else None
    pending = pool / "next"
    pending.symlink_to(version)
    pending.replace(current)
    if old:
        remove_origins(old)
    emit(bytes=total, disk=disk(version))
    return origins


class Worker:
    def __init__(self, ip):
        self.ip = ip
        self.proc = None
        self.monitor = None
        self.peak = 0
        self.done = threading.Event()

    def sample(self):
        while not self.done.wait(0.05):
            self.peak = max(self.peak, disk(self.indexes))

    def start(self, msg, origins):
        require(self.proc is None and msg["id"] in ("alpha", "beta"))
        require(msg["worker"]["ID"] == msg["id"])
        require(re.fullmatch("[0-9a-f]{8,64}", msg["root"]))
        root = RUN / ("data-" + msg["root"])
        root.mkdir(mode=0o700, exist_ok=True)
        require(not root.is_symlink() and root.is_dir() and not root.stat().st_mode & 0o077)
        self.indexes = root / "p6a-indexes"
        config = dict(Worker=msg["worker"], Root=str(root), Origins=origins,
                      Binary=str(BIN / "zoekt-git-index"), Listen=self.ip + ":0")
        env = dict(ENV, PHEBS_P6A_TEST_WORKER="1", HOME=str(root), TMPDIR=str(root),
                   GOMAXPROCS="4", GOMEMLIMIT="1GiB", GORACE="halt_on_error=1")
        signal.alarm(15)
        self.proc = subprocess.Popen(
            [str(BIN / "p6.test"), "-test.run=^TestP6AWorkerProcess$", "-test.timeout=5m"],
            cwd=root, env=env, start_new_session=True, stdin=subprocess.PIPE,
            stdout=subprocess.PIPE)
        self.proc.stdin.write(json.dumps(config).encode() + b"\n")
        self.proc.stdin.flush()
        hello = json.loads(self.proc.stdout.readline(1024))
        host, port = hello["addr"].split(":")
        require(host == self.ip and 0 < int(port) <= 65535)
        signal.alarm(300)
        self.monitor = threading.Thread(target=self.sample, daemon=True)
        self.monitor.start()
        emit(addr=hello["addr"], service=hello["service"])

    def stop(self):
        if self.proc is None:
            return
        self.done.set()
        try:
            os.killpg(self.proc.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        _, status, usage = os.wait4(self.proc.pid, 0)
        self.proc.returncode = os.waitstatus_to_exitcode(status)
        require(self.proc.returncode == -signal.SIGKILL)
        if self.monitor is None:
            return
        self.monitor.join()
        size = disk(self.indexes)
        # The private systemd scope also includes Git staging, the
        # supervisor and the disk sampler. Sample before SSH teardown.
        group = Path("/proc/self/cgroup").read_text().strip().split("::", 1)[1]
        cg = Path("/sys/fs/cgroup") / group.lstrip("/")
        cpu = dict(line.split() for line in (cg / "cpu.stat").read_text().splitlines())
        emit(disk=size, peak_disk=max(size, self.peak),
             scope_cpu_us=int(cpu["usage_usec"]),
             scope_peak_bytes=int((cg / "memory.peak").read_text()),
             cpu_ns=round((usage.ru_utime + usage.ru_stime) * 1e9),
             rss=usage.ru_maxrss * (1024 if sys.platform.startswith("linux") else 1))


def abort(*_):
    raise TimeoutError("worker supervisor interrupted")


def main():
    os.umask(0o077)
    require(len(sys.argv) == 2 and not RUN.stat().st_mode & 0o077)
    ip = ipaddress.IPv4Address(sys.argv[1])
    require(ip.is_loopback or any(ip in ipaddress.IPv4Network(net) for net in
                                  ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")))
    for sig in (signal.SIGALRM, signal.SIGHUP, signal.SIGTERM):
        signal.signal(sig, abort)
    signal.alarm(60)
    with socket.socket() as probe:
        probe.bind((str(ip), 0))
    emit(host=socket.gethostname(), ip=str(ip),
         digests={n: digest(n) for n in ("p6.test", "zoekt-git-index", "universal-ctags")})
    worker, origins = Worker(str(ip)), {}
    pool = Path(tempfile.mkdtemp(dir=RUN, prefix=".origins-"))
    try:
        while line := sys.stdin.buffer.readline(LIMIT + 1):
            require(len(line) <= LIMIT and line.endswith(b"\n"))
            msg = json.loads(line)
            if msg["op"] == "stop":
                break
            if msg["op"] == "stage":
                origins = stage(pool, msg["sources"], origins)
            elif msg["op"] == "start":
                worker.start(msg, origins)
            elif msg["op"] == "disk" and worker.proc is not None:
                emit(disk=disk(worker.indexes))
            else:
                raise ValueError("invalid worker operation")
    finally:
        signal.alarm(0)
        try:
            worker.stop()
        finally:
            remove_origins(pool)


if __name__ == "__main__":
    main()
