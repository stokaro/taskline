#!/usr/bin/env python3
"""Fill a store with synthetic tasks through a running core.

Usage: scripts/seed-store.py <socket> <count>
       scripts/seed-store.py <socket> demo <en|ru>

The performance lanes of scripts/native-xcode.sh measure with 1,000 and
10,000 tasks (docs/quality-and-testing.md, section 5.3). They start a core
on a scratch store, run this script against its socket and keep the store
as a template that each measured launch copies. Starting the command line
once per task would take minutes, so the script uses one session of the
local protocol (api/ipc/v1): the hello exchange, then tasks.create for each
task, one request at a time.

The tasks are open and active, so the app loads every one of them, which is
the costly case. One in fifty is pinned to Next, and the urgency cycles
through the four levels, normal twice as often as the others. The titles are distinct and of ordinary length.

The demo store is the one the README screenshots show (`make screenshots`,
apps/macos/TasklineUITests/ScreenshotTests.swift): a few invented tasks in
English or Russian, in the states a row and the inspector can show, in a
root group with a subgroup, in a second root group and in Inbox. Its
deadlines fall around 10 December 2026, the instant the screenshot tests
pin the app's clock to, so the same task is overdue on every run.

The script refuses a store that already has a task, so a template never
holds more than it says. A request the core turns away with a retryable
error is sent again on the same session. One whose session ends, because
the core closed it, cut a reply short or went away, is sent again on a new
session. A create keeps its idempotency key, so a retry never makes a
second task.
"""

import json
import socket
import sys
import time
import uuid

URGENCIES = ("normal", "high", "low", "normal", "urgent")
VERBS = ("Call", "Email", "Review", "Book", "Pay", "Draft", "Renew", "Order", "Check", "Plan")
OBJECTS = (
    "the dentist", "the landlord", "the quarterly report", "the car service", "the electricity bill",
    "the conference talk", "the passport", "the printer ink", "the tax return", "the team offsite",
)


# The demo groups, in sidebar order: a key, the name, and the key of the
# root group of a subgroup.
DEMO_GROUPS = {
    "en": [("work", "Work", None), ("events", "Events", "work"), ("home", "Home", None)],
    "ru": [("work", "Работа", None), ("events", "Мероприятия", "work"), ("home", "Дом", None)],
}


# The demo tasks, in the order they are created: title, then the members of
# tasks.create, "group" for the key of the group that holds the task, and
# "status" for a tasks.set_status that follows. A task without a group is
# in Inbox. The screenshot tests select tasks by these titles.
def _date(day, zone):
    return {"kind": "date", "date": day, "time_zone": zone}


def _local(when, zone):
    return {"kind": "datetime", "local": when, "time_zone": zone}


