#!/usr/bin/env python3
"""Render the GitHub issue title and body for one backlog item.

The output is the canonical issue text derived from planning/backlog.json and
planning/github-issues.json. The body is written without a trailing newline,
exactly as GitHub stores it. Publishing stays a separate, explicit step:

    python3 scripts/render_issue.py P1-16 --body > /tmp/body.md
    gh issue edit "$(python3 scripts/render_issue.py P1-16 --number)" \\
        --title "$(python3 scripts/render_issue.py P1-16 --title)" --body-file /tmp/body.md

The script reads local files only and never contacts GitHub.
"""

from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path

STATUS_LINE = "Status: planned; no implementation or passing application tests are claimed."


class RenderError(Exception):
    """The catalog or publication mapping cannot produce the requested text."""


class Plan:
    def __init__(self, root: Path) -> None:
        try:
            self.catalog = json.loads((root / "planning" / "backlog.json").read_text(encoding="utf-8"))
            publication = json.loads((root / "planning" / "github-issues.json").read_text(encoding="utf-8"))
            self.items = {item["id"]: item for item in self.catalog["items"]}
            self.numbers = {key: value["number"] for key, value in publication["issues"].items()}
        except (OSError, ValueError, KeyError, TypeError) as exc:
            raise RenderError(f"cannot read the plan under {root}: {exc}") from exc

    def item(self, item_id: str) -> dict:
        if item_id not in self.items:
            raise RenderError(f"unknown backlog item: {item_id}")
        return self.items[item_id]

    def number(self, item_id: str) -> int:
        if item_id not in self.numbers:
            raise RenderError(f"backlog item {item_id} has no published issue in planning/github-issues.json")
        return self.numbers[item_id]

    def title(self, item_id: str) -> str:
        item = self.item(item_id)
        return f"[{item['id']}] {item['title']}"

    def body(self, item_id: str) -> str:
        item = self.item(item_id)
        base = f"https://github.com/{self.catalog['repository']}/blob/{self.catalog['branch']}"
        lines: list[str] = ["## Outcome", "", item["outcome"], ""]
        if item["kind"] == "task":
            lines += [f"Phase {item['phase']}; usable increment {item['stage']}.", ""]
        lines += ["## Acceptance criteria", ""]
        lines += [f"- [ ] {text}" for text in item["acceptance"]]
        lines += ["", "## Verification", ""]
        lines += [f"- {text}" for text in item["verification"]]
        lines += ["", "## Dependencies", ""]
        lines += [f"- {dep}: #{self.number(dep)}" for dep in item["dependencies"]] or ["- None."]
        lines.append("")
        if item["kind"] == "epic":
            lines += ["## Planned work", ""]
            lines += [f"- [ ] #{self.number(c)} — {c}: {self.item(c)['title']}" for c in item["children"]]
            lines.append("")
        lines += ["## Requirement coverage", "", ", ".join(item["requirements"]) + ".", "", "## Design", ""]
        if item["kind"] == "epic":
            lines.append(f"[Delivery roadmap]({base}/docs/roadmap.md) · [Backlog]({base}/docs/backlog.md)")
        else:
            lines += [f"- [{doc}]({base}/{doc})" for doc in item["documents"]]
        lines += ["", f"Plan ID: {item['id']}. {STATUS_LINE}"]
        return "\n".join(lines)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("item_id", help="backlog item ID, for example P1-16 or E1")
    parser.add_argument("--root", type=Path, default=Path(__file__).resolve().parents[1])
    part = parser.add_mutually_exclusive_group(required=True)
    part.add_argument("--title", action="store_true", help="print the issue title")
    part.add_argument("--body", action="store_true", help="write the issue body")
    part.add_argument("--number", action="store_true", help="print the published issue number")
    args = parser.parse_args()

    try:
        plan = Plan(args.root.resolve())
        if args.number:
            print(plan.number(args.item_id))
        elif args.title:
            print(plan.title(args.item_id))
        else:
            sys.stdout.write(plan.body(args.item_id))
    except RenderError as exc:
        print(f"render_issue: {exc}", file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
