import Foundation
import Synchronization
import Testing

@testable import TasklineKit

/// Reminders through the store: the person's commands, a notification's
/// actions and the alert listing, against the fake core.
@MainActor
@Suite("Reminders in the store")
struct ReminderStoreTests {
    let core = FakeCore()
    let scratch: ScratchDirectory
    let stateStore: AppStateStore

    init() throws {
        scratch = try ScratchDirectory()
        stateStore = AppStateStore(url: URL(fileURLWithPath: scratch.path).appending(path: "app/state.json"))
        core.offerReminders()
    }

    private func started(follows: Bool = true) async -> TaskStore {
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        store.pollInterval = .milliseconds(20)
        store.hiddenPollInterval = .milliseconds(20)
        store.followsAlerts = follows
        store.start()
        await eventually("the store loads") { store.hasLoaded }
        return store
    }

    private func key(_ text: String) -> String { "00000000-0000-8000-8000-" + text }

    @Test func listsTheAlertsAndFollowsThemWhileHidden() async throws {
        let task = core.external(title: "Call the dentist")
        let store = await started()
        var listings = 0
        store.onAlerts = { listings += 1 }
        await eventually { store.alerts != nil }
        #expect(store.alerts?.upcoming.isEmpty == true)

        // Another client makes a reminder while no surface is visible: the
        // store hears of it and lists the alerts again.
        let reminder = core.externalReminder(task, at: Date().addingTimeInterval(3600))
        await eventually("the new alert is listed") { store.alerts?.upcoming.count == 1 }
        let alert = try #require(store.alerts?.upcoming.first)
        #expect(alert.taskID == task)
        #expect(alert.title == "Call the dentist")
        #expect(alert.occurrenceID == reminder.occurrence?.id)
        #expect(listings >= 1)

        // A change of the task changes what its alert shows.
        core.external(task) { $0.title = "Call the dentist today" }
        await eventually { store.alerts?.upcoming.first?.title == "Call the dentist today" }
    }

    @Test func aStoreThatDoesNotFollowAlertsNeverListsThem() async {
        core.external(title: "Quiet")
        let store = await started(follows: false)
        store.setVisible(.window, true)
        await eventually { core.calls(.changesList).count >= 3 }
        #expect(core.calls(.alertsList).isEmpty)
        #expect(store.alerts == nil)
    }

    @Test func anOlderCoreIsNotAskedForAlerts() async {
        core.state.withLock { $0.hello.methods.removeAll { $0 == IPC.Method.alertsList.rawValue } }
        let store = await started()
        store.refreshAlerts()
        await eventually { core.calls(.changesList).count >= 3 }
        #expect(core.calls(.alertsList).isEmpty)
        #expect(store.alerts == nil)
    }

    @Test func plansRemindersOfTheInspectedTask() async throws {
        let task = core.external(title: "Send the form")
        let store = await started()
        store.loadDetails(task)
        await eventually { store.reminders(of: task) != nil }
        #expect(store.reminders(of: task)?.isEmpty == true)

        let at = Date().addingTimeInterval(7200)
        let reminder = try #require(store.addReminder(to: task, at: at))
        #expect(store.reminders(of: task)?.map(\.id) == [reminder], "shown at once, before the core answers")
        await eventually { store.pendingCount == 0 }
        let stored = try #require(core.reminders(of: task).first)
        #expect(stored.id == reminder)
        #expect(abs(stored.remindAt.date.timeIntervalSince(at)) < 0.001)
        #expect(store.reminders(of: task)?.first?.occurrence?.state == .pending)
        #expect(core.tasks[task]?.revision == 1, "a reminder never changes the task")
        await eventually { store.alerts?.upcoming.map(\.reminderID) == [reminder] }

        let later = at.addingTimeInterval(3600)
        store.moveReminder(reminder, of: task, to: later)
        await eventually { store.pendingCount == 0 }
        let moved = try #require(core.reminders(of: task).first)
        #expect(moved.generation == 2)
        #expect(abs(moved.remindAt.date.timeIntervalSince(later)) < 0.001)
        #expect(store.reminders(of: task)?.first?.generation == 2)

        store.removeReminder(reminder, of: task)
        #expect(store.reminders(of: task)?.isEmpty == true)
        await eventually { store.pendingCount == 0 }
        #expect(core.reminders(of: task).isEmpty)
        await eventually { store.alerts?.upcoming.isEmpty == true }
        #expect(store.notices.isEmpty)
        #expect(store.addReminder(to: "unknown", at: at) == nil)
    }

    @Test func aRefusedReminderSaysWhy() async {
        let task = core.external(title: "Too late")
        let store = await started()
        store.addReminder(to: task, at: Date().addingTimeInterval(-60))
        await eventually { !store.notices.isEmpty }
        #expect(store.notices.first?.kind == .refused(title: "Too late", message: "validation_failed"))
        #expect(store.pendingCount == 0)
        #expect(store.task(task) != nil, "the task stays in the list")
    }

