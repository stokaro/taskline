#!/usr/bin/env python3
"""Validate Taskline's planning catalog and local documentation (stdlib only).

This checks documentation/catalog consistency. It does not run application tests
or prove that an issue exists remotely. --require-published checks the complete
locally recorded GitHub issue mapping after publication.
"""

from __future__ import annotations

import argparse
from collections import Counter
import importlib.util
import json
import os
from pathlib import Path
import re
import subprocess
import sys
from urllib.parse import unquote, urlsplit


def unique_object(pairs: list[tuple[str, object]]) -> dict[str, object]:
    result: dict[str, object] = {}
    for key, value in pairs:
        if key in result:
            raise ValueError(f"duplicate JSON key: {key}")
        result[key] = value
    return result


def read_json(path: Path, errors: list[str]) -> dict:
    try:
        value = json.loads(path.read_text(encoding="utf-8"), object_pairs_hook=unique_object)
        if not isinstance(value, dict):
            raise ValueError("top-level value must be an object")
        return value
    except (OSError, UnicodeError, ValueError) as exc:
        errors.append(f"{path.name}: {exc}")
        return {}


def strings(value: object, context: str, errors: list[str], *, nonempty: bool = False) -> list[str]:
    if not isinstance(value, list) or any(not isinstance(x, str) or not x.strip() for x in value):
        errors.append(f"{context}: expected a list of nonempty strings")
        return []
    if nonempty and not value:
        errors.append(f"{context}: list must not be empty")
    if len(set(value)) != len(value):
        errors.append(f"{context}: duplicate entries")
    return value


def contained_file(root: Path, relative: str, context: str, errors: list[str]) -> None:
    candidate = (root / relative).resolve()
    try:
        candidate.relative_to(root)
    except ValueError:
        errors.append(f"{context}: path escapes repository: {relative}")
        return
    if not candidate.is_file():
        errors.append(f"{context}: missing file: {relative}")


