#!/usr/bin/env python3
"""Go's GOCACHEPROG backend for the isolated mutation build cache in CI."""

import base64
import fcntl
import json
import os
from pathlib import Path
import shutil
import sys
import tempfile


COMMANDS = ["get", "put", "close"]


def remaining_bytes(directory):
    stat = os.statvfs(directory)
    return stat.f_bavail * stat.f_frsize


def write_atomically(path, data):
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as stream:
        temp = Path(stream.name)
        try:
            stream.write(data)
            stream.flush()
            os.fchmod(stream.fileno(), 0o700)
            os.replace(temp, path)
        finally:
            temp.unlink(missing_ok=True)


def decoded_digest(digest):
    value = base64.b64decode(digest, validate=True)
    if len(value) != 32:
        raise ValueError("invalid build cache digest")
    return value.hex()


def handle(cache, source, sink):
    def reply(message):
        sink.write(json.dumps(message).encode() + b"\n")
        sink.flush()

    reply({"ID": 0, "KnownCommands": COMMANDS})
    for line in source:
        if not line.strip():
            continue
        request = json.loads(line)
        response = {"ID": request["ID"]}
        command = request["Command"]
        if command == "close":
            reply(response)
            return
        action = cache / "actions" / decoded_digest(request["ActionID"])
        if command == "get":
            try:
                output = action.read_text(encoding="ascii")
                blob = cache / "objects" / decoded_digest(output)
                response.update(OutputID=output, Size=blob.stat().st_size, DiskPath=str(blob))
            except FileNotFoundError:
                response["Miss"] = True
        elif command == "put":
            size = request.get("BodySize", 0)
            data = b""
            if size:
                line = source.readline()
                if not line.strip():
                    line = source.readline()
                data = base64.b64decode(json.loads(line), validate=True)
            if len(data) != size:
                raise ValueError("incorrect build cache payload size")
            output = request["OutputID"]
            blob = cache / "objects" / decoded_digest(output)
            if not blob.exists():
                write_atomically(blob, data)
            write_atomically(action, output.encode("ascii"))
            response["DiskPath"] = str(blob)
        else:
            raise ValueError("unknown build cache command")
        reply(response)


def run(cache_root, source, sink, reserve=3 * 1024**3):
    cache_root.mkdir(mode=0o700, exist_ok=True)
    cache = cache_root / "build"
    # The protocol promises Go that the returned files stay present until
    # close. Hold a shared lock for the entire command and evict only when
    # no Go command is using the cache.
    with (cache_root / "lock").open("ab") as lock:
        fcntl.flock(lock, fcntl.LOCK_SH)
        if remaining_bytes(cache_root) < reserve:
            fcntl.flock(lock, fcntl.LOCK_UN)
            fcntl.flock(lock, fcntl.LOCK_EX)
            if remaining_bytes(cache_root) < reserve:
                print("mutation: clearing the isolated Go build cache", file=sys.stderr)
                if cache.exists():
                    shutil.rmtree(cache)
                if remaining_bytes(cache_root) < reserve:
                    raise OSError("insufficient disk space after clearing the mutation build cache")
            fcntl.flock(lock, fcntl.LOCK_SH)
        (cache / "actions").mkdir(mode=0o700, parents=True, exist_ok=True)
        (cache / "objects").mkdir(mode=0o700, exist_ok=True)
        handle(cache, source, sink)


if __name__ == "__main__":
    try:
        run(Path(sys.argv[1]).resolve(), sys.stdin.buffer, sys.stdout.buffer)
    except (OSError, ValueError, KeyError) as error:
        sys.exit(f"mutation: build cache: {error}")