DEMO = {
    "en": [
        ("Send the venue deposit", {
            "group": "events", "pinned": True, "urgency": "urgent",
            "deadline": _date("2026-12-11", "Europe/Berlin"), "excerpt": "Invoice 2214 from the community hall"}),
        ("Renew the domain name", {
            "group": "work", "urgency": "urgent", "deadline": _date("2026-12-08", "Europe/Berlin")}),
        ("Prepare slides for the Thursday review", {
            "group": "work", "pinned": True, "urgency": "high", "status": "in_progress",
            "deadline": _local("2026-12-17T15:00", "Europe/Berlin"),
            "excerpt": "Twelve slides, numbers from the November report",
            "details": "Start with the three charts from the November report.\n"
                       "Keep the budget slide for the end and leave five minutes for questions."}),
        ("Book train tickets to Lyon", {"status": "waiting", "excerpt": "Waiting for the final dates"}),
        ("Draft the winter newsletter", {"group": "work", "deadline": _date("2026-12-19", "Europe/Berlin")}),
        ("Back up the photo library", {"group": "home"}),
        ("Call the bike shop about the brakes", {"group": "home", "urgency": "high"}),
        ("Order printer paper", {"urgency": "low"}),
        ("Read the new lease before signing", {
            "group": "home", "urgency": "low", "deadline": _date("2027-01-05", "Europe/Berlin")}),
    ],
    "ru": [
        ("Внести залог за зал", {
            "group": "events", "pinned": True, "urgency": "urgent",
            "deadline": _date("2026-12-11", "Europe/Moscow"), "excerpt": "Счёт 2214 от дома культуры"}),
        ("Продлить доменное имя", {
            "group": "work", "urgency": "urgent", "deadline": _date("2026-12-08", "Europe/Moscow")}),
        ("Подготовить слайды к обзору в четверг", {
            "group": "work", "pinned": True, "urgency": "high", "status": "in_progress",
            "deadline": _local("2026-12-17T15:00", "Europe/Moscow"),
            "excerpt": "Двенадцать слайдов, цифры из ноябрьского отчёта",
            "details": "Начать с трёх графиков из ноябрьского отчёта.\n"
                       "Слайд с бюджетом оставить на конец, на вопросы — пять минут."}),
        ("Купить билеты на поезд до Казани", {"status": "waiting", "excerpt": "Жду окончательных дат"}),
        ("Написать зимнюю рассылку", {"group": "work", "deadline": _date("2026-12-19", "Europe/Moscow")}),
        ("Сделать резервную копию фотографий", {"group": "home"}),
        ("Позвонить в веломастерскую насчёт тормозов", {"group": "home", "urgency": "high"}),
        ("Заказать бумагу для принтера", {"urgency": "low"}),
        ("Прочитать новый договор аренды перед подписанием", {
            "group": "home", "urgency": "low", "deadline": _date("2027-01-05", "Europe/Moscow")}),
    ],
}


HELLO = {
    "client": {"name": "Taskline seed-store"},
    "api": {"min": {"major": 1, "minor": 0}, "max": {"major": 1, "minor": 0}},
}


# Visibilities of the list (internal/domain/lifecycle.go); together they
# hold every task of a store.
SCOPES = ("working", "archived", "deleted")
# How long a create may be retried before the script gives up.
RETRY_FOR = 60


class Retry(Exception):
    """The core turned the request away with a retryable error."""


class Closed(ConnectionError):
    """The core ended the session: it closed it, or cut a reply short."""


class Session:
    def __init__(self, path):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        try:
            self.sock.connect(path)
        except OSError:
            self.sock.close()
            raise
        self.reader = self.sock.makefile("rb")
        self.next_id = 0

    def close(self):
        self.reader.close()
        self.sock.close()

    def call(self, method, params):
        self.next_id += 1
        request = {"jsonrpc": "2.0", "id": self.next_id, "method": method, "params": params, "timeout_ms": 10000}
        self.sock.sendall(json.dumps(request, separators=(",", ":")).encode() + b"\n")
        line = self.reader.readline()
        if not line.endswith(b"\n"):
            raise Closed(f"the core ended the session during {method}")
        response = json.loads(line)
        if "error" in response:
            if response["error"].get("data", {}).get("retryable"):
                raise Retry(response["error"]["message"])
            sys.exit(f"seed-store: {method}: {json.dumps(response['error'])}")
        if response.get("id") != self.next_id:
            sys.exit(f"seed-store: {method}: the reply is for request {response.get('id')}")
        return response["result"]


def connect(path):
    """A session past hello. A core that is still starting has no socket
    yet, or answers hello with a retryable error and closes the
    connection, so both are retried on a new connection for a while."""
    deadline = time.monotonic() + 60
    while True:
        try:
            session = Session(path)
        except (FileNotFoundError, ConnectionRefusedError) as err:
            reason = str(err)
        else:
            try:
                return session, session.call("hello", HELLO)
            except (Retry, ConnectionError) as err:
                reason = str(err)
                session.close()
        if time.monotonic() > deadline:
            sys.exit(f"seed-store: no core serves {path}: {reason}")
        time.sleep(0.1)