def validate_catalog(root: Path, catalog: dict, errors: list[str]) -> dict[str, dict]:
    if catalog.get("schema_version") != 1:
        errors.append("backlog: unsupported or missing schema_version")
    if not re.fullmatch(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+", str(catalog.get("repository", ""))):
        errors.append("backlog: invalid repository owner/name")
    requirements = catalog.get("requirements", [])
    raw_items = catalog.get("items", [])
    if not isinstance(requirements, list) or not requirements:
        errors.append("backlog: requirements must be a nonempty list")
        requirements = []
    if not isinstance(raw_items, list) or not raw_items:
        errors.append("backlog: items must be a nonempty list")
        raw_items = []

    req_ids: set[str] = set()
    for row in requirements:
        if not isinstance(row, dict) or not re.fullmatch(r"R\d+", str(row.get("id", ""))):
            errors.append("backlog: invalid requirement record/id")
            continue
        key = row["id"]
        if key in req_ids:
            errors.append(f"backlog: duplicate requirement {key}")
        req_ids.add(key)
        if not isinstance(row.get("description"), str) or not row["description"].strip():
            errors.append(f"{key}: missing description")

    items: dict[str, dict] = {}
    for row in raw_items:
        if not isinstance(row, dict) or not isinstance(row.get("id"), str):
            errors.append("backlog: invalid item record/id")
            continue
        key = row["id"]
        if key in items:
            errors.append(f"backlog: duplicate item {key}")
            continue
        items[key] = row

    covered: set[str] = set()
    graph: dict[str, list[str]] = {}
    epics: dict[int, str] = {}
    membership: Counter[str] = Counter()
    for key, row in items.items():
        kind, phase = row.get("kind"), row.get("phase")
        valid_phase = type(phase) is int and phase in range(1, 5)
        if not valid_phase:
            errors.append(f"{key}: phase must be 1..4")
        if kind not in ("epic", "task"):
            errors.append(f"{key}: kind must be epic or task")
        if valid_phase:
            expected = rf"E{phase}" if kind == "epic" else rf"P{phase}-\d{{2}}"
            if not re.fullmatch(expected, key):
                errors.append(f"{key}: ID disagrees with kind/phase")
            stage = row.get("stage", "")
            if kind == "epic" and stage != f"P{phase}":
                errors.append(f"{key}: invalid epic stage")
            if kind == "task" and not re.fullmatch(rf"{phase}[A-Z]", str(stage)):
                errors.append(f"{key}: invalid task stage")
        for field in ("title", "outcome", "area"):
            if not isinstance(row.get(field), str) or not row[field].strip():
                errors.append(f"{key}: missing {field}")
        for field in ("acceptance", "verification", "labels"):
            strings(row.get(field), f"{key}.{field}", errors, nonempty=True)
        refs = strings(row.get("requirements"), f"{key}.requirements", errors, nonempty=True)
        for ref in refs:
            if ref not in req_ids:
                errors.append(f"{key}: unknown requirement {ref}")
        if kind == "task":
            covered.update(refs)
        dependencies = strings(row.get("dependencies"), f"{key}.dependencies", errors)
        graph[key] = dependencies
        for dep in dependencies:
            if dep == key:
                errors.append(f"{key}: self dependency")
            if dep not in items:
                errors.append(f"{key}: unknown dependency {dep}")
            elif valid_phase and type(items[dep].get("phase")) is int and items[dep]["phase"] > phase:
                errors.append(f"{key}: dependency {dep} is in a future phase")
            elif (valid_phase and kind == "task" and items[dep].get("kind") == "task"
                  and items[dep].get("phase") == phase
                  and re.fullmatch(rf"{phase}[A-Z]", str(row.get("stage", "")))
                  and re.fullmatch(rf"{phase}[A-Z]", str(items[dep].get("stage", "")))
                  and items[dep]["stage"] > row["stage"]):
                errors.append(f"{key}: dependency {dep} is in a later increment")
        for document in strings(row.get("documents"), f"{key}.documents", errors, nonempty=True):
            contained_file(root, document, key, errors)
        if kind == "epic":
            if valid_phase:
                if phase in epics:
                    errors.append(f"phase {phase}: multiple epics")
                epics[phase] = key
            for child in strings(row.get("children"), f"{key}.children", errors, nonempty=True):
                membership[child] += 1
                if child not in items:
                    errors.append(f"{key}: unknown child {child}")
                elif items[child].get("kind") != "task" or items[child].get("phase") != phase:
                    errors.append(f"{key}: child {child} is not a task in this phase")
        elif "children" in row:
            errors.append(f"{key}: only epics can declare children")
    for phase in range(1, 5):
        if phase not in epics:
            errors.append(f"phase {phase}: missing epic")
    for key, row in items.items():
        if row.get("kind") == "task" and membership[key] != 1:
            errors.append(f"{key}: must belong to exactly one epic (found {membership[key]})")
    for req in sorted(req_ids - covered):
        errors.append(f"{req}: no task implements this requirement")

    visiting: set[str] = set()
    visited: set[str] = set()

    def visit(key: str, path: list[str]) -> None:
        if key in visiting:
            errors.append("dependency cycle: " + " -> ".join(path + [key]))
            return
        if key in visited:
            return
        visiting.add(key)
        for dep in graph.get(key, []):
            if dep in items:
                visit(dep, path + [key])
        visiting.remove(key)
        visited.add(key)

    for key in items:
        visit(key, [])
    return items


# Directories the walk outside a git checkout skips: dependencies and build
# output, whose Markdown is not ours.
SKIPPED_DIRECTORIES = {".git", "node_modules", ".build", "build", "DerivedData", "vendor", ".venv"}


def markdown_files(root: Path) -> list[Path]:
    """Return the Markdown files under root that git would track.

    In a git checkout whose top level is root, these are the tracked files,
    wherever they are, and the untracked ones .gitignore does not exclude.
    Generated output, such as the package readmes native-check leaves under
    build/, is not read. Outside such a checkout, it walks the tree and
    skips SKIPPED_DIRECTORIES.
    """
    listed = None
    try:
        top = subprocess.run(["git", "-C", str(root), "rev-parse", "--show-toplevel"],
                             capture_output=True, text=True, check=True).stdout.strip()
        if Path(top).resolve() == root:
            listed = subprocess.run(["git", "-C", str(root), "ls-files", "-z", "--cached", "--others",
                                     "--exclude-standard", "--", "*.md"], capture_output=True, check=True).stdout
    except (OSError, subprocess.CalledProcessError):
        listed = None
    if listed is None:
        found = (path for path in root.rglob("*.md")
                 if not any(part in SKIPPED_DIRECTORIES for part in path.relative_to(root).parts))
    else:
        found = (root / os.fsdecode(name) for name in listed.split(b"\0") if name)
    # A tracked file deleted from the work tree is listed but has no text.
    return sorted({path for path in found if path.is_file()})


def validate_markdown(root: Path, errors: list[str]) -> int:
    count = 0
    for path in markdown_files(root):
        count += 1
        fence: tuple[str, int, int] | None = None
        try:
            lines = path.read_text(encoding="utf-8").splitlines()
        except (OSError, UnicodeError) as exc:
            errors.append(f"{path.relative_to(root)}: {exc}")
            continue
        for number, line in enumerate(lines, 1):
            match = re.match(r"^ {0,3}(`{3,}|~{3,})(.*)$", line)
            if match:
                run, suffix = match.groups()
                if fence is None:
                    fence = (run[0], len(run), number)
                elif run[0] == fence[0] and len(run) >= fence[1] and not suffix.strip():
                    fence = None
                continue
            if fence is not None:
                continue
            prose = re.sub(r"(`+).*?\1", "", line)
            targets = re.findall(r"!?\[[^\]\n]*\]\(\s*(<[^>\n]+>|[^\s)]+)", prose)
            definition = re.match(r"^ {0,3}\[[^\]]+\]:\s*(<[^>]+>|\S+)", prose)
            if definition:
                targets.append(definition[1])
            for target in targets:
                target = target.removeprefix("<").removesuffix(">")
                try:
                    parsed = urlsplit(target)
                except ValueError:
                    errors.append(f"{path.relative_to(root)}:{number}: malformed link {target}")
                    continue
                if parsed.scheme or parsed.netloc or not parsed.path:
                    continue
                local = unquote(parsed.path)
                destination = ((root / local.lstrip("/")) if local.startswith("/") else path.parent / local).resolve()
                try:
                    destination.relative_to(root)
                except ValueError:
                    errors.append(f"{path.relative_to(root)}:{number}: link escapes repository: {target}")
                    continue
                if not destination.exists():
                    errors.append(f"{path.relative_to(root)}:{number}: missing local link target: {target}")
        if fence is not None:
            errors.append(f"{path.relative_to(root)}:{fence[2]}: unclosed fenced code block")
    return count


def validate_published(root: Path, catalog: dict, items: dict[str, dict], required: bool, errors: list[str]) -> int:
    path = root / "planning/github-issues.json"
    if not path.exists():
        if required:
            errors.append("github-issues.json: publication mapping is required")
        return 0
    data = read_json(path, errors)
    if data.get("repository") != catalog.get("repository"):
        errors.append("github-issues.json: repository differs from backlog")
    mapping = data.get("issues")
    if not isinstance(mapping, dict):
        errors.append("github-issues.json: issues must be an object")
        return 0
    numbers: set[int] = set()
    urls: set[str] = set()
    for key, row in mapping.items():
        if key not in items:
            errors.append(f"github-issues.json: unknown catalog item {key}")
        if not isinstance(row, dict):
            errors.append(f"github-issues.json: malformed record {key}")
            continue
        number, url = row.get("number"), row.get("url")
        if type(number) is not int or number <= 0:
            errors.append(f"{key}: invalid GitHub issue number")
            continue
        expected = f"https://github.com/{catalog.get('repository')}/issues/{number}"
        if url != expected:
            errors.append(f"{key}: issue URL does not match repository/number")
        if number in numbers or (isinstance(url, str) and url in urls):
            errors.append(f"{key}: duplicate GitHub issue number or URL")
        numbers.add(number)
        if isinstance(url, str):
            urls.add(url)
    if required:
        missing = sorted(set(items) - set(mapping))
        if missing:
            errors.append("github-issues.json: missing published items: " + ", ".join(missing))
    return len(mapping)


def validate_rendering(root: Path, items: dict[str, dict], errors: list[str]) -> None:
    """Render every published item's issue text to catch template or mapping breakage."""
    script = root / "scripts/render_issue.py"
    spec = importlib.util.spec_from_file_location("render_issue", script)
    if spec is None or spec.loader is None:
        errors.append("render_issue.py: cannot load")
        return
    module = importlib.util.module_from_spec(spec)
    sys.dont_write_bytecode = True  # keep the working tree clean when loading by path
    try:
        spec.loader.exec_module(module)
    except (OSError, ImportError, SyntaxError) as exc:
        errors.append(f"render_issue.py: cannot load: {exc}")
        return
    try:
        plan = module.Plan(root)
    except module.RenderError as exc:
        errors.append(f"render_issue.py: {exc}")
        return
    for key in items:
        try:
            plan.title(key)
            plan.body(key)
        except (module.RenderError, KeyError, TypeError) as exc:
            errors.append(f"{key}: issue text does not render: {exc}")


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", type=Path, default=Path(__file__).resolve().parents[1])
    parser.add_argument("--require-published", action="store_true")
    args = parser.parse_args()
    root = args.root.resolve()
    errors: list[str] = []
    catalog = read_json(root / "planning/backlog.json", errors)
    items = validate_catalog(root, catalog, errors)
    markdown_count = validate_markdown(root, errors)
    published = validate_published(root, catalog, items, args.require_published, errors)
    if args.require_published and not errors:
        validate_rendering(root, items, errors)
    if errors:
        for error in dict.fromkeys(errors):
            print("ERROR: " + error, file=sys.stderr)
        print(f"Plan validation failed: {len(set(errors))} error(s).", file=sys.stderr)
        return 1
    epics = sum(row.get("kind") == "epic" for row in items.values())
    print(f"Plan validation passed: {len(items)} items ({epics} epics, {len(items) - epics} tasks), "
          f"{len(catalog.get('requirements', []))} covered requirements, {markdown_count} Markdown files, "
          f"{published}/{len(items)} recorded GitHub issues.")
    checks = ["catalog references", "dependency DAG", "phase ordering", "epic membership", "local link targets", "code fences"]
    if args.require_published:
        checks.append("issue rendering")
    print("Checked " + ", ".join(checks[:-1]) + " and " + checks[-1] + ".")
    print("This is planning validation, not application or remote GitHub verification.")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
