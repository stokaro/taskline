"""Measure two fresh, consecutive full runs on the operator's reference Mac."""

import json
import os
from pathlib import Path
import platform
import re
import shutil
import subprocess
import tempfile

# Provisional thresholds from docs/ux.md §8 and docs/product.md, in ms.
BUDGETS = {"menu-open": 150, "search": 200, "open-quickly": 200, "context-card": 150,
           "action-panel": 100, "action-capture": 100, "action-complete": 100,
           "action-undo": 100, "action-park": 100, "action-seen": 100, "action-conflicts": 200}
EVIDENCE = Path("build/evidence")


def measure(summary):
    observations = {}
    for line in summary.splitlines():
        match = re.fullmatch(r"([a-z-]+) warm p50 [0-9.]+ ms, p95 ([0-9.]+) ms, "
                             r"max [0-9.]+ ms \(([0-9]+) (?:samples|searches|openings)\)", line)
        if not match or match[1] not in BUDGETS:
            continue
        name, value, count = match.groups()
        if name in observations or int(count) < 30:
            raise ValueError(f"{name}: expected one series of at least 30 warm observations")
        observations[name] = {"p95_ms": float(value), "samples": int(count)}
    missing = BUDGETS.keys() - observations.keys()
    if missing:
        raise ValueError(f"missing series: {sorted(missing)}")
    return observations


def evaluate(first, second):
    if first["host"] != second["host"] or first["tree"] != second["tree"]:
        raise ValueError("the Mac, toolchain or source tree changed between runs")
    if first["finished_at"] >= second["finished_at"]:
        raise ValueError("expected two distinct, ordered runs")
    results = {}
    for name, limit in BUDGETS.items():
        values = [run["measurements"][name]["p95_ms"] for run in (first, second)]
        results[name] = {"limit_ms": limit, "p95_ms": values,
                         "exceeded_twice": all(value >= limit for value in values)}
    return results


def run_pair(root, revision, tree):
    root.mkdir()
    host = None
    env = dict(os.environ, NATIVE_REMEASURE="1", NATIVE_PERF_SIZES="0 1000 10000",
               NATIVE_PERF_RUNS="5", NATIVE_PERF_IDLE="60")
    for mode, files in (("full", ("source-build.json", "performance.txt", "performance-samples.txt")),
                        ("ui", ("ui-metrics.txt", "ui-metrics.log"))):
        subprocess.run(["scripts/native-check.sh", mode, "--no-post"], check=True, env=env)
        record = EVIDENCE / f"native-{mode}-{tree}.json"
        data = json.loads(record.read_text())
        if (data["commit"], data["tree"], data["mode"], data["state"], data["skipped"]) != (
                revision, tree, mode, "success", 0):
            raise ValueError(f"incomplete {mode} run or different checkout")
        if host is not None and data["host"] != host:
            raise ValueError("host or toolchain changed during a run")
        host = data["host"]
        shutil.copyfile(record, root / f"{mode}.json")
        for filename in files:
            shutil.copyfile(EVIDENCE / f"native-{mode}-{tree}" / filename, root / filename)
    return {"host": host, "tree": tree, "finished_at": data["finished_at"],
            "measurements": measure((root / "ui-metrics.txt").read_text())}


def main():
    if platform.system() != "Darwin" or platform.machine() != "arm64":
        raise SystemExit("use the designated Apple Silicon reference Mac")
    if os.environ.get("NATIVE_UI_ONLY"):
        raise SystemExit("a subset cannot supply release measurements")
    revision, tree = subprocess.check_output(
        ["git", "rev-parse", "HEAD", "HEAD^{tree}"], text=True).split()
    EVIDENCE.mkdir(exist_ok=True, parents=True)
    root = Path(tempfile.mkdtemp(prefix=f"reference-{tree[:12]}-", dir=EVIDENCE))
    print(f"Writing local measurements to {root}", flush=True)
    runs = [run_pair(root / str(n), revision, tree) for n in (1, 2)]
    checks = evaluate(*runs)
    report = {"commit": revision, "runs": runs, "interaction_budgets": checks}
    encoded = json.dumps(report, indent=2, sort_keys=True)
    (root / "interactions.json").write_text(encoded + "\n")
    print(encoded)
    failed = [name for name, record in checks.items() if record["exceeded_twice"]]
    if failed:
        raise SystemExit(f"over budget in both runs: {', '.join(failed)}")


if __name__ == "__main__":
    main()
