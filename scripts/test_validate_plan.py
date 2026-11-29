#!/usr/bin/env python3
"""Tests which Markdown files scripts/validate_plan.py reads (stdlib only).

Run: python3 -I scripts/test_validate_plan.py
"""

from __future__ import annotations

import importlib.util
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from unittest import mock

SCRIPTS = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("validate_plan", SCRIPTS / "validate_plan.py")
assert spec is not None and spec.loader is not None
validate_plan = importlib.util.module_from_spec(spec)
spec.loader.exec_module(validate_plan)

BROKEN = "See [the guide](missing.md).\n"


class MarkdownFilesTest(unittest.TestCase):
    def setUp(self) -> None:
        # Neither the machine's nor the user's git configuration, such as a
        # global excludes file, may decide what the checks read.
        env = mock.patch.dict(os.environ, {"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull})
        env.start()
        self.addCleanup(env.stop)
        self.root = Path(tempfile.mkdtemp()).resolve()
        self.addCleanup(shutil.rmtree, self.root)

    def write(self, relative: str, text: str) -> None:
        path = self.root / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text, encoding="utf-8")

    def git(self, *args: str) -> None:
        subprocess.run(["git", "-C", str(self.root), *args], check=True, capture_output=True)

    def checkout(self) -> None:
        """Make root a git checkout with this repository's ignore rules."""
        self.git("init", "-q")
        shutil.copyfile(SCRIPTS.parent / ".gitignore", self.root / ".gitignore")

    def check(self) -> tuple[int, list[str]]:
        errors: list[str] = []
        return validate_plan.validate_markdown(self.root, errors), errors

    def test_untracked_build_output_is_not_read(self) -> None:
        self.checkout()
        self.write("docs/guide.md", "Read [the other guide](other.md).\n")
        self.write("docs/other.md", "Nothing here.\n")
        self.git("add", "docs")
        self.write("build/native/SourcePackages/checkouts/KeyboardShortcuts/readme.md", BROKEN)
        self.write("apps/macos/DerivedData/notes.md", BROKEN)
        self.assertEqual(self.check(), (2, []))

    def test_a_tracked_file_with_a_broken_link_fails(self) -> None:
        self.checkout()
        self.write("docs/guide.md", BROKEN)
        self.git("add", "docs")
        count, errors = self.check()
        self.assertEqual(count, 1)
        self.assertEqual(errors, ["docs/guide.md:1: missing local link target: missing.md"])

    def test_a_tracked_file_under_build_is_read(self) -> None:
        self.checkout()
        self.write("build/notes.md", BROKEN)
        self.git("add", "-f", "build/notes.md")
        self.assertEqual(self.check(), (1, ["build/notes.md:1: missing local link target: missing.md"]))

    def test_a_new_file_is_read_before_it_is_added(self) -> None:
        self.checkout()
        self.write("docs/new.md", BROKEN)
        self.assertEqual(self.check(), (1, ["docs/new.md:1: missing local link target: missing.md"]))

    def test_a_tracked_file_deleted_from_the_work_tree_is_skipped(self) -> None:
        self.checkout()
        self.write("docs/gone.md", "Nothing here.\n")
        self.git("add", "docs")
        (self.root / "docs/gone.md").unlink()
        self.assertEqual(self.check(), (0, []))

    def test_outside_a_checkout_the_walk_skips_build_output(self) -> None:
        # The temporary directory may lie inside some other checkout; root is
        # not its top level, so the walk still applies.
        self.write("docs/guide.md", BROKEN)
        self.write("build/readme.md", BROKEN)
        self.write("DerivedData/readme.md", BROKEN)
        self.write("node_modules/pkg/readme.md", BROKEN)
        self.assertEqual(self.check(), (1, ["docs/guide.md:1: missing local link target: missing.md"]))


if __name__ == "__main__":
    unittest.main()
