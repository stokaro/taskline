import Foundation
import Synchronization
import Testing
import UserNotifications

@testable import TasklineKit

/// A notification center that records what the adapter asks of it and
/// holds requests as the system does: a request with a time ahead is
/// pending, one without is delivered at once.
final class FakeNotificationCenter: NotificationCenterClient {
    /// A registered action, as plain values.
    struct Action: Equatable, Sendable {
        var identifier: String
        var title: String
        var foreground: Bool
    }

    struct State {
        var permission: NotificationPermission = .authorized
        /// What a request for permission is answered with.
        var answer: NotificationPermission = .authorized
        var requests = 0
        /// The registered categories, their actions and whether a
        /// dismissal is reported.
        var categories: [String: [Action]] = [:]
        var reportsDismissal: Set<String> = []
        var scheduled: [TaskNotificationRequest] = []
        var pending: Set<String> = []
        var delivered: Set<String> = []
        var removedPending: [String] = []
        var removedDelivered: [String] = []
        /// Identifiers the system refuses to take.
        var refused: Set<String> = []
        var beforeSchedule: (@MainActor @Sendable () -> Void)?
    }

    struct Refused: Error {}

    let state = Mutex(State())

    init(permission: NotificationPermission = .authorized) {
        state.withLock { $0.permission = permission }
    }

    func permission() async -> NotificationPermission { state.withLock { $0.permission } }

    func requestPermission() async -> NotificationPermission {
        state.withLock { state in
            state.requests += 1
            if state.permission == .notDetermined { state.permission = state.answer }
            return state.permission
        }
    }

    func setNotificationCategories(_ categories: Set<UNNotificationCategory>) {
        var registered: [String: [Action]] = [:]
        var dismissal: Set<String> = []
        for category in categories {
            registered[category.identifier] = category.actions.map {
                Action(identifier: $0.identifier, title: $0.title, foreground: $0.options.contains(.foreground))
            }
            if category.options.contains(.customDismissAction) { dismissal.insert(category.identifier) }
        }
        state.withLock {
            $0.categories = registered
            $0.reportsDismissal = dismissal
        }
    }

    func schedule(_ notification: TaskNotificationRequest) async throws {
        let interrupt = state.withLock { state in
            defer { state.beforeSchedule = nil }
            return state.beforeSchedule
        }
        await interrupt?()
        try state.withLock { state in
            guard !state.refused.contains(notification.identifier) else { throw Refused() }
            state.scheduled.append(notification)
            if notification.fireAt == nil {
                state.delivered.insert(notification.identifier)
            } else {
                state.pending.insert(notification.identifier)
            }
        }
    }

    func pendingIdentifiers() async -> Set<String> { state.withLock { $0.pending } }

    func deliveredIdentifiers() async -> Set<String> { state.withLock { $0.delivered } }

    func removePendingNotificationRequests(withIdentifiers identifiers: [String]) {
        state.withLock {
            $0.removedPending += identifiers
            $0.pending.subtract(identifiers)
        }
    }

    func removeDeliveredNotifications(withIdentifiers identifiers: [String]) {
        state.withLock {
            $0.removedDelivered += identifiers
            $0.delivered.subtract(identifiers)
        }
    }

    /// The system shows a pending request: its time came.
    func fire(_ identifier: String) {
        state.withLock {
            if $0.pending.remove(identifier) != nil { $0.delivered.insert(identifier) }
        }
    }
}

/// The alerts and the commands of the adapter, without a store.
@MainActor
final class FakeAlertSource: AlertSource {
    var deliverySuspended = false
    var alerts: IPC.ListAlertsResult?
    var deliveryLedger = DeliveryLedger()
    var answeredOccurrences: Set<String> = []
    var leavingTasks: Set<String> = []
    var refreshes = 0
    var completed: [String] = []
    var snoozed: [String] = []
    var acknowledged: [String] = []
    var keys: [String] = []

    func refreshAlerts() { refreshes += 1 }

