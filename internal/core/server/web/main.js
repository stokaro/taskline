import { disableBrowser, openNotification } from "./push.js";
import * as api from "./api.js";
import { byId, button, clear, content, dateTime, icon, invoke, message, node, panel, run, onRefresh, submit } from "./ui.js";
import { contacts, groupEditor, settings, taskEditor } from "./panels.js";
const lists = [
    ["open", "Open tasks", "M3 6l2 2 4-5M12 6h9M3 16l2 2 4-5M12 16h9"],
    ["inbox", "Inbox", "M3 13l4-9h10l4 9v7H3zM3 13h5l2 3h4l2-3h5"],
    ["snoozed", "Snoozed", "M20 12a8 8 0 1 1-16 0 8 8 0 1 1 16 0M12 7v5l3 2"],
    ["completed", "Completed", "M20 12a8 8 0 1 1-16 0 8 8 0 1 1 16 0M8 12l3 3 5-6"],
    ["canceled", "Canceled", "M20 12a8 8 0 1 1-16 0 8 8 0 1 1 16 0M6 6l12 12"],
    ["archived", "Archive", "M3 4h18v5H3zM5 9v11h14V9M10 13h4"],
    ["deleted", "Recently deleted", "M3 6h18M6 6l1 15h10l1-15M9 6V3h6v3M10 10v7M14 10v7"]
];
let filter = "open";
// Only change capture destination when its visible label changes.
let captureGroup;
let groups = [];
let tasks = [];
let cursor;
let feed;
let expires = 0;
const draft = byId("draft");
const search = byId("search");
const shell = byId("shell");
const login = byId("login");
const status = byId("mode");
const token = byId("token");
const title = byId("heading");
const list = byId("tasks");
const group = () => groups.find(item => item.id === filter);
const view = { refresh, groups: () => groups };
const active = ["open", "in_progress", "waiting"];
function menu(open) {
    shell.classList.toggle("expanded", open);
    byId("menu").setAttribute("aria-expanded", String(open));
}
// A refresh can replace a row or list while navigation waits. Resolve
// the original ID against the live session even if that DOM node has
// gone away. Mutating controls still require a connected node.
function destination(text, action, classes) {
    const item = node("button", text, classes);
    item.type = "button";
    item.onclick = () => { void run(action); };
    return item;
}
function choice(id, label, path, nested = false) {
    const item = destination(label, async () => {
        menu(false);
        filter = id;
        search.value = "";
        await refresh();
        title.focus();
    }, nested ? "nested" : "");
    item.prepend(icon(path));
    if (filter === id && !search.value.trim())
        item.setAttribute("aria-current", "page");
    return item;
}
function navigation() {
    byId("lists").replaceChildren(...lists.map(([id, name, path]) => choice(id, name, path)));
    const folder = "M3 6a2 2 0 0 1 2-2h5l2 3h7a2 2 0 0 1 2 2v10H3z";
    byId("groups").replaceChildren(...groups.map(g => choice(g.id, g.name, folder, !!g.parent_id)));
    const selected = group();
    byId("new-group").hidden = !api.writable;
    byId("rename").hidden = !api.writable || !selected || !!search.value.trim();
    byId("capture").hidden = !api.writable;
    title.textContent = search.value.trim() ? "Search results" : selected?.name ?? lists.find(l => l[0] === filter)?.[1] ?? "Open tasks";
    captureGroup = selected;
    draft.placeholder = "Add a task to " + (selected?.name ?? "Inbox");
}
function taskRow(task) {
    const id = task.id;
    const change = { id, expected_revision: task.revision };
    const done = !active.includes(task.status);
    const el = node("li", "", done ? "done" : "");
    if (api.writable && !task.deleted_at && !task.archived_at) {
        const check = button("", async () => {
            if (done)
                await api.write("tasks.reopen", change);
            else
                await api.write("tasks.complete", change);
            await refresh();
        }, "check");
        check.setAttribute("aria-label", (done ? "Reopen " : "Complete ") + task.title);
        check.append(icon("M21 12a9 9 0 1 1-18 0 9 9 0 1 1 18 0" + (done ? "M8 12l3 3 5-6" : "")));
        el.append(check);
    }
    const link = destination("", () => taskEditor(id, view), "row");
    const meta = node("span", "", "meta");
    const place = groups.find(g => g.id === task.group_id)?.name;
    meta.append(node("span", place ?? (task.group_id ? "Group" : "Inbox")));
    if (task.status !== "open")
        meta.append(node("span", task.status.replace("_", " ")));
    if (task.urgency !== "normal")
        meta.append(node("span", task.urgency));
    if (task.deadline.kind !== "none") {
        const due = task.deadline.at ? dateTime(task.deadline.at) : task.deadline.date;
        const late = !done && task.overdue_at && Date.parse(task.overdue_at) <= Date.now();
        meta.append(node("span", (late ? "Overdue " : "Due ") + due, late ? "late" : ""));
    }
    if (task.snoozed_until)
        meta.append(node("span", "Snoozed until " + dateTime(task.snoozed_until)));
    if (task.pinned && !api.writable)
        meta.append(node("span", "Pinned"));
    link.append(node("span", task.title, "name"), meta);
    el.append(link);
    if (api.writable && !task.deleted_at && !task.archived_at) {
        const pin = button("", async () => {
            await api.write("tasks.update", { ...change, pinned: !task.pinned });
            await refresh();
        }, "pin");
        pin.setAttribute("aria-label", "Pin " + task.title);
        pin.setAttribute("aria-pressed", String(task.pinned));
        pin.append(icon("M7 3h10l-2 4v4l4 4H5l4-4V7zM12 15v6"));
        el.append(pin);
    }
    return el;
}
async function load(more = false) {
    const query = search.value.trim();
    const scope = filter === "deleted" || filter === "archived" ? filter : "working";
    const statuses = scope !== "working" ? undefined :
        filter === "completed" || filter === "canceled" ? [filter] : active;
    const page = query
        ? await api.read("tasks.search", { query, limit: 100, include_archived: true })
        : await api.read("tasks.list", {
            scope, statuses, group_id: group()?.id, inbox: filter === "inbox" || undefined,
            snoozed_only: filter === "snoozed" || undefined, limit: 100, cursor: more ? cursor : undefined
        });
    if (query !== search.value.trim())
        return;
    tasks = more ? tasks.concat(page.tasks) : page.tasks;
    cursor = "next_cursor" in page ? page.next_cursor : undefined;
    navigation();
    list.replaceChildren(...tasks.map(taskRow));
    byId("more").hidden = !cursor;
    byId("empty").hidden = tasks.length > 0;
    byId("empty").textContent = query ? "No matching tasks." : "No tasks in this list.";
    status.textContent = (api.writable ? "" : "Read only · ") + (query && tasks.length === 100 ? "Showing the first 100 matches" : "");
}
async function refresh() {
    const position = await api.read("changes.list", { after_seq: Number.MAX_SAFE_INTEGER, after_index: 0, limit: 1 });
    groups = (await api.read("groups.list", {})).groups;
    if (!group() && !lists.some(l => l[0] === filter))
        filter = "open";
    await load();
    feed = position;
}
function signedOut(reason = "") {
    api.reset();
    panel.close();
    clear();
    menu(false);
    feed = cursor = undefined;
    expires = 0;
    tasks = [];
    groups = [];
    filter = "open";
    list.replaceChildren();
    byId("groups").replaceChildren();
    content.replaceChildren();
    status.textContent = search.value = draft.value = token.value = title.textContent = "";
    captureGroup = undefined;
    draft.placeholder = "";
    byId("message").textContent = byId("panel-message").textContent = "";
    window.clearTimeout(timer);
    byId("login-status").textContent = reason;
    shell.hidden = true;
    login.hidden = false;
    token.focus();
}
async function signIn(value) {
    token.value = "";
    try {
        const session = await api.connect(value);
        expires = Date.parse(session.expires);
        login.hidden = true;
        shell.hidden = false;
        await refresh();
        if (api.writable)
            draft.focus();
        else
            title.focus();
        await openNotification(id => taskEditor(id, view));
    }
    catch (error) {
        if (error instanceof api.Refused && error.code === "signin")
            signedOut(value ? "Check your access token and try again." : "");
        else if (!shell.hidden)
            message("Could not load this workspace.", refresh);
        else
            signedOut("Cannot connect. Check your connection and sign in again.");
    }
}
async function poll() {
    if (shell.hidden || document.hidden)
        return;
    if (expires <= Date.now()) {
        signedOut("Your session expired.");
        return;
    }
    // Browser link status cannot tell whether this particular origin is reachable.
    if (!feed)
        return;
    const check = await api.read("changes.list", { epoch: feed.epoch, after_seq: feed.next_seq, after_index: feed.next_index ?? 0, limit: 1 });
    if (!panel.open && byId("notice").hidden && (check.reset || check.changes.length))
        await refresh();
}
onRefresh(refresh);
byId("auth").onsubmit = event => {
    event.preventDefault();
    const value = token.value.trim();
    if (value)
        submit(byId("auth"), () => signIn(value));
};
byId("capture").onsubmit = event => {
    event.preventDefault();
    const text = draft.value;
    const destination = captureGroup?.id;
    submit(byId("capture"), async () => {
        await api.write("tasks.create", { title: text, group_id: destination });
        if (draft.value === text)
            draft.value = "";
        search.value = "";
        filter = destination ?? "open";
        await refresh();
        draft.focus();
    });
};
byId("logout").onclick = invoke(async () => {
    let warning = "";
    try {
        await disableBrowser();
    }
    catch {
        warning = "Notification removal was not confirmed. Check your browser’s site settings.";
    }
    await api.signOut();
    signedOut(warning);
});
byId("menu").onclick = () => menu(!shell.classList.contains("expanded"));
byId("refresh").onclick = invoke(refresh);
byId("more").onclick = invoke(() => load(true));
byId("new-group").onclick = invoke(() => groupEditor(view, undefined, id => { filter = id; }));
byId("rename").onclick = invoke(() => groupEditor(view, captureGroup, id => { filter = id; }));
byId("people").onclick = invoke(() => contacts(view));
byId("settings").onclick = invoke(() => settings(view));
let timer = 0;
search.oninput = () => {
    window.clearTimeout(timer);
    timer = window.setTimeout(() => { if (!shell.hidden && !panel.open)
        void run(() => load()); }, 220);
};
document.addEventListener("expired", event => signedOut(event.detail));
window.addEventListener("offline", () => { status.textContent = "Offline. Keep this tab open to retain your draft."; });
window.addEventListener("online", () => {
    if (!shell.hidden && !panel.open && byId("notice").hidden)
        void run(refresh);
});
function observe() { if (!shell.hidden && !document.hidden)
    void run(poll, true); }
document.addEventListener("visibilitychange", observe);
window.setInterval(observe, 20000);
window.addEventListener("pageshow", event => { if (event.persisted)
    location.reload(); });
byId("today").textContent = new Date().toLocaleDateString(undefined, { weekday: "long", month: "long", day: "numeric" });
void run(() => signIn());
