#!/usr/bin/env python3
"""Render the issue index from the canonical plan and verified publication map."""

import json
from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]


def main():
    plan = json.loads((ROOT / "planning/backlog.json").read_text())
    issue_map = json.loads((ROOT / "planning/github-issues.json").read_text())["issues"]
    items = {item["id"]: item for item in plan["items"]}

    def issue_link(identifier):
        issue = issue_map.get(identifier)
        return f"[#{issue['number']}]({issue['url']})" if issue else "Pending publication"

    def clean(value):
        return str(value).replace("|", "\\|").replace("\n", " ")

    lines = [
        "# Implementation backlog", "",
        "Status: planned. Issue publication does not mean a feature is implemented or tested.", "",
        "The canonical [plan](../planning/backlog.json) contains each work item's outcome, acceptance criteria, verification, dependencies and requirement IDs. The [publication map](../planning/github-issues.json) records actual GitHub issue numbers. Each linked issue contains the same implementation contract.", "",
        f"Scope: {sum(i['kind'] == 'task' for i in items.values())} work items, {sum(i['kind'] == 'epic' for i in items.values())} phase epics and {len(plan['requirements'])} traced requirements. Published issues: {len(issue_map)}.", "",
        f"Start with P1-01 {issue_link('P1-01')}, then follow dependencies. Ship the usable 1A increment before advanced integrations. Each phase's release gate is a work item and cannot be waived by closing its feature issues.", "",
    ]
    for phase in range(1, 5):
        epic = items[f"E{phase}"]
        lines += [f"## {epic['title']}", "", epic["outcome"], "",
                  f"Epic: {issue_link(epic['id'])}. [Milestone {phase}](https://github.com/stokaro/taskline/milestone/{phase}).", "",
                  "| Plan ID | Work item | Increment | Dependencies | GitHub issue |",
                  "| --- | --- | --- | --- | --- |"]
        for item in plan["items"]:
            if item["kind"] != "task" or item["phase"] != phase:
                continue
            dependencies = ", ".join(item["dependencies"]) or "None"
            lines.append(f"| {item['id']} | {clean(item['title'])} | {item['stage']} | {dependencies} | {issue_link(item['id'])} |")
        lines.append("")
    lines += ["## Maintaining the plan", "",
              "Update the canonical JSON and matching issue together; `python3 scripts/render_issue.py <ID> --title` and `--body` print the canonical issue text for `gh issue edit`. Preserve stable plan IDs and issue numbers. Regenerate this index with `python3 scripts/render_backlog.py`, then run `python3 scripts/validate_plan.py --require-published`. Requirement coverage is documented in [requirements](requirements.md); release journeys are in the [roadmap](roadmap.md).", ""]
    (ROOT / "docs/backlog.md").write_text("\n".join(lines))
    print(f"Rendered {len(items)} plan items; {len(issue_map)} published issue links.")


if __name__ == "__main__":
    main()
