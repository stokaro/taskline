"use strict";
const worker = self;
const valid = (value) => typeof value === "string" && /^[A-Za-z0-9_-]{32}$/.test(value);
worker.addEventListener("push", event => {
    let payload;
    try {
        payload = event.data?.json();
    }
    catch {
        return;
    }
    if (!payload || typeof payload !== "object" || !("kind" in payload))
        return;
    const test = payload.kind === "test";
    const receipt = "receipt" in payload ? payload.receipt : undefined;
    if (!test && (payload.kind !== "reminder" || !valid(receipt)))
        return;
    event.waitUntil(worker.registration.showNotification(test ? "Taskline test" : "Taskline reminder", {
        body: test ? "Browser notifications are on." : "Open Taskline to see the current reminder.",
        tag: test ? "taskline-test" : "taskline-" + receipt,
        data: test ? "" : receipt,
        icon: "/mark.svg"
    }));
});
worker.addEventListener("notificationclick", event => {
    const receipt = event.notification.data;
    event.notification.close();
    const url = new URL("/", worker.location.origin);
    if (valid(receipt))
        url.hash = "notice=" + receipt;
    // A new document must establish a current login and access grant.
    // Never follow a URL or perform an action supplied by the payload.
    event.waitUntil(worker.clients.openWindow(url.href));
});
