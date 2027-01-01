import { pushCommand, Refused, sessionID } from "./api.js";
import { button, message, node, section } from "./ui.js";
const browserKey = "taskline.push.device";
function device(create) {
    try {
        let existing = localStorage.getItem(browserKey);
        if (!existing && create) {
            existing = crypto.randomUUID();
            localStorage.setItem(browserKey, existing);
        }
        return existing;
    }
    catch {
        return null;
    }
}
const supported = () => window.isSecureContext && "serviceWorker" in navigator &&
    "PushManager" in window && "Notification" in window;
function keyBytes(key) {
    return Uint8Array.from(atob(key.replaceAll("-", "+").replaceAll("_", "/")), c => c.charCodeAt(0));
}
async function subscription() {
    const registration = await navigator.serviceWorker.getRegistration("/");
    return await registration?.pushManager.getSubscription();
}
export async function disableBrowser() {
    const id = device(false);
    if (!id)
        return;
    await pushCommand({ action: "remove", device: id });
    if (supported())
        await (await subscription())?.unsubscribe();
}
async function subscribe(id, key) {
    const allowed = await Notification.requestPermission();
    if (allowed !== "granted")
        return false;
    await navigator.serviceWorker.register("/sw.js", { scope: "/" });
    const reg = await navigator.serviceWorker.ready;
    const bytes = keyBytes(key);
    let sub = await reg.pushManager.getSubscription();
    const previous = sub?.options.applicationServerKey;
    if (sub && (!previous || previous.byteLength !== bytes.length ||
        !new Uint8Array(previous).every((v, i) => v === bytes[i]))) {
        await sub.unsubscribe();
        sub = null;
    }
    sub ??= await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: bytes });
    const { endpoint, keys } = sub.toJSON();
    await pushCommand({ action: "subscribe", device: id, subscription: { endpoint, keys }, expires: sub.expirationTime || 0 });
    return true;
}
export async function notificationPanel() {
    const area = section("Browser notifications");
    if (!supported()) {
        area.append(node("p", "Web Push is unavailable in this browser."));
        return area;
    }
    const id = device(true) ?? "";
    if (!id) {
        area.append(node("p", "Allow site storage to use browser notifications."));
        return area;
    }
    const info = node("p", "", "muted");
    info.setAttribute("role", "status");
    const controls = node("div", "", "actions");
    area.append(info, controls);
    const started = sessionID();
    function change(active) {
        controls.replaceChildren();
        info.textContent = active ? "On for this browser. Alerts hide task details."
            : Notification.permission === "denied" ? "Blocked. Allow notifications in your browser’s site settings."
                : "Off. Get reminders here even when Taskline is closed.";
        if (active) {
            controls.append(button("Send test", async () => {
                await pushCommand({ action: "test", device: id });
                info.textContent = "Test sent. Check your browser’s notifications.";
            }), button("Turn off notifications", async () => {
                await disableBrowser();
                change(false);
            }));
        }
        else if (Notification.permission !== "denied") {
            controls.append(button("Turn on notifications", async () => {
                if (started !== sessionID())
                    return;
                try {
                    const key = state.key;
                    if (!key)
                        throw new Error();
                    const enabled = await subscribe(id, key);
                    change(enabled);
                    if (!enabled)
                        info.textContent = "Permission not granted. Check your browser’s site settings.";
                }
                catch (error) {
                    if (error instanceof Refused && error.code === "signin")
                        throw error;
                    info.textContent = "Could not enable notifications. Check browser permissions and try again.";
                }
            }));
        }
    }
    let state;
    try {
        state = await pushCommand({ action: "status", device: id });
        const active = state.active && Notification.permission === "granted" && !!await subscription();
        if (state.active && !active)
            await pushCommand({ action: "remove", device: id });
        change(active);
    }
    catch (error) {
        if (error instanceof Refused && error.code === "signin")
            throw error;
        info.textContent = "Notification settings are unavailable.";
    }
    return area;
}
export async function openNotification(open) {
    const match = /^#notice=([A-Za-z0-9_-]{32})$/.exec(location.hash);
    if (!match)
        return;
    history.replaceState(null, "", "/");
    const id = device(false);
    if (id) {
        try {
            const current = await pushCommand({ action: "open", device: id, receipt: match[1] });
            if (current.task) {
                await open(current.task);
                return;
            }
        }
        catch (error) {
            if (error instanceof Refused && error.code === "signin")
                throw error;
        }
    }
    message("This reminder is no longer available. Refresh to see the latest tasks.");
}
