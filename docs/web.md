# Web workspace

Start the [owner server](server.md) and open its exact HTTPS origin in a current browser. No separate frontend service is needed. Use an owner or reader token once to start a session. The reader can inspect tasks and contacts. Only an owner can edit or view key health and assistance preferences. Sign out before leaving a shared device. Token rotation invalidates active sessions.

## Using the workspace

- Select a list or group. On a narrow screen, open Lists first. The capture box shows where a new task goes. Press Enter to add it. Search covers all groups and includes archived tasks, with up to 100 matches.
- Open a row to edit text, dates, status or destination. Link another task by searching for it, add a web address, or assign a contact. Escape closes the panel and discards unsaved edits. Deleted tasks move to Recently deleted.
- Set an alert or snooze in local time. Verify it in the task or the Snoozed list. The core applies the same reminder and task revision checks as the desktop. Changing a timed deadline to a date replaces the time.
- Settings & health lists assistance options by destination, key status, token usage, collection freshness and archived groups. Key material is never sent to the browser. Use server administration for secrets.

The server supplies the change cursor. The browser checks when visible and every 20 seconds while active. Refresh immediately after changes on another device. An open editor retains your unsaved text. A revision conflict leaves the editor open so you can copy your changes before reopening the task. Signing out or detecting an expired session clears the view.

The browser needs connectivity to read and commit. During an outage keep the tab open. Retry an uncertain submission without changing it so the browser can reuse its receipt key. If the server already confirmed a change, retry only reloads data. Creating a contact and linking it are separate commands. A failed link leaves the new contact available. Reloading or closing the tab loses drafts and retry keys. Check server state before repeating an uncertain operation. For durable offline use, configure a [native replica](replica.md).

## Browser notifications

In Settings & health choose **Turn on notifications**, accept the browser prompt and choose **Send test**. Permission is per site and device. An owner or a reader may enroll their own browser. Use **Turn off notifications** before giving someone else access to a device. Signing out attempts to remove this browser. If the site is unreachable, revoke notification permission in browser settings. After browser data is cleared or the subscription expires, enroll again. A new VAPID key requires a new subscription.

Taskline needs a trusted HTTPS origin and a browser that supports the Push API. The service worker does not cache pages, intercept requests or retain a session. Only an opaque device ID goes into local storage. Delivery can continue with every tab closed. A click opens a new document at the configured origin. If your login expired, sign in again. Completed, replaced, acknowledged and snoozed reminders may already be unavailable. Review the current task before making changes.

See [Web Push operations](notifications.md#web-push-phase-2) for supported origins, coverage limits and recovery.

## Development and verification

Edit `apps/web/src`. The browser has no third-party runtime dependencies. `schema.mjs` projects the checked-in IPC schema into TypeScript declarations. `npm run publish-assets` rebuilds the files embedded in Go. Commit the sources and the generated files together. No schema or data migration is needed.

From the repository root with Node 24, npm, Go and OpenSSL available, install the locked development dependencies and browser, then run the checks.

```sh
(cd apps/web && npm ci --ignore-scripts --no-audit --no-fund && ./node_modules/.bin/playwright install --only-shell chromium)
npm --prefix apps/web run check
go build -o apps/web/dist/taskline ./cmd/taskline
go build -o apps/web/dist/taskline-server ./cmd/taskline/server
npm --prefix apps/web test
```

An installed Chromium may be selected with `CHROMIUM`. CI runs the build comparison and tests in a network namespace with loopback only. The tests start a private temporary HTTPS service, generate a throwaway certificate and use the real local CLI and browser together. They check keyboard access, narrow layouts, light and dark colors, automated accessibility rules, lost replies, concurrent changes and revoked sessions. They do not exercise platform assistive technology or prove compatibility with other browsers.
