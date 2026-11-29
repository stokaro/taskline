#!/usr/bin/env python3
"""List the menu key equivalents that installed apps define.

Usage:
    scripts/menu-keys.py free [ROOT ...]
    scripts/menu-keys.py who KEY MODIFIERS [ROOT ...]

A global hot key takes its key before any app's menu does, so a quick
capture candidate (apps/macos/TasklineKit/Shortcuts/AppShortcuts.swift)
should be a key no common app's menu uses. This script measures that on the
Mac it runs on: it reads the menu items of every compiled nib below the
roots (both NIBArchive and keyed-archive nibs) and the menu definitions of
Xcode's plug-ins (.xcplugindata), and collects each item's key and
modifiers. It reads only what is on disk: menus that an app builds in code,
and other apps, are not seen. docs/ux.md §3 records the last measurement.

`free` prints, for Control-Shift-Command, Option-Shift-Command and
Control-Option-Shift-Command, the letters no scanned menu uses. `who` prints
the apps and menu items that use one key with the modifiers given as a
comma-separated list of ctrl, opt, shift and cmd, for example
`who n ctrl,shift,cmd` or `who f18 ctrl,shift,cmd`. KEY is a character or a
function key from F1 to F35. The roots default to /Applications,
/System/Applications and /System/Library/CoreServices.
"""

import os
import plistlib
import string
import struct
import sys

SHIFT, CONTROL, OPTION, COMMAND = 1 << 17, 1 << 18, 1 << 19, 1 << 20
DEFAULT_ROOTS = ["/Applications", "/System/Applications", "/System/Library/CoreServices"]
MODIFIER_SETS = [("ctrl", "shift", "cmd"), ("opt", "shift", "cmd"), ("ctrl", "opt", "shift", "cmd")]


def varint(data, i):
    value = shift = 0
    while True:
        byte = data[i]
        i += 1
        value |= (byte & 0x7F) << shift
        shift += 7
        if byte & 0x80:
            return value, i


def nibarchive_items(data):
    """Yields (key, mask, title) of the menu items of a NIBArchive nib."""
    oc, oo, kc, ko, vc, vo, cc, co = struct.unpack_from("<8I", data, 18)
    keys = []
    i = ko
    for _ in range(kc):
        n, i = varint(data, i)
        keys.append(data[i : i + n].decode("utf-8", "replace"))
        i += n
    classes = []
    i = co
    for _ in range(cc):
        n, i = varint(data, i)
        extra, i = varint(data, i)
        i += 4 * extra
        classes.append(data[i : i + n].rstrip(b"\0").decode("utf-8", "replace"))
        i += n
    sizes = {0: ("<b", 1), 1: ("<h", 2), 2: ("<i", 4), 3: ("<q", 8), 6: ("<f", 4), 7: ("<d", 8)}
    values = []
    i = vo
    for _ in range(vc):
        k, i = varint(data, i)
        kind = data[i]
        i += 1
        if kind in sizes:
            fmt, size = sizes[kind]
            value = struct.unpack_from(fmt, data, i)[0]
            i += size
        elif kind in (4, 5):
            value = kind == 4
        elif kind == 8:
            n, i = varint(data, i)
            value = data[i : i + n]
            i += n
        elif kind == 9:
            value = None
        elif kind == 10:
            value = ("ref", struct.unpack_from("<I", data, i)[0])
            i += 4
        else:
            raise ValueError(f"unknown value type {kind}")
        values.append((keys[k], value))
    objects = []
    i = oo
    for _ in range(oc):
        c, i = varint(data, i)
        start, i = varint(data, i)
        count, i = varint(data, i)
        objects.append((classes[c], dict(values[start : start + count])))

    def text(value):
        if isinstance(value, tuple):
            raw = objects[value[1]][1].get("NS.bytes")
            if isinstance(raw, bytes):
                return raw.decode("utf-8", "replace")
        if isinstance(value, bytes):
            return value.decode("utf-8", "replace")
        return None

    for _, fields in objects:
        if "NSKeyEquiv" in fields:
            yield text(fields.get("NSKeyEquiv")), fields.get("NSKeyEquivModMask", 0), text(fields.get("NSTitle"))