    @Test func snoozesATaskAndEndsTheSnooze() async throws {
        let task = core.external(title: "Later")
        let store = await started()
        let until = Date().addingTimeInterval(900)
        store.snooze(task, until: until)
        await eventually { store.snoozedUntil(task) != nil }
        let end = try #require(store.snoozedUntil(task))
        #expect(abs(end.timeIntervalSince(until)) < 0.001)
        #expect(core.reminders(of: task).map(\.bySnooze) == [true])
        #expect(core.tasks[task]?.revision == 1, "a snooze changes neither the task nor its deadline")

        store.endSnooze(task)
        await eventually { store.snoozedUntil(task) == nil && store.pendingCount == 0 }
        #expect(core.reminders(of: task).isEmpty)
    }

    /// A notification's Complete can launch the app before any list is
    /// loaded: it names its occurrence, not a revision, so an edit made
    /// since does not refuse it.
    @Test func completesFromANotificationBeforeTheListLoads() async throws {
        let task = core.external(title: "Pay the rent")
        let occurrence = try #require(core.externalReminder(task, at: Date().addingTimeInterval(-60)).occurrence)
        core.external(task) { $0.title = "Pay the rent today" }
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        let alert = AlertRef(taskID: task, occurrenceID: occurrence.id, generation: occurrence.generation)
        store.completeFromAlert(alert, key: key("000000000001"))
        store.completeFromAlert(alert, key: key("000000000001"))
        #expect(store.pendingCount == 1, "the system delivering the response twice queues one command")
        #expect(store.answeredOccurrences == [occurrence.id])
        store.start()
        await eventually { core.tasks[task]?.status == .completed && store.pendingCount == 0 }
        #expect(core.calls(.tasksComplete).count == 1)
        #expect(store.answeredOccurrences.isEmpty)
        #expect(store.notices.isEmpty)
    }

    /// The person completed the task in the list and undid that; the old
    /// banner's Complete is then stale and the reopen stands
    /// (docs/data-model.md §7).
    @Test func aStaleNotificationDoesNotUndoALaterReopen() async throws {
        let task = core.external(title: "Mail the forms", pinned: true)
        let occurrence = try #require(core.externalReminder(task, at: Date().addingTimeInterval(-60)).occurrence)
        let store = await started()
        store.complete(task)
        await eventually { core.tasks[task]?.status == .completed && store.pendingCount == 0 }
        store.undoComplete(task)
        await eventually { core.tasks[task]?.status == .open && store.pendingCount == 0 }

        let alert = AlertRef(taskID: task, occurrenceID: occurrence.id, generation: occurrence.generation)
        store.completeFromAlert(alert, key: key("000000000002"))
        await eventually { store.pendingCount == 0 && core.calls(.tasksComplete).count == 2 }
        #expect(core.tasks[task]?.status == .open, "an old notification undid the person's later reopen")
        #expect(store.notices.isEmpty, "a stale action is not an error")
        #expect(store.rows(.next).map(\.id) == [task])
    }

    /// A banner is snoozed, fires again at the new time and is snoozed
    /// again, with the keys the responses derive: the second snooze is a
    /// command of its own and applies. A click on the first banner, still
    /// on screen, is stale and leaves the snooze.
    @Test func aBannerSnoozedTwiceMovesTwice() async throws {
        let task = core.external(title: "Water the plants")
        let reminder = core.externalReminder(task, at: Date().addingTimeInterval(-60))
        let occurrence = try #require(reminder.occurrence)
        let alert = AlertRef(taskID: task, occurrenceID: occurrence.id, generation: occurrence.generation)
        let identifier = AlertIdentifier.of(alert)
        let store = await started()
        await eventually { store.alerts?.due.count == 1 }

        let first = TaskNotificationResponse(
            action: .snooze(.fifteenMinutes), members: [alert], notificationID: identifier,
            alertAt: occurrence.dueAt.date)
        let until = Date().addingTimeInterval(900)
        store.snooze(alert, until: until, key: first.idempotencyKey(for: alert))
        #expect(store.answeredOccurrences == [occurrence.id])
        await eventually { store.pendingCount == 0 }
        await eventually { store.alerts?.upcoming.first?.state == .snoozed }
        #expect(store.alerts?.due.isEmpty == true)
        #expect(store.alerts?.upcoming.first?.occurrenceID == occurrence.id, "a snooze keeps the occurrence")

        // A click on the old banner now: the alert's time is ahead again,
        // so the acknowledgement is stale and the snooze stays.
        var click = first
        click.action = .open
        store.acknowledge(alert, key: click.idempotencyKey(for: alert))
        await eventually { store.pendingCount == 0 && core.calls(.remindersAcknowledge).count == 1 }
        #expect(core.reminders(of: task).first?.occurrence?.state == .snoozed)

        // The time came: the banner fires again under the same identifier
        // and is snoozed again, to another end.
        core.setClock(until.addingTimeInterval(1))
        let again = TaskNotificationResponse(
            action: .snooze(.fifteenMinutes), members: [alert], notificationID: identifier, alertAt: until)
        #expect(again.idempotencyKey(for: alert) != first.idempotencyKey(for: alert))
        let later = until.addingTimeInterval(900)
        store.snooze(alert, until: later, key: again.idempotencyKey(for: alert))
        await eventually { store.pendingCount == 0 && core.calls(.tasksSnooze).count == 2 }
        let moved = try #require(core.reminders(of: task).first?.occurrence?.snoozedUntil)
        #expect(abs(moved.date.timeIntervalSince(later)) < 0.001, "the second snooze applied")

        // Once that time has come too, the click acknowledges the alert.
        core.setClock(later.addingTimeInterval(1))
        var seen = again
        seen.action = .open
        seen.alertAt = later
        store.acknowledge(alert, key: seen.idempotencyKey(for: alert))
        await eventually { core.reminders(of: task).isEmpty && store.pendingCount == 0 }
        await eventually { store.alerts?.due.isEmpty == true && store.alerts?.upcoming.isEmpty == true }
        #expect(store.notices.isEmpty)
    }