def request(path, session, method, params, what):
    """Sends one request until the core answers it, and returns the result
    and the session to go on with. A retryable refusal is sent again on the
    same session, and a request whose session ended on a new one. The
    params do not change, so a create keeps its key and the core runs it
    once."""
    deadline = time.monotonic() + RETRY_FOR
    while True:
        try:
            return session.call(method, params), session
        except Retry as err:
            reason = str(err)
        except ConnectionError as err:
            reason = str(err)
            session.close()
            session, _ = connect(path)
        if time.monotonic() > deadline:
            sys.exit(f"seed-store: {what}: the core kept turning the request away: {reason}")
        time.sleep(0.2)


def check_empty(path, session, workspace):
    """Exits unless the store has no task in any list; returns the session
    to go on with."""
    for scope in SCOPES:
        page, session = request(
            path, session, "tasks.list", {"workspace_id": workspace, "scope": scope, "limit": 1},
            f"listing the {scope} tasks")
        if page["tasks"]:
            sys.exit(f"seed-store: the store already has {scope} tasks; seed an empty store")
    return session


def seed_demo(path, session, workspace, language):
    """Creates the demo groups and tasks of language and sets their statuses."""
    groups = {}
    for key, name, parent in DEMO_GROUPS[language]:
        params = {"workspace_id": workspace, "idempotency_key": str(uuid.uuid4()), "name": name}
        if parent:
            params["parent_id"] = groups[parent]
        result, session = request(path, session, "groups.create", params, name)
        if result["outcome"] != "applied":
            sys.exit(f"seed-store: group {name}: {result['outcome']}")
        groups[key] = result["group"]["id"]
    for title, members in DEMO[language]:
        params = {k: v for k, v in members.items() if k not in ("status", "group")}
        if "group" in members:
            params["group_id"] = groups[members["group"]]
        result, session = request(path, session, "tasks.create", {
            "workspace_id": workspace, "idempotency_key": str(uuid.uuid4()), "title": title, **params}, title)
        if result["outcome"] != "applied":
            sys.exit(f"seed-store: {title}: {result['outcome']}")
        if "status" in members:
            task = result["task"]
            result, session = request(path, session, "tasks.set_status", {
                "workspace_id": workspace, "idempotency_key": str(uuid.uuid4()), "id": task["id"],
                "expected_revision": task["revision"], "status": members["status"]}, title)
            if result["outcome"] != "applied":
                sys.exit(f"seed-store: {title}: status {result['outcome']}")
    print(f"seed-store: created the {len(DEMO_GROUPS[language])} demo groups and "
          f"{len(DEMO[language])} demo tasks in {language}")


def main():
    usage = "\n".join(__doc__.strip().splitlines()[2:4])
    demo = len(sys.argv) == 4 and sys.argv[2] == "demo" and sys.argv[3] in DEMO
    if not demo and (len(sys.argv) != 3 or not sys.argv[2].isdigit()):
        sys.exit(usage)
    path = sys.argv[1]
    session, hello = connect(path)
    if hello["actor"]["kind"] != "owner" or "write" not in hello["actor"]["scopes"]:
        sys.exit(f"seed-store: the core gives this session {hello['actor']}, not the owner's write scope")
    workspace = next(w["id"] for w in hello["workspaces"] if w["kind"] == "local")
    session = check_empty(path, session, workspace)
    if demo:
        seed_demo(path, session, workspace, sys.argv[3])
        return
    count = int(sys.argv[2])
    for i in range(count):
        title = f"{VERBS[i % len(VERBS)]} {OBJECTS[(i // len(VERBS)) % len(OBJECTS)]} #{i + 1}"
        result, session = request(path, session, "tasks.create", {
            "workspace_id": workspace,
            "idempotency_key": str(uuid.uuid4()),
            "title": title,
            "urgency": URGENCIES[i % len(URGENCIES)],
            "pinned": i % 50 == 0,
        }, title)
        if result["outcome"] != "applied":
            sys.exit(f"seed-store: task {i + 1}: {result['outcome']}")
    print(f"seed-store: created {count} tasks")


if __name__ == "__main__":
    main()
