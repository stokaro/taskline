import { Refused, confirmed, sessionID } from "./api.js";
export function byId(id) {
    const item = document.getElementById(id);
    if (!item)
        throw new Error("Missing control " + id);
    return item;
}
export function node(tag, text = "", classes = "") {
    const el = document.createElement(tag);
    el.textContent = text;
    el.className = classes;
    return el;
}
export const panel = byId("panel");
export const content = byId("panel-content");
let retry;
export function clear() {
    retry = undefined;
    byId("notice").hidden = byId("panel-notice").hidden = true;
}
export function show(title, ...children) {
    clear();
    byId("panel-title").textContent = title;
    content.replaceChildren(...children);
    if (!panel.open)
        panel.showModal();
    panel.scrollTop = 0;
    byId("close").focus();
}
export function message(text, again) {
    const prefix = panel.open ? "panel-" : "";
    byId(prefix + "notice").hidden = false;
    byId(prefix + "message").textContent = text;
    byId(prefix + "again").hidden = !again;
    retry = again;
}
const controls = new WeakMap();
let sequence = Promise.resolve();
let pending = 0;
let refreshView;
export function onRefresh(action) { refreshView = action; }
// Serialize foreground intents with background reads. Never silently
// discard a submission or carry queued work into another session.
export function run(action, background = false) {
    if (background && pending)
        return sequence;
    const control = controls.get(action);
    if (control?.disabled)
        return sequence;
    if (control)
        control.disabled = true;
    const session = sessionID();
    pending++;
    sequence = sequence.then(async () => {
        try {
            if (session === sessionID())
                await attempt(action, background);
        }
        finally {
            if (control)
                control.disabled = false;
            pending--;
        }
    });
    return sequence;
}
async function attempt(action, background) {
    if (!background)
        clear();
    const before = confirmed;
    try {
        await action();
    }
    catch (error) {
        if (error instanceof Refused && error.code === "signin") {
            document.dispatchEvent(new CustomEvent("expired", { detail: error.message }));
        }
        else if (background && (panel.open || !byId("notice").hidden)) {
            return;
        }
        else if (confirmed !== before) {
            // A subsequent read can fail after commit. Retrying the whole
            // callback would generate a new key and create a second record.
            panel.close();
            message("Saved. Refresh to see the latest changes.", refreshView);
        }
        else
            explain(error, action);
    }
}
export function explain(error, action) {
    if (error instanceof Refused && error.code === "signin")
        throw error;
    if (error instanceof Refused)
        message(error.message, error.retry ? action : undefined);
    else
        message("Connection lost. This view may be out of date. Keep the tab open to retain your draft.", action);
}
function controlled(control, action) {
    const intent = async () => { if (control.isConnected)
        await action(); };
    controls.set(intent, control);
    void run(intent);
}
export function invoke(action) {
    return (event) => {
        const target = event?.currentTarget;
        if (target instanceof HTMLButtonElement)
            controlled(target, action);
        else
            void run(action);
    };
}
export function submit(el, action) {
    controlled(el.querySelector("button"), action);
}
export function guardEdits(editor, dirty) {
    const prevent = (event) => {
        if (!editor.isConnected)
            return;
        if (!(event.target instanceof Element) || editor.contains(event.target) || !dirty())
            return;
        if (event.type === "click" && !event.target.closest("button,a"))
            return;
        event.preventDefault();
        event.stopPropagation();
        message("Save your task edits first or close the panel to discard them.");
    };
    content.addEventListener("click", prevent, true);
    content.addEventListener("submit", prevent, true);
    panel.addEventListener("close", () => {
        content.removeEventListener("click", prevent, true);
        content.removeEventListener("submit", prevent, true);
    }, { once: true });
    return editor;
}
export function button(text, action, classes = "outline") {
    const el = node("button", text, classes);
    el.type = "button";
    el.onclick = invoke(action);
    return el;
}
export function icon(path) {
    const ns = "http://www.w3.org/2000/svg";
    const svg = document.createElementNS(ns, "svg");
    svg.setAttribute("aria-hidden", "true");
    svg.setAttribute("width", "20");
    svg.setAttribute("height", "20");
    svg.setAttribute("viewBox", "0 0 24 24");
    const stroke = document.createElementNS(ns, "path");
    stroke.setAttribute("d", path);
    svg.append(stroke);
    return svg;
}
export function field(text, control) {
    const label = node("label", text);
    label.append(control);
    return label;
}
export function input(value = "", type = "text", required = false) {
    const el = node("input");
    el.type = type;
    el.value = value;
    el.required = required;
    el.autocomplete = "off";
    return el;
}
export function options(items, value) {
    const select = node("select");
    for (const [id, name] of items)
        select.add(new Option(name, id));
    if (value !== undefined)
        select.value = value;
    return select;
}
export function section(title, ...children) {
    const part = node("section");
    part.append(node("h3", title), ...children);
    return part;
}
export function row(...children) {
    const el = node("div", "", "actions");
    el.append(...children);
    return el;
}
export function form(text, action, ...children) {
    const el = node("form");
    el.append(...children, node("button", text, "primary"));
    el.onsubmit = event => { event.preventDefault(); submit(el, action); };
    return el;
}
export function dateTime(iso) { return new Date(iso).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" }); }
byId("close").onclick = () => panel.close();
panel.onclose = () => {
    if (panel.open)
        return;
    if (byId("notice").hidden)
        clear();
    content.replaceChildren();
};
byId("clear").onclick = clear;
byId("again").onclick = byId("panel-again").onclick = () => { if (retry)
    void run(retry); };