    func refreshAfterWake() {
        alerts = nil
        refreshAlerts()
    }

    func completeFromAlert(_ alert: AlertRef, key: String) {
        completed.append("\(alert.taskID)/\(alert.occurrenceID).\(alert.generation)")
        keys.append(key)
    }

    func snooze(_ alert: AlertRef, until: Date, key: String) {
        snoozed.append("\(alert.occurrenceID).\(alert.generation)@\(Int(until.timeIntervalSince1970))")
        keys.append(key)
    }

    func acknowledge(_ alert: AlertRef, key: String) {
        acknowledged.append("\(alert.occurrenceID).\(alert.generation)")
        keys.append(key)
    }
}

@MainActor
@Suite("Notification adapter")
struct NotificationAdapterTests {
    let center = FakeNotificationCenter()
    let source = FakeAlertSource()
    let now = Date(timeIntervalSince1970: 1_800_000_000)

    private var texts: TaskNotifications.Texts {
        TaskNotifications.Texts(
            complete: "Выполнить", snooze: { "snooze \($0.rawValue)" }, reminder: "Напоминание",
            missedTitle: { "missed \($0)" }, missedBody: { "\($0.joined(separator: ", ")) of \($1)" })
    }

    func adapter(_ center: FakeNotificationCenter? = nil, zone: String = "Europe/Prague") -> TaskNotifications {
        let now = now
        return TaskNotifications(
            center: center ?? self.center, source: source, texts: texts, now: { now },
            zone: { TimeZone(identifier: zone) ?? .gmt })
    }

    func alert(
        _ task: String, _ occurrence: String, in seconds: TimeInterval, generation: Int64 = 1
    )
        -> IPC.Alert
    {
        IPC.Alert(
            taskID: task, title: "Task \(task)", reminderID: "r-\(occurrence)", occurrenceID: occurrence,
            generation: generation, alertAt: Timestamp(now.addingTimeInterval(seconds)))
    }

    /// The instant a trigger names, read from its components, so the test
    /// does not depend on the day it runs.
    private static func instant(of trigger: UNCalendarNotificationTrigger) -> Date? {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .gmt
        return calendar.date(from: trigger.dateComponents)
    }

    func ref(_ task: String, _ occurrence: String, _ generation: Int64 = 1) -> AlertRef {
        AlertRef(taskID: task, occurrenceID: occurrence, generation: generation)
    }

