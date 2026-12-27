"""One P6 LAN preflight. Pipe the same fresh 32-byte hex key to each side.

Worker: python3 host_probe.py server DAVE_IP WORKER_IP 0
Dave:   python3 host_probe.py client DAVE_IP WORKER_IP PORT  (from ready)
"""
import argparse
import hmac
import ipaddress
import json
import os
import signal
import socket
import statistics
import struct
import sys
import time


SAMPLES = 25
BLOCK = bytes(64 * 1024)
BLOCKS = 256
SIZE = len(BLOCK) * BLOCKS
STAMPS = struct.Struct("!QQ")


def address(value):
    ip = ipaddress.IPv4Address(value)
    if not (ip.is_loopback or any(ip in ipaddress.IPv4Network(net) for net in
                                 ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"))):
        raise ValueError("expected a private IPv4 address")
    return str(ip)


def receive(sock, size):
    data = sock.recv(size, socket.MSG_WAITALL)
    if len(data) != size:
        raise EOFError("incomplete probe")
    return data


def expect(sock, data):
    if not hmac.compare_digest(receive(sock, len(data)), data):
        raise ValueError("invalid probe response")


def upload(sock):
    for _ in range(BLOCKS):
        sock.sendall(BLOCK)
    expect(sock, b"!")


def download(sock):
    for _ in range(BLOCKS):
        receive(sock, len(BLOCK))
    sock.sendall(b"!")


def serve(sock, key):
    challenge = os.urandom(32)
    sock.sendall(challenge)
    expect(sock, hmac.digest(key, b"client" + challenge, "sha256"))
    sock.sendall(hmac.digest(key, b"server" + challenge, "sha256"))
    for _ in range(SAMPLES):
        expect(sock, b"?")
        arrival = time.time_ns()
        sock.sendall(STAMPS.pack(arrival, time.time_ns()))
    download(sock)
    expect(sock, b">")
    upload(sock)


def measure(sock, key):
    challenge = receive(sock, 32)
    sock.sendall(hmac.digest(key, b"client" + challenge, "sha256"))
    expect(sock, hmac.digest(key, b"server" + challenge, "sha256"))

    # Estimate worker minus Dave at the minimum network delay (symmetric path).
    samples = []
    for _ in range(SAMPLES):
        start = time.time_ns()
        sock.sendall(b"?")
        response = receive(sock, STAMPS.size)
        end = time.time_ns()
        arrival, departure = STAMPS.unpack(response)
        delay = (end - start) - (departure - arrival)
        offset = ((arrival - start) + (departure - end)) / 2
        if delay < 0 or departure < arrival:
            raise ValueError("clock moved during probe")
        samples.append((delay, offset))
    best, offset = min(samples)

    # Client elapsed times include a receipt or a request over the same socket.
    start = time.monotonic_ns()
    upload(sock)
    mid = time.monotonic_ns()
    sock.sendall(b">")
    download(sock)
    end = time.monotonic_ns()
    print(json.dumps(dict(
        dave=sock.getsockname()[0], worker=sock.getpeername()[0],
        samples=SAMPLES, worker_minus_dave_ms=offset / 1e6,
        tcp_rtt_min_ms=best / 1e6,
        tcp_rtt_median_ms=statistics.median(x for x, _ in samples) / 1e6,
        bytes_each_way=SIZE,
        dave_to_worker_mbps=round(SIZE * 8000 / (mid - start), 2),
        worker_to_dave_mbps=round(SIZE * 8000 / (end - mid), 2),
    )))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("role", choices=["server", "client"])
    parser.add_argument("dave", type=address)
    parser.add_argument("worker", type=address)
    parser.add_argument("port", type=int)
    args = parser.parse_args()
    server = args.role == "server"
    signal.alarm(30 if server else 15)
    key = bytes.fromhex(sys.stdin.readline(66).strip())
    if len(key) != 32:
        parser.error("pipe a fresh 32-byte hex key on stdin")
    endpoint = (args.worker, args.port)
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
        sock.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
        if server:
            sock.bind(endpoint)
            sock.listen(1)
            print(json.dumps({"ready": sock.getsockname()[1]}), flush=True)
            peer, addr = sock.accept()
            with peer:
                if addr[0] != args.dave:
                    raise ValueError("unexpected source address")
                serve(peer, key)
        else:
            sock.bind((args.dave, 0))
            sock.connect(endpoint)
            measure(sock, key)


if __name__ == "__main__":
    main()
