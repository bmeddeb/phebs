"""Record inode identity, byte length and timestamps for direct physical shards."""

import json
import pathlib
import sys
import time

root = pathlib.Path(sys.argv[1])
last = None
with (root / "direct-shards.jsonl").open("x") as log:
    while True:
        try:
            entries = {}
            for p in (root / "work/data/index").rglob("*.zoekt"):
                st = p.stat()
                entries[str(p.relative_to(root))] = [
                    st.st_ino,
                    st.st_size,
                    st.st_mtime_ns,
                ]
        except FileNotFoundError:
            continue
        done = (root / "native-exit").exists()
        if entries != last or done:
            print(
                json.dumps([time.time_ns(), entries], sort_keys=True),
                file=log,
                flush=True,
            )
            last = entries
        if done:
            break
        time.sleep(5)
