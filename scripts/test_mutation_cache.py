"""Check cache eviction without filling a test machine's disk."""

import base64
import hashlib
import importlib.util
import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch


spec = importlib.util.spec_from_file_location("mutation_cache", Path(__file__).with_name("mutation-cache.py"))
mutation_cache = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mutation_cache)


def digest(value):
    return base64.b64encode(hashlib.sha256(value).digest()).decode("ascii")


class MutationCacheTests(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.directory = Path(scratch.name)
        self.root = self.directory / "mutation"
        self.root.mkdir()
        self.build = self.root / "build"
        self.build.mkdir()
        self.entry = self.build / "cached-output"
        self.entry.write_text("mutation build", encoding="utf-8")
        self.other_cache = self.directory / "unrelated-cache"
        self.other_cache.write_text("user data", encoding="utf-8")
        self.action = digest(b"build action")
        self.payload = b"compiled output\x00\xff"
        self.output = digest(self.payload)

    def exchange(self, capacity, *values):
        source = io.BytesIO(b"".join(
            json.dumps(value).encode() + (b"\n\n" if isinstance(value, dict) else b"\n")
            for value in values
        ))
        sink = io.BytesIO()
        with patch.object(mutation_cache, "remaining_bytes", side_effect=capacity):
            mutation_cache.run(self.root, source, sink, reserve=1)
        return [json.loads(line) for line in sink.getvalue().splitlines()]

    def test_retains_cache_when_space_is_available(self):
        self.exchange([1])
        self.assertTrue(self.entry.exists())

    def test_clears_only_the_build_cache(self):
        self.exchange([0, 0, 1])
        self.assertTrue(self.build.is_dir())
        self.assertTrue(self.other_cache.exists())
        self.assertFalse(self.entry.exists())

    def test_fails_before_running_go_when_the_disk_is_still_full(self):
        with self.assertRaisesRegex(OSError, "insufficient disk space"):
            self.exchange([0, 0, 0])

    def test_get_after_put_returns_the_original_bytes_across_processes(self):
        get = {"ID": 3, "Command": "get", "ActionID": self.action}
        put = {"ID": 7, "Command": "put", "ActionID": self.action,
               "OutputID": self.output, "BodySize": len(self.payload)}
        close = {"ID": 9, "Command": "close"}
        before = self.exchange([1], get, put, base64.b64encode(self.payload).decode("ascii"), close)
        self.assertEqual(before[0], {"ID": 0, "KnownCommands": ["get", "put", "close"]})
        self.assertEqual(before[1], {"ID": 3, "Miss": True})
        self.assertEqual(before[3], {"ID": 9})
        after = self.exchange([1], get, close)
        self.assertEqual(after[1]["OutputID"], self.output)
        self.assertEqual(after[1]["Size"], len(self.payload))
        self.assertEqual(after[1]["DiskPath"], before[2]["DiskPath"])
        self.assertEqual(Path(after[1]["DiskPath"]).read_bytes(), self.payload)


if __name__ == "__main__":
    unittest.main()
