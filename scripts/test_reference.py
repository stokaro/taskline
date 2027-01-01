"""Tests for the reference interaction scorer with synthetic observations."""

import importlib.util
from pathlib import Path
import unittest

spec = importlib.util.spec_from_file_location("reference", Path(__file__).with_name("reference.py"))
reference = importlib.util.module_from_spec(spec)
spec.loader.exec_module(reference)


def report(number, capture):
    lines = ["search cold max 2000.0 ms (1 launches)"]
    for name, limit in reference.BUDGETS.items():
        unit = {"search": "searches", "menu-open": "openings"}.get(name, "samples")
        value = capture if name == "action-capture" else limit - 0.1
        lines.append(f"{name} warm p50 13.0 ms, p95 {value} ms, max 250.0 ms (30 {unit})")
    return {"host": {"model": "Test"}, "tree": "same", "finished_at": number,
            "measurements": reference.measure("\n".join(lines))}


class ReferenceTests(unittest.TestCase):
    def test_only_two_consecutive_misses_fail(self):
        for first, second, fail in ((99.9, 100, False), (170, 80, False), (100, 103, True)):
            results = reference.evaluate(report(1, first), report(2, second))
            failed = {name for name, value in results.items() if value["exceeded_twice"]}
            self.assertEqual(failed, {"action-capture"} if fail else set())

    def test_refuse_different_or_repeated_runs(self):
        for field in ("tree", "host", "finished_at"):
            second = report(2, 99)
            second[field] = 1
            with self.assertRaises(ValueError):
                reference.evaluate(report(1, 99), second)

    def test_require_complete_series(self):
        with self.assertRaisesRegex(ValueError, "missing series"):
            reference.measure("")
        line = "action-park warm p50 2.3 ms, p95 90.0 ms, max 144.1 ms (30 samples)"
        with self.assertRaisesRegex(ValueError, "at least 30"):
            reference.measure(line.replace("(30", "(29"))
        with self.assertRaisesRegex(ValueError, "one series"):
            reference.measure(line + "\n" + line)


if __name__ == "__main__":
    unittest.main()
