#!/usr/bin/env python3
"""Animated PNG files and the size budget of the README screenshots.

Usage: scripts/screenshots.py apng <frames-directory> <output.png>
       scripts/screenshots.py budget <directory>

`make screenshots` (scripts/native-xcode.sh screenshots) writes the
screenshots to docs/screenshots. A frame sequence, such as the typed quick
capture, comes from the UI tests as a directory of PNG files named NN-MS.png:
frame NN, shown for MS milliseconds. `apng` turns it into one animated PNG
that loops. The first frame is stored whole, and each later one only as the
rectangle in which it differs from the frame before, so typing into the
panel costs a few kilobytes per key. A frame equal to the one before
lengthens that one instead. The frames must have the same size and format,
8-bit RGB or RGBA without interlacing, which is what the tests write; the
first frame's color profile is kept, and an alpha channel that is opaque
everywhere is dropped.

`budget` fails when a PNG in the directory, or all of them together, is
larger than the budget below, so that a change to the screenshots cannot
make every clone of the repository much larger by accident. The repo job of
the ci workflow runs it (make images).
"""

import os
import re
import struct
import sys
import zlib

SIGNATURE = b"\x89PNG\r\n\x1a\n"
# Bytes per image and for all of them.
FILE_BUDGET = 1_500_000
TOTAL_BUDGET = 24_000_000


def chunks(data):
    """Yields (type, body) of each chunk of PNG data."""
    if not data.startswith(SIGNATURE):
        raise ValueError("not a PNG")
    at = len(SIGNATURE)
    while at < len(data):
        (length,) = struct.unpack(">I", data[at:at + 4])
        kind = data[at + 4:at + 8]
        yield kind, data[at + 8:at + 8 + length]
        at += 12 + length


def chunk(kind, body):
    return struct.pack(">I", len(body)) + kind + body + struct.pack(">I", zlib.crc32(kind + body))


def predict(a, b, c):
    """The predictor of filter type 4 (PNG specification, section 9.4)."""
    p = a + b - c
    pa, pb, pc = abs(p - a), abs(p - b), abs(p - c)
    if pa <= pb and pa <= pc:
        return a
    return b if pb <= pc else c


def decode(path):
    """Returns (width, height, bytes per pixel, rows, color profile chunk)."""
    with open(path, "rb") as f:
        data = f.read()
    idat, header, profile = [], None, None
    for kind, body in chunks(data):
        if kind == b"IHDR":
            header = struct.unpack(">IIBBBBB", body)
        elif kind == b"IDAT":
            idat.append(body)
        elif kind in (b"iCCP", b"sRGB"):
            profile = (kind, body)
    width, height, depth, color, _, _, interlace = header
    if depth != 8 or color not in (2, 6) or interlace:
        raise ValueError(f"{path}: depth {depth}, color type {color}, interlace {interlace}; want 8-bit RGB(A)")
    bpp = 4 if color == 6 else 3
    raw = zlib.decompress(b"".join(idat))
    stride = width * bpp
    rows, prior = [], bytearray(stride)
    for y in range(height):
        start = y * (stride + 1)
        kind, row = raw[start], bytearray(raw[start + 1:start + 1 + stride])
        if kind == 1:
            for i in range(bpp, stride):
                row[i] = (row[i] + row[i - bpp]) & 255
        elif kind == 2:
            row = bytearray((a + b) & 255 for a, b in zip(row, prior))
        elif kind == 3:
            for i in range(stride):
                left = row[i - bpp] if i >= bpp else 0
                row[i] = (row[i] + ((left + prior[i]) >> 1)) & 255
        elif kind == 4:
            for i in range(stride):
                left = row[i - bpp] if i >= bpp else 0
                corner = prior[i - bpp] if i >= bpp else 0
                row[i] = (row[i] + predict(left, prior[i], corner)) & 255
        elif kind != 0:
            raise ValueError(f"{path}: filter {kind} in row {y}")
        rows.append(bytes(row))
        prior = row
    return width, height, bpp, rows, profile, (depth, color)


def encode(rows, bpp):
    """Compresses rows, choosing for each the filter (none, sub or up) whose
    bytes are smallest as signed values, the usual heuristic."""
    out, prior = bytearray(), bytes(len(rows[0]))
    for row in rows:
        sub = bytes(row[:bpp]) + bytes((row[i] - row[i - bpp]) & 255 for i in range(bpp, len(row)))
        up = bytes((a - b) & 255 for a, b in zip(row, prior))
        best = min(((0, row), (1, sub), (2, up)), key=lambda c: sum(v if v < 128 else 256 - v for v in c[1]))
        out.append(best[0])
        out += best[1]
        prior = row
    return zlib.compress(bytes(out), 9)


