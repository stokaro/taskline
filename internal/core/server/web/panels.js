import { notificationPanel } from "./push.js";
import { plan, read, writable, write } from "./api.js";
import { button, content, run, explain, guardEdits, dateTime, field, form, input, node, options, panel, row, section, show } from "./ui.js";
const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
const change = (item) => ({ id: item.id, expected_revision: item.revision });
function destinations(view) {
    return [["", "Inbox"], ...view.groups().map(group => [group.id, group.name])];
}
async function updated(view) {
    panel.close();
    await view.refresh();
}
export async function groupEditor(view, group, select) {
    const name = input(group?.name, "text", true);
    const parent = options([["", "No parent"], ...view.groups().filter(g => !g.parent_id).map(g => [g.id, g.name])]);
    const editor = form(group ? "Save group" : "Create group", async () => {
        if (group)
            await write("groups.update", { ...change(group), name: name.value });
        else {
            const result = await write("groups.create", { name: name.value, parent_id: parent.value || undefined });
            if (result.group)
                select(result.group.id);
        }
        await updated(view);
    }, field("Group name", name), ...(group ? [] : [field("Parent group", parent)]));
    show(group ? "Edit group" : "New group", editor);
    if (group)
        content.append(button("Archive group", async () => {
            await write("groups.archive", change(group));
            select("open");
            await updated(view);
        }, "danger"));
    name.focus();
}
export async function contacts(view, attach) {
    const page = await read("contacts.list", {});
    const people = node("div", "", "stack");
    for (const person of page.contacts) {
        people.append(button(person.display_name, async () => {
            const contact = await read("contacts.get", { id: person.id });
            const name = input(contact.display_name, "text", true);
            const org = input(contact.organization_name);
            const note = node("textarea");
            note.value = contact.note ?? "";
            const fields = [field("Display name", name), field("Organization", org), field("Notes", note)];
            for (const el of [name, org, note])
                el.readOnly = !writable;
            const back = button("All contacts", () => contacts(view));
            show("Contact", back, ...(writable ? [form("Save contact", async () => {
                    await write("contacts.update", { ...change(contact), display_name: name.value,
                        organization_name: org.value || null, note: note.value || null });
                    await contacts(view);
                }, ...fields)] : fields));
            for (const method of contact.methods)
                content.append(node("p", method.kind + " · " + method.value));
        }));
    }
    show("Contacts");
    if (writable) {
        const name = input("", "text", true);
        const email = input("", "email");
        // Linking has its own revision check and idempotency key. Once
        // created, keep the contact even if its task changed in the meantime.
        content.append(form("Create contact", async () => {
            const result = await write("contacts.create", {
                display_name: name.value, methods: email.value ? [{ kind: "email", value: email.value }] : undefined
            });
            if (attach && result.contact) {
                const contact_id = result.contact.id;
                const linkContact = async () => {
                    try {
                        await write("tasks.add_contact", { task_id: attach.id, expected_revision: attach.revision, role: "collaborator", contact_id });
                    }
                    catch (error) {
                        explain(error, linkContact);
                        return;
                    }
                    await updated(view);
                };
                show("Contact saved", node("p", "Link " + name.value + " to " + attach.title), button("Link contact", linkContact));
                await linkContact();
            }
            else
                await contacts(view);
        }, field("Display name", name), field("Email (optional)", email)));
    }
    content.append(people.childElementCount ? people : node("p", "No contacts yet.", "muted"));
}
export async function settings(view) {
    if (!writable) {
        show("Settings & health", node("p", "Read-only session. Sign in as the owner to manage personal settings."), await notificationPanel());
        return;
    }
    const allGroups = await read("groups.list", { include_archived: true });
    const archive = section("Archived groups");
    for (const g of allGroups.groups) {
        if (g.archived_at)
            archive.append(button("Restore " + g.name, async () => {
                await write("groups.unarchive", change(g));
                await updated(view);
            }));
    }
    const credentials = await read("credentials.list", {});
    const sources = await read("sources.list", {});
    const keys = section("AI keys");
    if (!credentials.credentials.length)
        keys.append(node("p", "No keys configured on this server.", "muted"));
    for (const key of credentials.credentials) {
        keys.append(node("strong", key.name + " · " + key.provider), node("p", key.state + " · " + key.health.state + " · " + key.budget.spent + " tokens used", "muted"));
        if (key.health.last_success_at)
            keys.append(node("p", "Last success " + dateTime(key.health.last_success_at)));
    }
    const coverage = section("Source coverage");
    for (const s of sources.schedules) {
        coverage.append(node("strong", s.resource), node("p", (s.enabled ? "Enabled" : "Paused") +
            (s.last_complete_at ? " · Last complete " + dateTime(s.last_complete_at) : " · No complete run"), "muted"));
    }
    if (!sources.schedules.length)
        coverage.append(node("p", "No sources scheduled.", "muted"));
    const destination = options(destinations(view));
    const preferences = section("Personal assistance", field("Destination", destination));
    const methods = node("div", "", "stack");
    preferences.append(methods);
    show("Settings & health", preferences, await notificationPanel(), keys, coverage);
    if (archive.childElementCount > 1)
        content.append(archive);
    const update = async () => {
        const group_id = destination.value || undefined;
        const { policy, options: inventory } = await read("assistance.get", { group_id });
        if (group_id !== (destination.value || undefined))
            return;
        if (!inventory.length) {
            methods.replaceChildren(node("p", "No assistance options available.", "muted"));
            return;
        }
        const choices = inventory.map(option => {
            const allowed = input("", "checkbox");
            allowed.checked = !policy.excluded.includes(option.id);
            return { id: option.id, allowed, label: field(option.name, allowed) };
        });
        methods.replaceChildren(form("Save preferences", async () => {
            const excluded = new Set(policy.excluded);
            for (const c of choices) {
                if (c.allowed.checked)
                    excluded.delete(c.id);
                else
                    excluded.add(c.id);
            }
            await write("assistance.set", { group_id, expected_revision: policy.revision, excluded: [...excluded] });
            await updated(view);
        }, node("p", "Use the selected options for this destination.", "muted"), ...choices.map(c => c.label)));
    };
    destination.onchange = () => { methods.replaceChildren(); void run(update); };
    await update();
}
function taskFields(task, view) {
    const title = input(task.title, "text", true);
    const details = node("textarea");
    details.value = task.details ?? "";
    const urgency = options([["low", "Low"], ["normal", "Normal"], ["high", "High"], ["urgent", "Urgent"]], task.urgency);
    const date = input(task.deadline.date, "date");
    const fields = [field("Title", title), field("Details", details), row(field("Urgency", urgency), field("Due date", date))];
    if (task.deadline.at)
        fields.push(node("p", "Current deadline " + dateTime(task.deadline.at) + ". A new date replaces this time.", "muted"));
    const dirty = () => title.value !== task.title || details.value !== (task.details ?? "") ||
        urgency.value !== task.urgency || date.value !== (task.deadline.date ?? "");
    const editor = form("Save task", async () => {
        if (!dirty()) {
            panel.close();
            return;
        }
        await write("tasks.update", {
            ...change(task), title: title.value === task.title ? undefined : title.value,
            details: details.value === (task.details ?? "") ? undefined : details.value || null,
            urgency: urgency.value === task.urgency ? undefined : urgency.value,
            deadline: date.value === (task.deadline.date ?? "") ? undefined : date.value ? { kind: "date", date: date.value, time_zone: zone } : null
        });
        await updated(view);
    }, ...fields);
    return guardEdits(editor, dirty);
}
function reminders(task, view) {
    const part = section("Reminders");
    for (const r of task.reminders ?? []) {
        const at = dateTime(r.remind_at);
        const state = r.state === "active" ? r.occurrence?.state ?? r.state : r.state;
        const line = row(node("span", at + " · " + state));
        if (r.occurrence?.snoozed_until)
            line.append(node("span", "Until " + dateTime(r.occurrence.snoozed_until)));
        if (writable && !task.deleted_at && r.state === "active")
            line.append(button("Remove reminder " + at, async () => {
                await write("reminders.delete", { ...plan(task), reminder_id: r.id });
                await updated(view);
            }));
        part.append(line);
    }
    if (task.snoozed_until)
        part.append(node("p", "Snoozed until " + dateTime(task.snoozed_until)));
    if (writable && !task.archived_at && !task.deleted_at && !["completed", "canceled"].includes(task.status)) {
        const time = input("", "datetime-local", true);
        const kind = options([["reminder", "Add reminder"], ["snooze", "Snooze"]]);
        part.append(form("Set time", async () => {
            const at = new Date(time.value).toISOString();
            if (kind.value === "snooze")
                await write("tasks.snooze", { ...plan(task), until: at });
            else
                await write("reminders.create", { ...plan(task), remind_at: at });
            await updated(view);
        }, row(field("Action", kind), field("Local date and time", time))));
        if (task.snoozed_until)
            part.append(button("End snooze", async () => {
                await write("tasks.end_snooze", plan(task));
                await updated(view);
            }));
    }
    if (part.childElementCount === 1)
        part.append(node("p", "No reminders.", "muted"));
    return part;
}
async function links(task, view, canEdit) {
    const related = { task_id: task.id, expected_revision: task.revision };
    const part = section("Links");
    for (const item of task.links) {
        const link = node("a", item.label || item.target);
        if (item.kind === "external_url" && /^https?:\/\//i.test(item.target)) {
            link.href = item.target;
            link.target = "_blank";
            link.rel = "noopener noreferrer";
        }
        const line = item.kind === "task_reference" && !item.target_deleted
            ? row(button(item.label || "Open task " + item.target, () => taskEditor(item.target, view)))
            : row(link);
        if (item.target_deleted)
            line.append(node("span", "Deleted task", "muted"));
        if (canEdit)
            line.append(button("Edit label", async () => {
                const label = input(item.label);
                show("Edit link", form("Save label", async () => {
                    await write("tasks.update_link", { ...related, id: item.id, label: label.value || null });
                    await updated(view);
                }, field("Link label", label)));
            }));
        if (canEdit)
            line.append(button("Remove link", async () => {
                await write("tasks.remove_link", { ...related, id: item.id });
                await updated(view);
            }));
        part.append(line);
    }
    if (canEdit) {
        const url = input("", "url", true);
        const name = input();
        part.append(form("Add link", async () => {
            await write("tasks.add_link", { ...related, kind: "external_url", target: url.value, label: name.value || undefined });
            await updated(view);
        }, field("URL", url), field("Label (optional)", name)));
        const query = input("", "search", true);
        const matches = node("div", "", "stack");
        part.append(form("Find related tasks", async () => {
            const page = await read("tasks.search", { query: query.value, limit: 30 });
            const targets = page.tasks.filter(t => t.id !== task.id);
            matches.replaceChildren(...targets.map(t => button("Link to " + t.title, async () => {
                await write("tasks.add_link", { ...related, kind: "task_reference", target: t.id, label: t.title });
                await updated(view);
            })));
            if (!targets.length)
                matches.append(node("p", "No other matching tasks.", "muted"));
        }, field("Related task", query)), matches);
    }
    const people = section("Contacts");
    for (const item of task.contacts) {
        const line = row(node("span", item.display_name + " · " + item.role));
        if (canEdit)
            line.append(button("Remove contact", async () => {
                await write("tasks.remove_contact", { ...related, id: item.id });
                await updated(view);
            }));
        people.append(line);
    }
    if (canEdit) {
        const page = await read("contacts.list", {});
        if (page.contacts.length) {
            const contact = options(page.contacts.map(c => [c.id, c.display_name]));
            const role = options(["collaborator", "assignee", "requester", "external"].map(r => [r, r]));
            people.append(form("Link contact", async () => {
                await write("tasks.add_contact", { ...related, contact_id: contact.value, role: role.value });
                await updated(view);
            }, row(field("Person", contact), field("Role", role))));
        }
        people.append(button("New contact", () => contacts(view, task)));
    }
    return [part, people];
}
function lifecycle(task, view) {
    const part = section("Manage task");
    const state = change(task);
    if (task.deleted_at) {
        part.append(button("Restore task", async () => { await write("tasks.restore", state); await updated(view); }));
        return part;
    }
    const place = options(destinations(view), task.group_id ?? "");
    part.append(form("Move task", async () => {
        await write("tasks.move", { ...state, group_id: place.value || null });
        await updated(view);
    }, field("Move to", place)));
    if (task.status === "completed" || task.status === "canceled") {
        part.append(button("Reopen task", async () => { await write("tasks.reopen", state); await updated(view); }));
    }
    else {
        const status = options([["open", "Open"], ["in_progress", "In progress"], ["waiting", "Waiting"]], task.status);
        part.append(form("Change status", async () => {
            await write("tasks.set_status", { ...state, status: status.value });
            await updated(view);
        }, field("Status", status)));
        part.append(row(button("Complete task", async () => { await write("tasks.complete", state); await updated(view); }), button("Cancel task", async () => { await write("tasks.cancel", state); await updated(view); })));
    }
    part.append(row(button(task.archived_at ? "Unarchive task" : "Archive task", async () => {
        if (task.archived_at)
            await write("tasks.unarchive", state);
        else
            await write("tasks.archive", state);
        await updated(view);
    }), button("Move to trash", async () => { await write("tasks.delete", state); await updated(view); }, "danger")));
    return part;
}
export async function taskEditor(id, view) {
    const task = await read("tasks.get", { id });
    const edit = writable && !task.deleted_at;
    const summary = edit ? taskFields(task, view) : section(task.title, node("p", task.details ?? ""));
    const context = await links(task, view, edit);
    show("Task details", summary, reminders(task, view), ...context);
    if (writable)
        content.append(lifecycle(task, view));
}