    @Test func registersFourActionsNoneOfWhichOpensTheApp() {
        adapter().register()
        let (categories, dismissal) = center.state.withLock { ($0.categories, $0.reportsDismissal) }
        #expect(
            categories[TaskNotifications.category] == [
                .init(identifier: "complete", title: "Выполнить", foreground: false),
                .init(identifier: "snooze.15m", title: "snooze fifteenMinutes", foreground: false),
                .init(identifier: "snooze.1h", title: "snooze oneHour", foreground: false),
                .init(identifier: "snooze.tomorrow", title: "snooze tomorrow", foreground: false),
            ], "Complete and three snoozes, under the app's titles (docs/ux.md §8)")
        #expect(categories[TaskNotifications.summaryCategory]?.isEmpty == true, "the summary has no actions")
        #expect(dismissal == [TaskNotifications.category], "closing an alert is reported")
    }

    @Test func schedulesWhatTheListingHolds() async throws {
        source.alerts = IPC.ListAlertsResult(
            at: Timestamp(now), upcoming: [alert("t-1", "o-1", in: 600), alert("t-1", "o-2", in: 600)])
        let adapter = adapter()
        await adapter.reconcile()
        #expect(adapter.permission == .authorized)
        let scheduled = try #require(center.state.withLock { $0.scheduled }.first)
        #expect(scheduled.identifier == "reminder.o-1.1")
        #expect(scheduled.members == [ref("t-1", "o-1"), ref("t-1", "o-2")], "one alert for both occurrences")
        // What the system receives.
        let request = scheduled.request(now: now)
        #expect(request.identifier == "reminder.o-1.1")
        #expect(request.content.title == "Task t-1")
        #expect(request.content.body == "Напоминание")
        #expect(request.content.categoryIdentifier == TaskNotifications.category)
        #expect(request.content.threadIdentifier == "t-1")
        let trigger = try #require(request.trigger as? UNCalendarNotificationTrigger)
        #expect(!trigger.repeats)
        #expect(Self.instant(of: trigger) == now.addingTimeInterval(600))
        // Its actions name every occurrence again.
        let response = try #require(
            TaskNotificationResponse(
                actionIdentifier: "complete", userInfo: request.content.userInfo, notificationID: request.identifier))
        #expect(
            response
                == .init(
                    action: .complete, members: scheduled.members, notificationID: "reminder.o-1.1",
                    alertAt: now.addingTimeInterval(600)), "the action names the occurrences and the alert time")
        #expect(source.deliveryLedger.deliveries.map(\.id) == ["reminder.o-1.1"])
        #expect(adapter.hasPendingCheck, "it reads the listing again before the alert")

        // A second reconcile, as after a restart of the core, adds nothing.
        await adapter.reconcile()
        #expect(center.state.withLock { $0.scheduled }.count == 1)
    }

    @Test func aTriggerNeverFiresBeforeItsAlert() throws {
        let request = TaskNotificationRequest(
            identifier: "reminder.o-1.1", title: "T", body: "B", category: TaskNotifications.category,
            members: [ref("t-1", "o-1")], fireAt: now.addingTimeInterval(90.25))
        let trigger = try #require(request.trigger(now: now))
        #expect(Self.instant(of: trigger) == now.addingTimeInterval(91), "the next whole second")
        #expect(trigger.dateComponents.timeZone == .gmt, "an instant, not a time on the local clock")
        var due = request
        due.fireAt = now.addingTimeInterval(0.5)
        #expect(due.trigger(now: now).flatMap(Self.instant) == now.addingTimeInterval(1), "ahead, however little")
        due.fireAt = now
        #expect(due.trigger(now: now) == nil, "a time that has come is shown at once")
        due.fireAt = nil
        #expect(due.trigger(now: now) == nil)
    }

    @Test func reviewSurvivesPartialCoverageThenLosesItsDeliveredBannerOnReply() async {
        let adapter = adapter()
        let followUp = alert("wait", "reply", in: 600, generation: 3)
        let independent = alert("wait", "manual", in: 3600)
        let listing = IPC.ListAlertsResult(at: Timestamp(now), upcoming: [followUp, independent])
        source.alerts = listing
        await adapter.reconcile()
        // Incomplete source checks leave the same occurrence in the core listing.
        await adapter.reconcile()
        let banner = "reminder.reply.3"
        #expect(center.state.withLock { $0.pending } == [banner, "reminder.manual.1"])
        #expect(center.state.withLock { $0.scheduled.count } == 2)
        center.fire(banner)
        source.alerts = IPC.ListAlertsResult(at: Timestamp(now), upcoming: [independent])
        await adapter.reconcile()
        await adapter.reconcile()
        #expect(center.state.withLock { $0.removedDelivered } == [banner])
        #expect(center.state.withLock { $0.pending } == ["reminder.manual.1"])
        #expect(center.state.withLock { $0.delivered.isEmpty })
        #expect(source.completed.isEmpty)
    }

    @Test func withdrawsWhatLeftTheListing() async {
        let adapter = adapter()
        source.alerts = IPC.ListAlertsResult(at: Timestamp(now), upcoming: [alert("t-1", "o-1", in: 600)])
        await adapter.reconcile()
        // The task was completed elsewhere.
        source.alerts = IPC.ListAlertsResult(at: Timestamp(now))
        await adapter.reconcile()
        #expect(center.state.withLock { $0.removedPending } == ["reminder.o-1.1"])
        #expect(center.state.withLock { $0.pending }.isEmpty)
        #expect(source.deliveryLedger.isEmpty)
        #expect(!adapter.hasPendingCheck)
    }

    @Test(arguments: [NotificationPermission.denied, .notDetermined])
    func schedulesNothingWithoutPermission(_ permission: NotificationPermission) async {
        let center = FakeNotificationCenter(permission: permission)
        source.alerts = IPC.ListAlertsResult(
            at: Timestamp(now), due: [alert("t-2", "o-2", in: -60)], upcoming: [alert("t-1", "o-1", in: 600)])
        let adapter = adapter(center)
        await adapter.reconcile()
        #expect(adapter.permission == permission)
        #expect(center.state.withLock { $0.scheduled }.isEmpty)
        #expect(center.state.withLock { $0.requests } == 0, "a reconcile never asks for permission itself")
        #expect(source.deliveryLedger.isEmpty)
    }

    @Test func askingForPermissionSchedulesWhatWaited() async {
        let center = FakeNotificationCenter(permission: .notDetermined)
        source.alerts = IPC.ListAlertsResult(at: Timestamp(now), upcoming: [alert("t-1", "o-1", in: 600)])
        let adapter = adapter(center)
        await adapter.reconcile()
        await adapter.requestPermission()
        #expect(adapter.permission == .authorized)
        #expect(center.state.withLock { $0.scheduled }.map(\.identifier) == ["reminder.o-1.1"])
    }

    @Test func aRefusedRequestIsTriedAgain() async {
        center.state.withLock { $0.refused = ["reminder.o-1.1"] }
        source.alerts = IPC.ListAlertsResult(at: Timestamp(now), upcoming: [alert("t-1", "o-1", in: 600)])
        let adapter = adapter()
        await adapter.reconcile()
        #expect(adapter.failedRequests == 1)
        #expect(source.deliveryLedger.isEmpty, "a request the system did not take has no record")
        center.state.withLock { $0.refused = [] }
        await adapter.reconcile()
        #expect(adapter.failedRequests == 0)
        #expect(center.state.withLock { $0.pending } == ["reminder.o-1.1"])
    }

    @Test func manyMissedAlertsBecomeOneSummary() async throws {
        source.alerts = IPC.ListAlertsResult(
            at: Timestamp(now), due: (1...5).map { alert("t-\($0)", "o-\($0)", in: -TimeInterval($0) * 60) })
        await adapter().reconcile()
        let scheduled = center.state.withLock { $0.scheduled }
        #expect(scheduled.map(\.identifier) == [AlertIdentifier.summary])
        let summary = try #require(scheduled.first)
        #expect(summary.title == "missed 5")
        #expect(summary.body == "Task t-1, Task t-2, Task t-3 of 5")
        #expect(summary.category == TaskNotifications.summaryCategory)
        #expect(summary.request(now: now).trigger == nil)
    }

    @Test func aRefusedSummaryKeepsEveryMissedAlertEligible() async {
        let adapter = adapter()
        center.state.withLock { $0.refused = [AlertIdentifier.summary] }
        source.alerts = IPC.ListAlertsResult(
            at: Timestamp(now), due: (1...5).map { alert("t-\($0)", "o-\($0)", in: -TimeInterval($0)) })
        await adapter.reconcile()
        #expect(adapter.failedRequests == 1)
        #expect(adapter.hasPendingCheck)
        #expect(source.deliveryLedger.isEmpty)
        center.state.withLock { $0.refused = [] }
        await adapter.reconcile()
        await adapter.reconcile()
        #expect(source.deliveryLedger.deliveries.count == 5)
        #expect(center.state.withLock { $0.scheduled }.map(\.identifier) == [AlertIdentifier.summary])
        #expect(!adapter.hasPendingCheck)
    }

    @Test func aRefusedTaskBannerKeepsAllItsOccurrencesEligible() async {
        let adapter = adapter()
        center.state.withLock { $0.refused = ["reminder.a.1"] }
        source.alerts = IPC.ListAlertsResult(
            at: Timestamp(now), due: [alert("first", "a", in: -60), alert("first", "b", in: -90)])
        await adapter.reconcile()
        #expect(source.deliveryLedger.isEmpty)
        center.state.withLock { $0.refused = [] }
        await adapter.reconcile()
        #expect(source.deliveryLedger.deliveries.count == 2)
        #expect(center.state.withLock { $0.scheduled.first?.members.count } == 2)
    }

    @Test func wakeOnlyRetriesTheMissedBannerThatWasNotSent() async {
        let adapter = adapter()
        let listing = IPC.ListAlertsResult(
            at: Timestamp(now), due: [alert("first", "a", in: -60), alert("second", "b", in: -90)])
        source.alerts = listing
        center.state.withLock { state in
            state.beforeSchedule = {
                adapter.prepareForSleep()
                adapter.wake()
            }
        }
        await adapter.reconcile()
        #expect(source.deliveryLedger.deliveries.count == 1)
        #expect(source.alerts == nil)
        source.alerts = listing
        await adapter.reconcile()
        #expect(source.deliveryLedger.deliveries.count == 2)
        #expect(center.state.withLock { $0.scheduled }.map(\.identifier) == ["reminder.a.1", "reminder.b.1"])
    }

    @Test func completeActsOnTheOccurrenceAndWithdrawsTheNotification() {
        let adapter = adapter()
        let response = TaskNotificationResponse(
            action: .complete, members: [ref("t-3", "o-3", 2), ref("t-3", "o-4")], notificationID: "reminder.o-3.2")
        adapter.handle(response)
        #expect(source.completed == ["t-3/o-3.2"], "completing the task cancels every alert of it")
        #expect(source.keys == [response.idempotencyKey(for: ref("t-3", "o-3", 2))])
        #expect(center.state.withLock { $0.removedDelivered } == ["reminder.o-3.2"])
        #expect(center.state.withLock { $0.removedPending } == ["reminder.o-3.2"])
    }

    @Test(arguments: [
        (SnoozePreset.fifteenMinutes, 1_800_000_900), (.oneHour, 1_800_003_600),
        // 1 800 000 000 is 2027-01-15 08:00 UTC, 09:00 in Prague; tomorrow
        // at 09:00 there is 24 hours later.
        (.tomorrow, 1_800_086_400),
    ])
    func snoozeMovesEveryOccurrenceOfTheNotification(_ preset: SnoozePreset, _ until: Int) {
        let adapter = adapter()
        let response = TaskNotificationResponse(
            action: .snooze(preset), members: [ref("t-1", "o-1"), ref("t-1", "o-2", 3)],
            notificationID: "reminder.o-1.1")
        adapter.handle(response)
        #expect(source.snoozed == ["o-1.1@\(until)", "o-2.3@\(until)"])
        #expect(Set(source.keys).count == 2, "a key per occurrence")
        #expect(center.state.withLock { $0.removedDelivered } == ["reminder.o-1.1"])
        #expect(source.completed.isEmpty && source.acknowledged.isEmpty)
    }

    @Test func aClickOpensTheTaskAndAcknowledges() {
        let adapter = adapter()
        var opened: [String] = []
        adapter.onOpen = { opened.append($0) }
        adapter.handle(.init(action: .open, members: [ref("t-4", "o-4")], notificationID: "reminder.o-4.1"))
        #expect(opened == ["t-4"])
        #expect(source.acknowledged == ["o-4.1"])
        // Closing the alert acknowledges it and opens nothing.
        adapter.handle(.init(action: .dismiss, members: [ref("t-5", "o-5")], notificationID: "reminder.o-5.1"))
        #expect(opened == ["t-4"])
        #expect(source.acknowledged == ["o-4.1", "o-5.1"])
    }

    @Test func theSummaryOpensWhatIsDue() {
        let adapter = adapter()
        var shown = 0
        adapter.onOpenDue = { shown += 1 }
        adapter.handle(.init(action: .open, members: [], notificationID: AlertIdentifier.summary))
        adapter.handle(.init(action: .dismiss, members: [], notificationID: AlertIdentifier.summary))
        #expect(shown == 1)
        #expect(source.acknowledged.isEmpty, "no single alert was shown")
    }

    @Test func reducesTheSystemsResponses() throws {
        let alerts: [[String: Any]] = [["occurrence_id": "o-1", "generation": NSNumber(value: 2)]]
        let info: [AnyHashable: Any] = ["task_id": "t-1", "alerts": alerts]
        let cases: [(String, TaskNotificationResponse.Action)] = [
            ("complete", .complete), ("snooze.15m", .snooze(.fifteenMinutes)), ("snooze.1h", .snooze(.oneHour)),
            ("snooze.tomorrow", .snooze(.tomorrow)), (UNNotificationDefaultActionIdentifier, .open),
            (UNNotificationDismissActionIdentifier, .dismiss),
        ]
        for (identifier, action) in cases {
            let response = TaskNotificationResponse(
                actionIdentifier: identifier, userInfo: info, notificationID: "reminder.o-1.2")
            #expect(
                response == .init(action: action, members: [ref("t-1", "o-1", 2)], notificationID: "reminder.o-1.2"))
        }
        #expect(TaskNotificationResponse(actionIdentifier: "archive", userInfo: info, notificationID: "x") == nil)
        #expect(TaskNotificationResponse(actionIdentifier: "complete", userInfo: [:], notificationID: "x") == nil)
        #expect(
            TaskNotificationResponse(
                actionIdentifier: "complete", userInfo: ["task_id": "t-1", "alerts": [["occurrence_id": "o-1"]]],
                notificationID: "x") == nil, "an occurrence without its generation")
        let summary = TaskNotificationResponse(
            actionIdentifier: UNNotificationDefaultActionIdentifier, userInfo: [:],
            notificationID: AlertIdentifier.summary)
        #expect(summary?.members.isEmpty == true)
    }

    /// The system can deliver a response twice, also across a relaunch:
    /// the key is the same, so the core runs the command once.
    @Test func theKeyNamesTheResponse() {
        let member = ref("t-1", "o-1", 2)
        let complete = TaskNotificationResponse(action: .complete, members: [member], notificationID: "reminder.o-1.2")
        let key = complete.idempotencyKey(for: member)
        #expect(key == complete.idempotencyKey(for: member))
        #expect(UUID(uuidString: key)?.uuidString.lowercased() == key)
        #expect(key.dropFirst(14).first == "8", "a version 8 UUID")
        var other = complete
        other.action = .snooze(.oneHour)
        #expect(other.idempotencyKey(for: member) != key)
        #expect(complete.idempotencyKey(for: ref("t-1", "o-1", 3)) != key, "another generation is another alert")
        #expect(complete.idempotencyKey(for: ref("t-1", "o-2", 2)) != key)
    }

    /// A snooze keeps the notification's identifier. The banner that fires
    /// again at the new time is another alert: the same action on it has a
    /// key of its own, or the core would refuse it as a reuse of the first.
    @Test func aBannerThatFiredAgainHasKeysOfItsOwn() async throws {
        let member = ref("t-1", "o-1")
        var keys: Set<String> = []
        for seconds in [600.0, 4200.0] {
            source.alerts = IPC.ListAlertsResult(at: Timestamp(now), upcoming: [alert("t-1", "o-1", in: seconds)])
            let center = FakeNotificationCenter()
            await adapter(center).reconcile()
            let request = try #require(center.state.withLock { $0.scheduled }.first).request(now: now)
            #expect(request.identifier == "reminder.o-1.1", "the identifier is the same both times")
            for action in ["snooze.15m", UNNotificationDefaultActionIdentifier] {
                let response = try #require(
                    TaskNotificationResponse(
                        actionIdentifier: action, userInfo: request.content.userInfo,
                        notificationID: request.identifier))
                #expect(response.alertAt == now.addingTimeInterval(seconds))
                keys.insert(response.idempotencyKey(for: member))
            }
            source.deliveryLedger = DeliveryLedger()
        }
        #expect(keys.count == 4, "two actions on each of two alert times")
    }

    /// Before the Mac sleeps the pending requests go, so the wake cannot
    /// show a whole horizon at once: the reconcile after it coalesces what
    /// came due (docs/notifications.md).
    @Test func sleepWithdrawsThePendingRequests() async {
        source.alerts = IPC.ListAlertsResult(
            at: Timestamp(now), upcoming: (1...5).map { alert("t-\($0)", "o-\($0)", in: TimeInterval($0) * 600) })
        let adapter = adapter()
        await adapter.reconcile()
        #expect(center.state.withLock { $0.pending }.count == 5)
        adapter.prepareForSleep()
        #expect(center.state.withLock { $0.pending }.isEmpty)
        #expect(source.deliveryLedger.isEmpty, "a withdrawn request keeps no record")
        #expect(!adapter.hasPendingCheck)
        // A listing arriving while asleep cannot put the requests back.
        await adapter.reconcile()
        adapter.refresh()
        #expect(source.refreshes == 0)
        #expect(center.state.withLock { $0.pending }.isEmpty)
        // The wake: all five came due meanwhile, and one summary stands
        // for them.
        adapter.wake()
        #expect(source.refreshes == 1)
        source.alerts = IPC.ListAlertsResult(
            at: Timestamp(now), due: (1...5).map { alert("t-\($0)", "o-\($0)", in: -TimeInterval($0)) })
        await adapter.reconcile()
        #expect(center.state.withLock { $0.delivered } == [AlertIdentifier.summary])
    }

    @Test func wakeDiscardsBothCachedAndInFlightListings() async throws {
        let core = FakeCore()
        core.offerReminders()
        core.setClock(now)
        for index in 1...5 {
            let task = core.external(title: "Reminder \(index)")
            core.externalReminder(task, at: now.addingTimeInterval(60))
        }
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: nil)
        store.followsAlerts = true
        let later = now.addingTimeInterval(120)
        let adapter = TaskNotifications(center: center, source: store, texts: texts, now: { later })
        try await store.loadAlerts(FakeSession(core: core))
        #expect(store.alerts?.upcoming.count == 5)
        store.refreshAlerts()
        var published = 0
        store.onAlerts = { published += 1 }
        let delayed = FakeSession(core: core) {
            adapter.prepareForSleep()
            core.setClock(later)
            adapter.wake()
        }
        try await store.loadAlerts(delayed)
        #expect(published == 0)
        #expect(store.alerts == nil)
        await adapter.reconcile()
        #expect(center.state.withLock { $0.scheduled }.isEmpty)

        try await store.loadAlerts(FakeSession(core: core))
        #expect(published == 1)
        #expect(store.alerts?.due.count == 5)
        await adapter.reconcile()
        #expect(center.state.withLock { $0.scheduled }.map(\.identifier) == [AlertIdentifier.summary])
    }

    @Test func sleepDuringSubmissionDiscardsTheOldPlan() async {
        let adapter = adapter()
        source.alerts = IPC.ListAlertsResult(
            at: Timestamp(now), upcoming: [alert("first", "a", in: 600), alert("second", "b", in: 900)])
        center.state.withLock { state in
            state.beforeSchedule = {
                adapter.prepareForSleep()
                adapter.wake()
            }
        }
        await adapter.reconcile()
        #expect(center.state.withLock { $0.scheduled.count } == 1)
        #expect(center.state.withLock { $0.pending }.isEmpty)
        #expect(source.deliveryLedger.isEmpty)
        #expect(!adapter.hasPendingCheck)
        #expect(source.refreshes == 1)

        source.alerts = IPC.ListAlertsResult(at: Timestamp(now), upcoming: [alert("second", "b", in: 900)])
        await adapter.reconcile()
        #expect(center.state.withLock { $0.pending } == ["reminder.b.1"])
    }

    @Test func sleepCancelsARetryEvenWithoutPendingRequests() async {
        let adapter = adapter()
        center.state.withLock { $0.refused = ["reminder.a.1"] }
        source.alerts = IPC.ListAlertsResult(at: Timestamp(now), upcoming: [alert("first", "a", in: 600)])
        await adapter.reconcile()
        #expect(adapter.hasPendingCheck)
        #expect(source.deliveryLedger.isEmpty)
        adapter.prepareForSleep()
        #expect(!adapter.hasPendingCheck)
        adapter.stop()
        adapter.wake()
        #expect(source.refreshes == 0)
    }

    @Test func tomorrowUsesTheZoneAtTheTimeOfTheAction() throws {
        final class Zone: Sendable {
            let current = Mutex<TimeZone>(.gmt)
        }
        let zone = Zone()
        let now = now
        let adapter = TaskNotifications(
            center: center, source: source, texts: texts, now: { now },
            zone: { zone.current.withLock { $0 } })
        let events = NotificationCenter()
        let observer = SystemEvents([(events, .NSSystemTimeZoneDidChange)]) { _ in adapter.refresh() }
        defer { observer.stop() }
        let tokyo = try #require(TimeZone(identifier: "Asia/Tokyo"))
        zone.current.withLock { $0 = tokyo }
        events.post(name: .NSSystemTimeZoneDidChange, object: nil)
        #expect(source.refreshes == 1)
        // 08:00 UTC is 17:00 in Tokyo. Tomorrow at 09:00 is 16 hours away.
        adapter.handle(
            .init(
                action: .snooze(.tomorrow), members: [ref("t-1", "o-1", 3)],
                notificationID: "reminder.o-1.3"))
        #expect(source.snoozed == ["o-1.3@1800057600"])
        #expect(source.completed.isEmpty)
    }

    /// The app's observers: each named notification reaches the handler,
    /// and none does after stop.
    @Test func systemEventsReachTheirHandler() {
        let first = NotificationCenter()
        let second = NotificationCenter()
        let wake = Notification.Name("test.wake")
        let zone = Notification.Name("test.zone")
        var seen: [Notification.Name] = []
        let events = SystemEvents([(first, wake), (second, zone)]) { seen.append($0) }
        first.post(name: wake, object: nil)
        second.post(name: zone, object: nil)
        first.post(name: zone, object: nil)
        #expect(seen == [wake, zone], "each center reports only the names asked of it")
        events.stop()
        first.post(name: wake, object: nil)
        #expect(seen.count == 2)
    }

    /// Quit stops the reconciling and leaves what the system holds
    /// (docs/architecture.md, "Lifecycle").
    @Test func quitLeavesTheScheduledRequests() async {
        source.alerts = IPC.ListAlertsResult(at: Timestamp(now), upcoming: [alert("t-1", "o-1", in: 600)])
        let adapter = adapter()
        await adapter.reconcile()
        adapter.stop()
        #expect(!adapter.hasPendingCheck)
        #expect(center.state.withLock { $0.pending } == ["reminder.o-1.1"], "the system may still deliver it")
        #expect(center.state.withLock { $0.removedPending }.isEmpty)
        source.alerts = IPC.ListAlertsResult(at: Timestamp(now))
        await adapter.reconcile()
        adapter.refresh()
        #expect(center.state.withLock { $0.pending } == ["reminder.o-1.1"], "nothing reconciles after Quit")
        #expect(source.refreshes == 0)
    }

    /// A wake, a new time zone or a step of the clock asks the core for
    /// the alerts again; the listing then reconciles.
    @Test func aSystemEventAsksForTheAlertsAgain() {
        let adapter = adapter()
        adapter.refresh()
        adapter.refresh()
        #expect(source.refreshes == 2)
    }
}