    /// The core refuses a notification's action: the record of the banner
    /// goes, so the alert, which is still due, is handed to the system
    /// again (docs/notifications.md).
    @Test func aRefusedActionForgetsTheBanner() async throws {
        let task = core.external(title: "Refused")
        let occurrence = try #require(core.externalReminder(task, at: Date().addingTimeInterval(-60)).occurrence)
        let alert = AlertRef(taskID: task, occurrenceID: occurrence.id, generation: occurrence.generation)
        let store = await started()
        let shown = DeliveryLedger.Delivery(
            id: AlertIdentifier.of(alert), at: occurrence.dueAt.date, signature: "s", state: .attempted,
            members: [occurrence.id])
        let other = DeliveryLedger.Delivery(
            id: "reminder.other.1", at: occurrence.dueAt.date, signature: "s", state: .attempted, members: ["other"])
        store.deliveryLedger = DeliveryLedger(deliveries: [shown, other])
        // A snooze whose end has passed by the time the core sees it.
        store.snooze(alert, until: Date().addingTimeInterval(-1), key: key("000000000009"))
        await eventually { store.pendingCount == 0 }
        #expect(store.deliveryLedger.deliveries == [other])
        #expect(store.notices.isEmpty)
        await eventually { store.alerts?.due.map(\.occurrenceID) == [occurrence.id] }
    }

    @Test func aQueuedCompletionEndsTheTasksAlerts() async throws {
        let task = core.external(title: "Done soon")
        let store = TaskStore(provider: FakeProvider(core: core, failure: .startTimedOut), stateStore: stateStore)
        var asked = 0
        store.onAlerts = { asked += 1 }
        #expect(store.leavingTasks.isEmpty)
        let occurrence = try #require(core.externalReminder(task, at: Date().addingTimeInterval(-60)).occurrence)
        store.completeFromAlert(
            AlertRef(taskID: task, occurrenceID: occurrence.id, generation: 1), key: key("00000000000a"))
        #expect(store.leavingTasks == [task])
        #expect(asked == 1, "the adapter reconciles at once")
    }

    /// An action whose occurrence the store no longer has, as after a
    /// restore from a backup, is dropped without a notice, and the task
    /// stays.
    @Test func anActionOnAnUnknownOccurrenceIsDroppedQuietly() async {
        let task = core.external(title: "Restored")
        let store = await started()
        let alert = AlertRef(taskID: task, occurrenceID: "gone", generation: 2)
        store.snooze(alert, until: Date().addingTimeInterval(900), key: key("000000000006"))
        store.completeFromAlert(alert, key: key("000000000007"))
        await eventually { store.pendingCount == 0 }
        #expect(store.notices.isEmpty)
        #expect(core.tasks[task]?.status == .open)
        #expect(store.task(task) != nil)
    }

    /// The commands wait on disk with their keys while the core is away,
    /// and the ledger of what was handed to the system is kept with them.
    @Test func queuedActionsAndTheLedgerSurviveARestart() async throws {
        let task = core.external(title: "Offline")
        let occurrence = try #require(core.externalReminder(task, at: Date().addingTimeInterval(-60)).occurrence)
        let alert = AlertRef(taskID: task, occurrenceID: occurrence.id, generation: occurrence.generation)
        let offline = TaskStore(provider: FakeProvider(core: core, failure: .startTimedOut), stateStore: stateStore)
        offline.snooze(alert, until: Date().addingTimeInterval(900), key: key("000000000008"))
        let delivery = DeliveryLedger.Delivery(
            id: AlertIdentifier.of(alert), at: occurrence.dueAt.date, signature: "s", state: .attempted)
        offline.deliveryLedger = DeliveryLedger(deliveries: [delivery])

        let store = await started()
        #expect(store.deliveryLedger.deliveries == [delivery])
        await eventually { store.pendingCount == 0 }
        #expect(core.calls(.tasksSnooze).map(\.key) == [key("000000000008")])
        #expect(core.reminders(of: task).first?.occurrence?.state == .snoozed)
    }
}