def difference(before, after, bpp):
    """The box (x, y, width, height) of the pixels that differ, or None."""
    changed = [y for y, (a, b) in enumerate(zip(before, after)) if a != b]
    if not changed:
        return None
    left, right = len(after[0]), 0
    for y in changed:
        a, b = before[y], after[y]
        i = 0
        while a[i] == b[i]:
            i += 1
        j = len(a) - 1
        while a[j] == b[j]:
            j -= 1
        left, right = min(left, i // bpp), max(right, j // bpp + 1)
    return left, changed[0], right - left, changed[-1] + 1 - changed[0]


def apng(directory, output):
    names = sorted(n for n in os.listdir(directory) if re.fullmatch(r"\d+-\d+\.png", n))
    if len(names) < 2:
        sys.exit(f"screenshots: {directory} has {len(names)} frames named NN-MS.png; an animation needs two")
    frames = []
    for name in names:
        width, height, bpp, rows, profile, form = decode(os.path.join(directory, name))
        milliseconds = int(name.split("-")[1].split(".")[0])
        if frames and (width, height, bpp, form) != frames[0][0]:
            sys.exit(f"screenshots: {name} differs in size or format from the first frame")
        if frames and rows == frames[-1][1]:
            frames[-1][2] += milliseconds
            continue
        frames.append([(width, height, bpp, form), rows, milliseconds, profile])
    (width, height, bpp, (depth, color)), _, _, profile = frames[0]
    # Screenshots are opaque: an alpha channel of 255 everywhere is dropped.
    opaque = b"\xff" * width
    if bpp == 4 and all(row[3::4] == opaque for frame in frames for row in frame[1]):
        for frame in frames:
            stripped = []
            for row in frame[1]:
                pixels = bytearray(row)
                del pixels[3::4]
                stripped.append(bytes(pixels))
            frame[1] = stripped
        bpp, color = 3, 2
    parts = [SIGNATURE, chunk(b"IHDR", struct.pack(">IIBBBBB", width, height, depth, color, 0, 0, 0))]
    if profile:
        parts.append(chunk(*profile))
    parts.append(chunk(b"acTL", struct.pack(">II", len(frames), 0)))
    sequence = 0
    for index, (_, rows, milliseconds, _) in enumerate(frames):
        if index == 0:
            box, part = (0, 0, width, height), rows
        else:
            box = difference(frames[index - 1][1], rows, bpp)
            x, y, w, h = box
            part = [row[x * bpp:(x + w) * bpp] for row in rows[y:y + h]]
        x, y, w, h = box
        parts.append(chunk(b"fcTL", struct.pack(">IIIIIHHBB", sequence, w, h, x, y, milliseconds, 1000, 0, 0)))
        sequence += 1
        data = encode(part, bpp)
        if index == 0:
            parts.append(chunk(b"IDAT", data))
        else:
            parts.append(chunk(b"fdAT", struct.pack(">I", sequence) + data))
            sequence += 1
    parts.append(chunk(b"IEND", b""))
    with open(output, "wb") as f:
        f.write(b"".join(parts))
    print(f"screenshots: {output}: {len(frames)} frames, {os.path.getsize(output)} bytes")


def budget(directory):
    if not os.path.isdir(directory):
        print(f"screenshots: no {directory}, so no images to check")
        return
    sizes = {n: os.path.getsize(os.path.join(directory, n)) for n in sorted(os.listdir(directory)) if n.endswith(".png")}
    failed = False
    for name, size in sizes.items():
        if size > FILE_BUDGET:
            print(f"screenshots: {name} has {size} bytes, over the budget of {FILE_BUDGET}", file=sys.stderr)
            failed = True
    total = sum(sizes.values())
    if total > TOTAL_BUDGET:
        print(f"screenshots: the {len(sizes)} images have {total} bytes, over the budget of {TOTAL_BUDGET}",
              file=sys.stderr)
        failed = True
    if failed:
        sys.exit(1)
    print(f"screenshots: {len(sizes)} images, {total} bytes, within the budget")


def main():
    if len(sys.argv) == 4 and sys.argv[1] == "apng":
        apng(sys.argv[2], sys.argv[3])
    elif len(sys.argv) == 3 and sys.argv[1] == "budget":
        budget(sys.argv[2])
    else:
        sys.exit("\n".join(__doc__.strip().splitlines()[2:4]))


if __name__ == "__main__":
    main()
