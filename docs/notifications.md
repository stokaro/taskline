# Notifications and snooze

Status: implementation specification. Updated 2026-11-29.

## One deterministic reminder model

The core computes reminder occurrences from explicit deadlines, reminder/timezone rules and user preferences. It persists each `ReminderOccurrence` (ID, recipient, generation, due time, snoozed-until, acknowledged state) and its channel delivery attempts. The entity fields and the reminder, occurrence and delivery-attempt state lists are defined only in the [data model](data-model.md#7-reminders). Native, Telegram and Web Push are adapters for the same occurrence. A notification is not the task itself.

Snooze changes notification timing only. It never moves a deadline, lowers urgency or completes a task. Default quick actions are 15 minutes, 1 hour, tomorrow at the user's configured local reminder time (09:00 until the user changes it), and a custom date/time. Native/web UI permit configuration. An explicit End Snooze action clears it (the name keeps it apart from resuming a context; see [interaction design](ux.md)). Repeated requests use idempotency keys and generation checks.

An occurrence ID names one alert on every channel. The ID is unique in the store and never reused: each generation of a reminder, after a reactivation of the task or a new time, has an occurrence of its own with a new ID. A channel names what it shows by the occurrence ID and its generation, sends both back with an action, and gets `stale_action` when the alert is no longer the current one ([data model](data-model.md#7-reminders)). `alerts.list` gives a device the open occurrences of its user, split by the core's clock into the due and the upcoming ones ([API](api-and-mcp.md#local-transport)); it is the one source of what a device schedules. After a restore the occurrences have the IDs and generations of the backup, so a device replaces what it had scheduled under the same names.

The core takes the end of a snooze only as an instant (`until` of `tasks.snooze`). A client resolves a relative choice into one, and each client does so in one shared place, so its surfaces cannot disagree. "Tomorrow" is 09:00 on the next calendar day of the user's local zone, counted from the local date, not the UTC one: at 00:30 in Prague, tomorrow is the day after the one that has just begun. The Go clients, the command line (`taskline task snooze`) and the MCP bridge (`tasks_snooze`), share `ipc.SnoozeUntil` in `internal/transport/local/ipc`, which also reads a duration such as `30m`, `2h` or `3d` (days of 24 hours) and refuses an end given both ways. The local zone is the system's, by IANA name, as for a deadline without `--tz`; when it is unknown, a snooze without an end fails rather than guess. In the Go clients, a 09:00 that a clock change skips or repeats is the instant `time.Date` gives for it. The native app's snooze actions are to resolve "tomorrow" by the same rule, from one place of its own. Until the user can configure the reminder time, 09:00 is fixed (`ipc.SnoozePresetHour`).

## Lifecycle

Task mutation and reminder intent commit atomically. A durable outbox schedules delivery. Every adapter checks the current generation and task state immediately before sending. A task that leaves the alertable state (complete, cancel, archive, delete) cancels its pending and snoozed occurrences and their pending OS notifications; already shown external messages are updated or marked stale where supported. Callbacks follow the stale-action rules in the [data model](data-model.md#7-reminders), so an old alert never undoes a later reopen.

User acknowledgement is recorded on the occurrence, not on a delivery attempt. Provider acceptance does not prove the user saw a message. External providers may accept a request while the reply is lost; that attempt is `unknown`, and delivery is at-least-once with logical deduplication and bounded retries. Never claim exactly-once human delivery.

## Native macOS

Swift owns UNUserNotificationCenter permission, category registration, scheduling and callbacks. Actions are Complete, Snooze 15 Minutes, Snooze 1 Hour and Snooze Until Tomorrow; plain task text is enough to decide what to do. Clicking the notification opens the task, where a custom snooze time can be chosen, so no action merely opens the app ([Notifications](https://developer.apple.com/design/human-interface-guidelines/notifications), checked 2026-11-25). Go owns schedule calculations and state. Stable notification identifiers allow replacement and cancellation. Permission denial leaves the in-app due list useful and exposes a Settings link.

A finite scheduling horizon is reconciled after launch, wake, timezone changes, server updates and task edits. The horizon is bounded by a count across all reminders, not per task: Apple's current reference does not document a per-app limit of pending local notifications on macOS (iOS keeps the 64 soonest), so the adapter keeps at most 48 requests pending, the soonest ones. Occurrences beyond the horizon are scheduled as earlier ones fire or are canceled. An OS-queued local notification may arrive after the UI exits; fresh scans and new scheduling need a running app/helper. Sleeping/shutdown and Focus settings are not bypassed. On wake, coalesce missed reminders rather than replaying hundreds of historical alerts. Closing the window leaves the menu bar app running; explicit Quit behavior follows the lifecycle contract in architecture.md.

How the adapter does this (`TasklineKit/Notifications`):

- **One source.** The adapter schedules only what `alerts.list` returns. Each reconcile is a pure plan from that listing, the system's pending and delivered requests and the device ledger (below): requests to add, requests to withdraw, banners to withdraw. A request whose occurrence left the listing (completed, acknowledged, superseded, canceled) is withdrawn, pending or delivered.
- **Identifier.** `reminder.<occurrence ID>.<generation>`. Occurrences of one task that alert at the same instant share one notification, named after the first of them by ID; its actions act on each. A snooze keeps the identifier, so the new request replaces the old one; a new generation has a new occurrence and a new identifier. The request fires on the first whole second at or after the alert time, as an instant in UTC, never before it.
- **When it reconciles.** At launch; after a wake, a change of the time zone, a step of the clock and a new day; when the app becomes active (the permission may have changed); after each of the app's own commands; when the change feed shows a change of a task or a reminder; 30 seconds before the next alert, so that a change made through another client withdraws the request before it fires; and 2 seconds after it, to record it and to move the horizon on. While no window shows, the app asks the core for changes once a minute, so a reminder made through the command line reaches the system at most a minute late.
- **Device ledger.** The app keeps, with its other state, what it handed to the system: identifier, alert time and one of two of the delivery states of the [data model](data-model.md#7-reminders). `scheduled` is a request for a time ahead; `attempted` is one whose time came while notifications were allowed, or that was posted at once. A withdrawn request (`canceled`) and one the system refused (`failed`) keep no record, so the alert is handed over again; a refused request is retried after a minute. Shown alerts stay in the ledger for 30 days. The ledger is why nothing is shown twice after a restart of the app or the core, a wake or a restore from a backup: an open alert with a record for its time is not posted again. `attempted` is not proof that the person saw the alert.
- **Missed alerts.** An open alert whose time has come and that has no record was never handed to the system: the app was not running, the Mac was off, or the alert lay beyond the horizon. Such alerts are shown at once and coalesced: one notification per task, with every missed occurrence of that task as a member; and when more than three tasks have one, a single notification "Missed Reminders" that names the latest three and counts the rest, with no actions. A click on it opens the app. Each missed alert then has a record and is not announced again.
- **Permission.** A reconcile never asks for permission. Without it nothing is scheduled and pending requests are withdrawn; a request whose time came while notifications were off does not count as shown, and its alert is announced as missed once they are allowed. The app shows the state and the way to change it (see [interaction design](ux.md)).
- **Actions.** Complete sends `tasks.complete` with the occurrence and generation; each Snooze sends `tasks.snooze` for every member with the end the preset gives at the moment of the click; a click on the notification opens the task and acknowledges every member; closing the notification acknowledges every member too, since the person saw it. Dismissing never completes or snoozes. Every command has an idempotency key derived from the notification, the action and the occurrence, waits in the app's persisted outbox while the core is away, and is refused or stale without a message to the person: the listing read next decides what is still due. While a command waits, its alert is not announced again; if the core refuses a snooze because its end passed in the meantime, the alert is due and comes back at once.
- **Quit.** An explicit Quit stops the reconciling and the timers and stops the core the app owns. Requests the system already holds stay and may be delivered; an action on one starts the app again. Nothing new is scheduled until the app runs.

## Notification channels: increment 1C

A notification channel is a record of its own, apart from the adapter that carries its messages (P1-31). It has a name, a kind (a Telegram bot first; email or a webhook can follow), a direction and its settings; its secrets live in the secret store under references derived from the channel's ID, never in the record. Any number of channels can exist, several of one kind included, such as two Telegram bots with different tokens and chats. Each has its own pairing, update consumer, update offset and health. The record and its states are in the [data model](data-model.md#notification-channels).

The direction says what a channel is used for:

| Direction | Notifications (reminders, digests, the test message) | Updates from the peer | Actions on a notification |
| --- | --- | --- | --- |
| `inbound` | Never sent | A message becomes a task and is answered | None |
| `outbound` | Sent | Ignored once the channel is paired; while a pairing challenge is open, only its answer is taken | None |
| `both` | Sent | A message becomes a task and is answered | Offered and taken |

The answer to a captured message, with what was created and an Undo, is part of the capture, so an inbound channel sends it. Nothing else is sent through an inbound channel.

One package, `internal/channelrouting`, decides what leaves through a channel and builds every message an adapter sends. An adapter takes only its messages, so no text reaches a provider around these rules. A reminder is refused for the first of these that applies: the channel is paused, its direction is inbound only, it has no peer, the reminder is for another principal than the channel's owner, the audience (below) does not allow the task, or the task is less urgent than the channel's threshold. Otherwise it waits until the channel's grace after the alert has passed, so the native alert comes first and an occurrence acted on in the meantime is not sent, and until the channel's quiet hours are over. A digest is routed item by item: the message lists the tasks the audience allows and leaves out the others; the urgency threshold and the grace are for reminders and do not apply to it, the quiet hours do. A queued delivery is decided again immediately before it is sent, so a change to the channel, to an organization or to the task applies to it.

| Setting | Values | Default |
| --- | --- | --- |
| Content level | `full` (title and excerpt; the details on Open), `title`, `generic` (no text of any task) | `title` |
| Urgency threshold | The least urgency of a task whose reminders the channel carries | `urgent` |
| Grace | 0 to 24 hours after the alert | 5 minutes |
| Quiet hours | A daily window of wall-clock time in the channel's IANA zone, which may run over midnight | None |
| Audience | `personal`, `organizations` (named ones, with or without personal tasks) or `bound` (one organization) | `personal` |

Quiet hours follow the wall clock of the channel's zone: when a clock change repeats an hour of the window, the repeated hour is quiet too, and when it skips the end of the window, the window ends with the change. A notification held by quiet hours is sent when they end, unless its occurrence was snoozed, acknowledged or canceled by then.

The audience is the channel's organization policy ([security and policy](security-and-policy.md#1-three-independent-decisions)). A task leaves through a channel only when the audience allows its current effective organization, or personal for none, and every origin of its content; a task with content of unknown origin leaves through no channel. A message never shows more than the content level, and a task the audience does not allow is not named in any message, also not in the answer to its own capture. A task captured through a channel is personal by default; a channel bound to one organization gives its tasks that organization at once, as a CLI or MCP client may.

Actions on a notification are those of a native notification, Complete, Acknowledge and Snooze (15 minutes, 1 hour, tomorrow), and name the same occurrence ID and generation; Open sends the task at the channel's content level and is offered where that shows more than the reminder did, at `full`. An action travels through the provider as a reference: 46 bytes written as 62 URL-safe base64 characters, with the action, the occurrence or task ID, the generation or revision, the channel's pairing generation, an expiry and a 16-byte HMAC-SHA-256 tag under a key that belongs to the channel alone. A reference carries no text of a task and no secret, verifies only for the channel it was made for, and stops working when its action expires (7 days for a reminder's actions, 24 hours for Undo), when the channel is paired again or when the channel is removed.

Per-group opt-in is not part of this increment.

## Telegram: increment 1C

Telegram is the first channel adapter (P1-19). The user configures a bot and explicitly pairs their chat. Bind the chat by a short-lived pairing challenge and verify callback sender/chat; do not route by an ambiguous display name. Store the bot token in the secret store. Do not message task contacts automatically.

Use a short title/excerpt and a source/app link, with Acknowledge, Complete and Snooze buttons. Callback payloads carry opaque, bounded, authenticated references rather than secrets or full task data. Deduplicate update IDs and callbacks. Long polling works for the desktop; server mode may use verified HTTPS webhooks. Only one designated poller/webhook consumer owns a bot's updates at a time.

Honor provider retry hints, cap retries, show blocked-chat/bot-token errors and permit a test ping. User snooze suppresses that occurrence across enabled channels. A separate future emergency policy can be explicitly configured, but ordinary AI urgency does not defeat snooze or quiet hours.

## Web Push: phase 2

The web UI uses HTTPS, a service worker and a user-initiated permission request. Persist a push subscription per user/device, remove expired subscriptions, and provide a browser test. Native APNs is a separate optional channel, not required to implement standards-based Web Push.

A browser may receive a push without the page open, subject to platform behavior. A foreground websocket/event stream is not push. Keep payloads small; the application loads current authorized details when opened. A click revalidates login and task access. Push endpoints and subscription keys are credentials and are redacted from logs.

## Distributed ownership

In local mode the local core owns reminder scheduling. In server mode the server owns canonical occurrences and escalation; the desktop may schedule authorized offline local alerts within a declared horizon. A per-device delivery ledger and generation prevent routine duplicates. Offline snoozes and completions are queued and reconciled on reconnect; if Telegram already sent while the device was offline, the UI explains that state instead of claiming cancellation reached the server.

## Attention, digests and follow-up checks: increment 1C

P1-26 follow-up checks, P1-28 refresh policy and P1-29 attention policy use the existing P1-07 durable scheduler. A `ReviewCondition` due event is separate from a task deadline and does not complete the task. Any associated notification uses an ordinary `Reminder`/`ReminderOccurrence` linked by `review_condition_id`, preserving generation, snooze and idempotency rules. Rearm the existing plan when an explicit condition change requires it; never append another reminder on every poll, and respect the per-task reminder cap. A due condition stays visible until evidence satisfies it, it is rescheduled, or the user resolves it. Acknowledging its notification is not evidence that the condition was fulfilled.

Attention policy selects immediate alerts, digest items or searchable background context with an explanation. It coalesces related material changes and observes configured attention limits, quiet hours and feedback; it must not silently discard an explicit reminder or deadline because an informational digest is full. New evidence can make a previously quiet context relevant again. Delivery settings and detailed current-context semantics are defined in [Current context and attention](current-context.md).

Each digest records its exact included change IDs, context/evidence revisions, exclusions and per-channel delivery attempts. Its delivery bookkeeping is distinct from `ContextSeen`: generating a summary, provider acceptance or a successful notification attempt never marks a change seen. Omitted, deferred and undelivered changes remain available; a highest included sequence must not skip earlier omitted changes. Only an explicit `context_mark_seen` command can acknowledge changes actually exposed to the user. Reminder acknowledgement, digest delivery and reading progress remain separate states.

Before sending, revalidate permissions, current evidence/context revision and whether the change is still material. An obsolete planned digest is replaced or canceled rather than sending superseded advice. An unchanged check creates no new digest or notification. Source coverage and interpretation lag accompany a briefing when they limit its conclusions. An unavailable source produces a coalesced actionable status, not a repeated alert per failed scan. See [Refresh and reconciliation](refresh-and-reconciliation.md).

## Mandatory verification

Fake-clock tests cover date-only vs timed deadlines, DST gaps/folds, timezone changes, sleep recovery, quiet hours, snooze/end snooze, task completion and stale callback generation. Adapter contracts cover permission denial, duplicate updates, network ambiguity, rate limits, invalid token/subscription, device revocation and no alerts after access loss. Follow-up fixtures preserve reminder caps and distinguish condition satisfaction from alert acknowledgement. Digest fixtures cover omitted changes, failed/ambiguous delivery, concurrent context edits, generation replay and unchanged `ContextSeen` after delivery. Native UI tests exercise notification actions; browser tests exercise service workers; provider acceptance is not tested as proof of attention.

## Platform references

Checked 2026-11-25: [Apple User Notifications](https://developer.apple.com/documentation/usernotifications), [Apple Web Push](https://developer.apple.com/documentation/usernotifications/sending-web-push-notifications-in-web-apps-and-browsers), [Telegram Bot API](https://core.telegram.org/bots/api). Delivery rules and orchestration above are Taskline decisions; system/provider delivery remains best-effort.