def keyed_items(data):
    """Yields (key, mask, title) of the menu items of a keyed-archive nib."""
    objects = plistlib.loads(data).get("$objects", [])

    def deref(value):
        value = objects[value.data] if isinstance(value, plistlib.UID) else value
        return value.get("NS.string") if isinstance(value, dict) else value

    for item in objects:
        if isinstance(item, dict) and "NSKeyEquiv" in item:
            yield deref(item["NSKeyEquiv"]), item.get("NSKeyEquivModMask", 0), deref(item.get("NSTitle"))


def nib_items(path):
    with open(path, "rb") as file:
        data = file.read()
    if data.startswith(b"NIBArchive"):
        yield from nibarchive_items(data)
    elif data.startswith(b"bplist00"):
        yield from keyed_items(data)


def modifiers(key, mask):
    found = set()
    if mask & CONTROL:
        found.add("ctrl")
    if mask & OPTION:
        found.add("opt")
    if mask & COMMAND:
        found.add("cmd")
    # An uppercase letter as the key equivalent means Shift.
    if mask & SHIFT or (key.isalpha() and key.isupper()):
        found.add("shift")
    return frozenset(found)


def plugin_items(path):
    """Yields (key, modifiers, title) of the menu definitions of an Xcode plug-in."""
    try:
        with open(path, "rb") as file:
            root = plistlib.load(file)
    except Exception:
        return
    stack = [root]
    while stack:
        node = stack.pop()
        if isinstance(node, dict):
            key = node.get("keyEquivalent")
            if isinstance(key, str) and key:
                # A key without a character of its own is spelled in hex,
                # 0xF709 for F6 or 0x000d for Return.
                if len(key) > 2 and key[:2].lower() == "0x":
                    try:
                        key = chr(int(key, 16))
                    except ValueError:
                        pass
                found = {"cmd"} if node.get("useCommandKey", "true") == "true" else set()
                for flag, name in (("useShiftKey", "shift"), ("useOptionKey", "opt"), ("useControlKey", "ctrl")):
                    if node.get(flag) == "true":
                        found.add(name)
                if key.isalpha() and key.isupper():
                    found.add("shift")
                yield key, frozenset(found), node.get("title")
            stack.extend(node.values())
        elif isinstance(node, list):
            stack.extend(node)


def app_name(path):
    return path.split(".app/")[0].split("/")[-1] if ".app/" in path else path


def scan(roots):
    """Maps (letter, modifiers) to the set of (app, title) that use it."""
    used = {}
    for root in roots:
        for directory, _, files in os.walk(root):
            for name in files:
                path = os.path.join(directory, name)
                if name.endswith(".nib") or directory.endswith(".nib"):
                    try:
                        items = [(key, modifiers(key, mask), title) for key, mask, title in nib_items(path) if key]
                    except Exception:
                        continue
                elif name.endswith(".xcplugindata"):
                    items = list(plugin_items(path))
                else:
                    continue
                for key, found, title in items:
                    if len(key) == 1:
                        used.setdefault((key.lower(), found), set()).add((app_name(path), title or ""))
    return used


def main(argv):
    if len(argv) >= 2 and argv[1] == "free":
        used = scan(argv[2:] or DEFAULT_ROOTS)
        for mods in MODIFIER_SETS:
            free = [c.upper() for c in string.ascii_lowercase if (c, frozenset(mods)) not in used]
            print("+".join(mods), "free letters:", "".join(free))
        return 0
    if len(argv) >= 4 and argv[1] == "who":
        key, mods = argv[2].lower(), frozenset(argv[3].split(","))
        if len(key) > 1 and key[0] == "f" and key[1:].isdigit() and 1 <= int(key[1:]) <= 35:
            # AppKit's private-use characters: NSF1FunctionKey is U+F704.
            key = chr(0xF703 + int(key[1:]))
        used = scan(argv[4:] or DEFAULT_ROOTS)
        for app, title in sorted(used.get((key, mods), ())):
            print(app, title, sep="\t")
        return 0
    print(__doc__.strip(), file=sys.stderr)
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv))
