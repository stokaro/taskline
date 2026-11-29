#!/usr/bin/env python3
"""Check the app's String Catalog against the strings the compiler extracted.

Usage: scripts/check-string-catalog.py <catalog.xcstrings> <intermediates-dir>

The intermediates directory is the Xcode build directory of the app target
(.../Taskline.build); the compiler writes one .stringsdata file per source
file below it. xcodebuild does not update the catalog from them, so this
check is what keeps the two in step. It fails when:

- the source language is not en, or a language other than en and ru appears;
- a key lacks a translated, non-empty ru value;
- a translation's format specifiers differ from those of the key;
- the code uses a key that the catalog lacks, or the catalog keeps a key the
  code no longer uses (a key marked "manual" may stay unused);
- the build extracted no strings at all, which means it did not run.

Only the Localizable table is checked; the app has no other.
"""

import json
import pathlib
import re
import sys

LANGUAGES = {"en", "ru"}
TABLE = "Localizable"
# printf conversions as Foundation formats them, with an optional position.
SPECIFIER = re.compile(
    r"%(?:(?P<pos>\d+)\$)?[-+ #0']*\d*(?:\.\d+)?(?P<conv>(?:hh|h|ll|l|q|z|t|j|L)?[@dDiuUxXoOfFeEgGcCsSpaA])"
)


def specifiers(text):
    """Maps the argument position of each conversion to its conversion."""
    found = {}
    order = 0
    for match in SPECIFIER.finditer(text.replace("%%", "")):
        if match["pos"]:
            pos = int(match["pos"])
        else:
            order += 1
            pos = order
        found[pos] = match["conv"]
    return found


def extracted_keys(root):
    keys = {}
    for path in sorted(root.rglob("*.stringsdata")):
        data = json.loads(path.read_text(encoding="utf-8"))
        for entry in data.get("tables", {}).get(TABLE, []):
            keys.setdefault(entry["key"], data.get("source", str(path)))
    return keys


def check(catalog_path, root):
    problems = []
    catalog = json.loads(catalog_path.read_text(encoding="utf-8"))
    if catalog.get("sourceLanguage") != "en":
        problems.append(f"source language is {catalog.get('sourceLanguage')!r}, not 'en'")
    strings = catalog.get("strings", {})

    for key, entry in sorted(strings.items()):
        localizations = entry.get("localizations", {})
        for language in sorted(set(localizations) - LANGUAGES):
            problems.append(f"{key!r}: unexpected language {language!r}")
        if entry.get("shouldTranslate") is False:
            continue
        unit = localizations.get("ru", {}).get("stringUnit")
        if "variations" in localizations.get("ru", {}):
            problems.append(f"{key!r}: ru uses variations, which this check does not read yet")
            continue
        if not unit or unit.get("state") != "translated" or not unit.get("value", "").strip():
            problems.append(f"{key!r}: no translated ru value")
            continue
        source = localizations.get("en", {}).get("stringUnit", {}).get("value", key)
        if specifiers(source) != specifiers(unit["value"]):
            problems.append(
                f"{key!r}: ru format specifiers {specifiers(unit['value'])} differ from {specifiers(source)}"
            )

    used = extracted_keys(root)
    if not used:
        problems.append(f"no extracted strings below {root}; build the app first")
        return problems, len(strings), 0
    for key in sorted(set(used) - set(strings)):
        problems.append(f"{key!r} (used in {used[key]}) is missing from the catalog")
    for key in sorted(set(strings) - set(used)):
        if strings[key].get("extractionState") != "manual":
            problems.append(f"{key!r} is in the catalog but no longer used")
    return problems, len(strings), len(used)


def main(argv):
    if len(argv) != 3:
        print(__doc__.strip().splitlines()[2], file=sys.stderr)
        return 2
    problems, total, used = check(pathlib.Path(argv[1]), pathlib.Path(argv[2]))
    for problem in problems:
        print(f"check-string-catalog: {problem}", file=sys.stderr)
    if problems:
        return 1
    print(f"check-string-catalog: {total} keys, {used} used, all translated to ru")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
