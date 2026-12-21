"""Linux-only driver for scripts/test-postgres.sh --measure-cost.

Each workload gets a fresh test process. Observe only its children and
the private postmaster. A loopback relay delays opaque TLS bytes, leaving
the host network, wall clock and the application's TLS checks untouched.
"""
import asyncio
import json
import os
from pathlib import Path
import resource
import subprocess
import sys
import time


async def pipe(reader, writer, seconds):
    # Schedule arrival by read time, not by the previous write. Bound
    # in-flight bytes even when the receiving side stalls.
    queue = asyncio.Queue(32)

    async def read():
        while True:
            data = await reader.read(65536)
            await queue.put((time.monotonic() + seconds, data))
            if not data:
                return

    task = asyncio.create_task(read())
    try:
        while True:
            due, data = await queue.get()
            await asyncio.sleep(max(0, due - time.monotonic()))
            if not data:
                break
            writer.write(data)
            await writer.drain()
    finally:
        task.cancel()
        await asyncio.gather(task, return_exceptions=True)
        writer.close()


async def relay(reader, writer):
    try:
        server, peer = await asyncio.open_connection("127.0.0.1", int(os.environ["PHEBS_TEST_PORT"]))
        await asyncio.gather(pipe(reader, peer, delay), pipe(server, writer, delay))
    except ConnectionError:
        writer.close()


def sample(pid, children=False):
    # Sum parent user/system ticks including waited-for descendants, plus
    # live direct children. RSS sums include shared pages in each process.
    root = Path("/proc") / str(pid)
    try:
        fields = (root / "stat").read_text().rsplit(")", 1)[1].split()
        ticks = sum(map(int, fields[11:15]))
        rss = int(fields[21]) * os.sysconf("SC_PAGE_SIZE")
        ids = set()
        if children:
            for file in (root / "task").glob("*/children"):
                try:
                    ids.update(file.read_text().split())
                except (FileNotFoundError, ProcessLookupError):
                    pass
        child_stats = [sample(child) for child in ids]
        return (ticks + sum(item[0] for item in child_stats), rss,
                sum(item[1] for item in child_stats))
    except (FileNotFoundError, ProcessLookupError):
        return (0, 0, 0)


async def run(binary, name, backend):
    label = f"^{name}$/^{backend}$"
    start = time.monotonic()
    pg_start = sample(postmaster, True)[0]
    before = resource.getrusage(resource.RUSAGE_CHILDREN)
    proc = subprocess.Popen([binary, "-test.v", "-test.timeout=3m", "-test.run", label])
    peak = [0, 0, 0]
    count = 0
    try:
        while proc.poll() is None:
            _, app, children = sample(proc.pid, True)
            _, parent, servers = sample(postmaster, True)
            peak = list(map(max, peak, [app, children, parent + servers]))
            count += 1
            await asyncio.sleep(0.01)
        if proc.returncode:
            raise SystemExit(proc.returncode)
    finally:
        if proc.poll() is None:
            proc.kill()
            proc.wait()
    after = resource.getrusage(resource.RUSAGE_CHILDREN)
    pg_ticks = sample(postmaster, True)[0] - pg_start
    result = dict(workload=name, backend=backend, rtt_ms=rtt, samples=count,
                  elapsed_s=time.monotonic() - start,
                  app_tree_cpu_s=after.ru_utime + after.ru_stime - before.ru_utime - before.ru_stime,
                  app_peak_rss=peak[0], children_peak_rss=peak[1])
    if backend == "postgresql":
        result.update(pg_peak_rss=peak[2], pg_cpu_s=pg_ticks / os.sysconf("SC_CLK_TCK"))
    print("resource_json=" + json.dumps(result), flush=True)


async def main():
    paths = os.getenv("PHEBS_MEASURE_PATHS") == "1"
    if paths and rtt is None:
        await run(sys.argv[1], "TestPostgresPermissionVisibility", "postgresql")
        return
    if rtt is None:
        order = ["surrealkv", "postgresql"]
        if os.environ["PHEBS_CHECKPOINT_FIRST"] == "postgresql":
            order.reverse()
        for backend in order:
            await run(sys.argv[1], "TestPostgresSearchCheckpoint", backend)
            await run(sys.argv[1], "TestOperatingQueue", backend)
    else:
        async with await asyncio.start_server(relay, "127.0.0.1", 0) as listener:
            os.environ["PHEBS_RTT_PORT"] = str(listener.sockets[0].getsockname()[1])
            test = "TestPostgresPermissionVisibility" if paths else "TestPostgresSearchCheckpoint"
            await run(sys.argv[1], test, "postgresql")


if __name__ == "__main__":
    root = Path(os.environ["PHEBS_TEST_SOCKET"])
    if not (root / "db/phebs-test-only").is_file():
        raise SystemExit("requires the private integration cluster")
    postmaster = int((root / "db/postmaster.pid").read_text().splitlines()[0])
    rtt = int(sys.argv[2][4:]) if sys.argv[2].startswith("tls-") else None
    delay = (rtt or 0) / 2000
    asyncio.run(main())
