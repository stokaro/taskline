import CryptoKit
import Foundation
import Observation
import UserNotifications

/// The user's notification choice for Taskline, as the system reports it.
public enum NotificationPermission: Sendable, Equatable {
    /// Taskline has not asked yet.
    case notDetermined
    case denied
    case authorized
    /// Delivered quietly to Notification Center until the user decides.
    case provisional

    public init(_ status: UNAuthorizationStatus) {
        switch status {
        case .authorized: self = .authorized
        case .provisional: self = .provisional
        case .denied: self = .denied
        case .notDetermined: self = .notDetermined
        @unknown default: self = .notDetermined
        }
    }

    /// Whether a notification would be delivered.
    public var allowsDelivery: Bool { self == .authorized || self == .provisional }
}

/// What the user did with a reminder notification. UNNotificationResponse
/// has no public initializer, so the delegate reduces each response to this
/// value, and tests send it the same way (the delegate seam).
public struct TaskNotificationResponse: Sendable, Equatable {
    public enum Action: Sendable, Equatable {
        /// The Complete button.
        case complete
        /// A Snooze button.
        case snooze(SnoozePreset)
        /// A click on the notification itself, which opens the task.
        case open
        /// The notification was dismissed: closed or cleared.
        case dismiss
    }

    public var action: Action
    /// The occurrences the notification stands for; none for the summary
    /// of missed alerts.
    public var members: [AlertRef]
    /// The identifier of the notification request.
    public var notificationID: String
    /// The alert time the notification was made for. A snooze keeps the
    /// identifier and moves the time, so the time tells the banner that
    /// fired again from the one before.
    public var alertAt: Date?

    public init(action: Action, members: [AlertRef], notificationID: String, alertAt: Date? = nil) {
        self.action = action
        self.members = members
        self.notificationID = notificationID
        self.alertAt = alertAt
    }

    /// The response for an action of a notification with userInfo, or nil
    /// when it is not one of Taskline's or not an action Taskline offers.
    public init?(actionIdentifier: String, userInfo: [AnyHashable: Any], notificationID: String) {
        guard let action = Action(identifier: actionIdentifier) else { return nil }
        if notificationID == AlertIdentifier.summary {
            self.init(action: action, members: [], notificationID: notificationID)
            return
        }
        guard let task = userInfo[TaskNotifications.taskIDKey] as? String, !task.isEmpty,
            let alerts = userInfo[TaskNotifications.alertsKey] as? [[String: Any]], !alerts.isEmpty
        else { return nil }
        var members: [AlertRef] = []
        for alert in alerts {
            guard let occurrence = alert[TaskNotifications.occurrenceKey] as? String, !occurrence.isEmpty,
                let generation = (alert[TaskNotifications.generationKey] as? NSNumber)?.int64Value, generation > 0
            else { return nil }
            members.append(AlertRef(taskID: task, occurrenceID: occurrence, generation: generation))
        }
        let alertAt = (userInfo[TaskNotifications.alertAtKey] as? NSNumber).map {
            Date(timeIntervalSince1970: $0.doubleValue)
        }
        self.init(action: action, members: members, notificationID: notificationID, alertAt: alertAt)
    }

    /// The idempotency key of the command the response asks for on one
    /// member. It is derived from the notification, its alert time, the
    /// action and the occurrence, so the system delivering one response
    /// twice, also across a relaunch, sends one command, which the core
    /// replays, while the same action on the banner of a later alert time,
    /// after a snooze, is a command of its own. A version 8 UUID (RFC 9562
    /// §5.8) of the SHA-256 of those values.
    public func idempotencyKey(for member: AlertRef) -> String {
        let time = alertAt.map { String(Int64(($0.timeIntervalSince1970 * 1000).rounded())) } ?? ""
        let name = [
            "taskline.notification-response", notificationID, time, action.identifier, member.taskID,
            member.occurrenceID, String(member.generation),
        ]
        var bytes = Array(SHA256.hash(data: Data(name.joined(separator: "\u{0}").utf8)).prefix(16))
        bytes[6] = (bytes[6] & 0x0F) | 0x80
        bytes[8] = (bytes[8] & 0x3F) | 0x80
        let uuid = bytes.withUnsafeBytes { $0.loadUnaligned(as: uuid_t.self) }
        return UUID(uuid: uuid).uuidString.lowercased()
    }
}

extension TaskNotificationResponse.Action {
    /// The action identifier the system reports.
    var identifier: String {
        switch self {
        case .complete: TaskNotifications.completeAction
        case .snooze(let preset): TaskNotifications.snoozeAction(preset)
        case .open: UNNotificationDefaultActionIdentifier
        case .dismiss: UNNotificationDismissActionIdentifier
        }
    }

    init?(identifier: String) {
        switch identifier {
        case TaskNotifications.completeAction: self = .complete
        case UNNotificationDefaultActionIdentifier: self = .open
        case UNNotificationDismissActionIdentifier: self = .dismiss
        default:
            guard let preset = SnoozePreset.allCases.first(where: { TaskNotifications.snoozeAction($0) == identifier })
            else { return nil }
            self = .snooze(preset)
        }
    }
}

/// A notification to hand to the system, in values that cross to the
/// notification center's queue; request is what the system receives.
public struct TaskNotificationRequest: Sendable, Equatable {
    public var identifier: String
    public var title: String
    public var body: String
    public var category: String
    /// The occurrences the notification stands for; none for the summary.
    public var members: [AlertRef]
    /// When the system shows it; nil, or a time that has come, shows it at
    /// once.
    public var fireAt: Date?
    /// The alert time the notification stands for, which its actions
    /// carry back; nil for the summary.
    public var alertAt: Date?

    public init(
        identifier: String, title: String, body: String, category: String, members: [AlertRef], fireAt: Date?,
        alertAt: Date? = nil
    ) {
        self.identifier = identifier
        self.title = title
        self.body = body
        self.category = category
        self.members = members
        self.fireAt = fireAt
        self.alertAt = alertAt
    }

    /// The trigger for fireAt at the time now: the first whole second at or
    /// after it, on the UTC calendar, so the notification follows the wall
    /// clock when it is set and never fires before its alert's time, when
    /// the core would not take an acknowledgement yet. Nil for a time that
    /// has come.
    public func trigger(now: Date) -> UNCalendarNotificationTrigger? {
        guard let fireAt, fireAt > now else { return nil }
        let second = Date(timeIntervalSince1970: fireAt.timeIntervalSince1970.rounded(.up))
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .gmt
        var parts = calendar.dateComponents([.year, .month, .day, .hour, .minute, .second], from: second)
        parts.calendar = calendar
        parts.timeZone = .gmt
        return UNCalendarNotificationTrigger(dateMatching: parts, repeats: false)
    }

    public func request(now: Date = Date()) -> UNNotificationRequest {
        let content = UNMutableNotificationContent()
        content.title = title
        content.body = body
        content.sound = .default
        content.categoryIdentifier = category
        if let task = members.first?.taskID {
            // The alerts of one task stay together in Notification Center.
            content.threadIdentifier = task
            var info: [String: Any] = [
                TaskNotifications.taskIDKey: task,
                TaskNotifications.alertsKey: members.map {
                    [
                        TaskNotifications.occurrenceKey: $0.occurrenceID,
                        TaskNotifications.generationKey: NSNumber(value: $0.generation),
                    ] as [String: Any]
                },
            ]
            if let alertAt { info[TaskNotifications.alertAtKey] = NSNumber(value: alertAt.timeIntervalSince1970) }
            content.userInfo = info
        }
        return UNNotificationRequest(identifier: identifier, content: content, trigger: trigger(now: now))
    }
}

/// The parts of UNUserNotificationCenter the adapter uses, so unit tests
/// can drive it without the system.
public protocol NotificationCenterClient: AnyObject, Sendable {
    func permission() async -> NotificationPermission
    /// Makes the system's request for permission and returns the answer.
    func requestPermission() async -> NotificationPermission
    func setNotificationCategories(_ categories: Set<UNNotificationCategory>)
    func schedule(_ notification: TaskNotificationRequest) async throws
    func pendingIdentifiers() async -> Set<String>
    func deliveredIdentifiers() async -> Set<String>
    func removePendingNotificationRequests(withIdentifiers identifiers: [String])
    func removeDeliveredNotifications(withIdentifiers identifiers: [String])
}

extension UNUserNotificationCenter: NotificationCenterClient {
    public func permission() async -> NotificationPermission {
        NotificationPermission(await notificationSettings().authorizationStatus)
    }

    public func requestPermission() async -> NotificationPermission {
        // The answer is in the settings; an error means the system did not
        // ask, and the settings say why.
        _ = try? await requestAuthorization(options: [.alert, .sound])
        return await permission()
    }

    public func schedule(_ notification: TaskNotificationRequest) async throws {
        try await add(notification.request())
    }

    public func pendingIdentifiers() async -> Set<String> {
        Set(await pendingNotificationRequests().map(\.identifier))
    }

    public func deliveredIdentifiers() async -> Set<String> {
        Set(await deliveredNotifications().map(\.request.identifier))
    }
}

/// Where the adapter reads the alerts and sends what a notification's
/// actions ask for. TaskStore is the real one; tests provide a fake.
@MainActor
public protocol AlertSource: AnyObject {
    /// The caller's open alerts as the core last listed them.
    var alerts: IPC.ListAlertsResult? { get }
    /// The authorized subset this device can still schedule.
    var deliveryAlerts: IPC.ListAlertsResult? { get }
    var deliverySuspended: Bool { get }
    var deliveryLedger: DeliveryLedger { get set }
    /// The occurrences with an action of the person that the core has not
    /// acknowledged yet.
    var answeredOccurrences: Set<String> { get }
    /// The tasks with a queued command that ends their alerts: a
    /// completion, a cancel, an archive or a delete.
    var leavingTasks: Set<String> { get }
    /// Lists the alerts again; the source tells its owner when it has.
    func refreshAlerts()
    /// Discards the cached listing and requests one taken after wake.
    func refreshAfterWake()
    func completeFromAlert(_ alert: AlertRef, key: String)
    func snooze(_ alert: AlertRef, until: Date, key: String)
    func acknowledge(_ alert: AlertRef, key: String)
}

extension AlertSource {
    public var deliveryAlerts: IPC.ListAlertsResult? { alerts }
    public var deliverySuspended: Bool { false }
}

/// The native notification adapter of docs/notifications.md: Swift owns the
/// permission, the categories, the requests and the callbacks; the core
/// owns the reminders. Each reconcile makes the system's requests match the
/// core's alert listing through a ``ReminderPlanner``, and each action of a
/// notification goes to the core with the occurrence and generation the
/// notification carries, so an old notification never acts on a newer
/// alert: the core answers it as stale.
@MainActor
@Observable
public final class TaskNotifications {
    nonisolated public static let category = "reminder"
    /// The category of the summary of missed alerts, which has no actions.
    nonisolated public static let summaryCategory = "reminder.missed"
    nonisolated public static let completeAction = "complete"
    nonisolated static let taskIDKey = "task_id"
    nonisolated static let alertsKey = "alerts"
    nonisolated static let alertAtKey = "alert_at"
    nonisolated static let occurrenceKey = "occurrence_id"
    nonisolated static let generationKey = "generation"

    nonisolated public static func snoozeAction(_ preset: SnoozePreset) -> String {
        switch preset {
        case .fifteenMinutes: "snooze.15m"
        case .oneHour: "snooze.1h"
        case .tomorrow: "snooze.tomorrow"
        }
    }

    /// The localized texts, which the app's String Catalog holds.
    public struct Texts: Sendable {
        public var complete: String
        public var snooze: @Sendable (SnoozePreset) -> String
        /// The body under a task's title.
        public var reminder: String
        /// The title of the summary for a number of tasks.
        public var missedTitle: @Sendable (Int) -> String
        /// The body of the summary: some titles and how many tasks in all.
        public var missedBody: @Sendable ([String], Int) -> String

        public init(
            complete: String, snooze: @escaping @Sendable (SnoozePreset) -> String, reminder: String,
            missedTitle: @escaping @Sendable (Int) -> String,
            missedBody: @escaping @Sendable ([String], Int) -> String
        ) {
            self.complete = complete
            self.snooze = snooze
            self.reminder = reminder
            self.missedTitle = missedTitle
            self.missedBody = missedBody
        }
    }

    /// The user's choice as last read; nil before the first reconcile.
    public private(set) var permission: NotificationPermission?
    /// How many requests the last reconcile could not hand to the system.
    public private(set) var failedRequests = 0

    @ObservationIgnored let center: any NotificationCenterClient
    @ObservationIgnored let source: any AlertSource
    @ObservationIgnored private let texts: Texts
    @ObservationIgnored private let planner: ReminderPlanner
    @ObservationIgnored private let now: @Sendable () -> Date
    @ObservationIgnored private let zone: @Sendable () -> TimeZone
    /// Shows the task of a notification the user clicked.
    @ObservationIgnored public var onOpen: @MainActor (_ taskID: String) -> Void = { _ in }
    /// Shows the reminders that are due, for a click on the summary.
    @ObservationIgnored public var onOpenDue: @MainActor () -> Void = {}
    @ObservationIgnored private var reconciling = false
    @ObservationIgnored private var reconcileAgain = false
    @ObservationIgnored private var timer: Task<Void, Never>?
    @ObservationIgnored private var stopped = false
    @ObservationIgnored private var sleeping = false
    // A center call may finish after both sleep and wake.
    @ObservationIgnored private var sleepGeneration = 0
    @ObservationIgnored private var submitting: [String] = []

    public init(
        center: any NotificationCenterClient, source: any AlertSource, texts: Texts,
        planner: ReminderPlanner = ReminderPlanner(), now: @escaping @Sendable () -> Date = Date.init,
        zone: @escaping @Sendable () -> TimeZone = { .current }
    ) {
        self.center = center
        self.source = source
        self.texts = texts
        self.planner = planner
        self.now = now
        self.zone = zone
    }

    /// Registers the reminder category with its four actions and the
    /// summary's category. The app does this at launch, before a response
    /// can arrive. No action brings the app forward: a click on the
    /// notification itself opens the task (docs/ux.md §2). A dismissal is
    /// reported, since closing an alert acknowledges it.
    public func register() {
        let actions =
            [UNNotificationAction(identifier: Self.completeAction, title: texts.complete, options: [])]
            + SnoozePreset.allCases.map {
                UNNotificationAction(identifier: Self.snoozeAction($0), title: texts.snooze($0), options: [])
            }
        center.setNotificationCategories([
            UNNotificationCategory(
                identifier: Self.category, actions: actions, intentIdentifiers: [], options: [.customDismissAction]),
            UNNotificationCategory(identifier: Self.summaryCategory, actions: [], intentIdentifiers: []),
        ])
    }

    // MARK: Reconcile

    /// A revoked or missing cache cannot provide a listing, including
    /// on the first launch after the helper invalidated it during quit.
    public func withdrawReplicaAlerts() async {
        let pending = await center.pendingIdentifiers()
        center.removePendingNotificationRequests(withIdentifiers: pending.filter(AlertIdentifier.isReminder).sorted())
        let delivered = await center.deliveredIdentifiers()
        center.removeDeliveredNotifications(withIdentifiers: delivered.filter(AlertIdentifier.isReminder).sorted())
    }

    /// Asks the core for the alerts again and reconciles when they arrive:
    /// after launch, a wake, a change of the time zone or of the clock, and
    /// when the permission may have changed (docs/notifications.md).
    public func refresh() {
        guard !stopped, !sleeping else { return }
        source.refreshAlerts()
    }

    /// Makes the system's requests match the alert listing. Calls that
    /// arrive while one runs are folded into one more run after it.
    public func reconcile() async {
        guard !stopped, !sleeping else { return }
        guard !reconciling else {
            reconcileAgain = true
            return
        }
        reconciling = true
        defer { reconciling = false }
        repeat {
            reconcileAgain = false
            await reconcileOnce()
        } while reconcileAgain && !stopped && !sleeping
    }

    private func reconcileOnce() async {
        let generation = sleepGeneration
        let permission = await center.permission()
        guard !stopped, generation == sleepGeneration else { return }
        self.permission = permission
        let pending = await center.pendingIdentifiers()
        let delivered = await center.deliveredIdentifiers()
        guard !stopped, generation == sleepGeneration, let alerts = source.deliveryAlerts else { return }
        let time = now()
        var plan = planner.plan(
            alerts: alerts,
            current: .init(
                pending: pending, delivered: delivered, ledger: source.deliveryLedger,
                answered: source.answeredOccurrences, leaving: source.leavingTasks,
                allowed: permission.allowsDelivery),
            now: time)
        center.removePendingNotificationRequests(withIdentifiers: plan.withdrawPending)
        center.removeDeliveredNotifications(withIdentifiers: plan.withdrawDelivered)
        let requests = requests(for: plan)
        var outstanding = Set(requests.map(\.identifier))
        defer { submitting.removeAll() }
        for request in requests {
            if request.fireAt != nil { submitting.append(request.identifier) }
            do {
                try await center.schedule(request)
                outstanding.remove(request.identifier)
            } catch {
                // All occurrences of a refused banner or summary need another try.
            }
            guard !stopped else { return }
            if source.deliverySuspended {
                // Invalidation can arrive while the notification center
                // accepts a request. Never repopulate the revoked ledger.
                await withdrawReplicaAlerts()
                return
            }
            if generation != sleepGeneration {
                // A request may have landed after sleep withdrew the others.
                center.removePendingNotificationRequests(withIdentifiers: [request.identifier])
                break
            }
        }
        let interrupted = generation != sleepGeneration
        let announcements = plan.announcements
        plan.ledger.deliveries.removeAll { delivery in
            if let banner = announcements[delivery] { return outstanding.contains(banner) }
            return delivery.state == .scheduled && (interrupted || outstanding.contains(delivery.id))
        }
        if source.deliveryLedger != plan.ledger { source.deliveryLedger = plan.ledger }
        guard !interrupted else { return }
        failedRequests = outstanding.count
        let retry = outstanding.isEmpty ? nil : time.addingTimeInterval(Self.retryDelay)
        schedule(check: [plan.nextCheck, retry].compactMap { $0 }.min(), from: time)
    }

    private func requests(for plan: ReminderPlan) -> [TaskNotificationRequest] {
        var requests = plan.post.map { request(for: $0) }
        if let summary = plan.summary {
            requests.append(
                TaskNotificationRequest(
                    identifier: AlertIdentifier.summary, title: texts.missedTitle(summary.count),
                    body: texts.missedBody(summary.titles, summary.count), category: Self.summaryCategory,
                    members: [], fireAt: nil))
        }
        return requests
    }

    /// How long after a request the system refused the adapter tries again.
    nonisolated static let retryDelay: TimeInterval = 60

    private func request(for post: ReminderPlan.Post) -> TaskNotificationRequest {
        TaskNotificationRequest(
            identifier: post.group.identifier, title: post.group.title, body: texts.reminder,
            category: Self.category, members: post.group.members, fireAt: post.fireAt, alertAt: post.group.at)
    }

    /// Lists the alerts again at the time, in place of an earlier wait.
    private func schedule(check: Date?, from time: Date) {
        timer?.cancel()
        timer = nil
        guard let check else { return }
        let delay = max(0.5, check.timeIntervalSince(time))
        timer = Task { [weak self] in
            try? await Task.sleep(for: .seconds(delay))
            guard !Task.isCancelled else { return }
            self?.refresh()
        }
    }

    /// The time the adapter waits for, for tests.
    var hasPendingCheck: Bool { timer != nil }

    // MARK: Permission

    /// Makes the system's request, as the banner's Allow button does, and
    /// reconciles with the answer. Never called at launch (docs/ux.md §2).
    public func requestPermission() async {
        permission = await center.requestPermission()
        await reconcile()
    }

    // MARK: Actions

    /// Acts on a response. Every command carries the occurrence and the
    /// generation of the notification, and a key derived from the
    /// response; the notification leaves the screen at once, and the core
    /// decides whether the action still applied.
    public func handle(_ response: TaskNotificationResponse) {
        guard !response.members.isEmpty else {
            // The summary: a click shows what is due; closing it changes
            // nothing, since no single alert was shown.
            if response.action == .open { onOpenDue() }
            return
        }
        switch response.action {
        case .complete:
            // Completing the task cancels every alert of it.
            let first = response.members[0]
            source.completeFromAlert(first, key: response.idempotencyKey(for: first))
        case .snooze(let preset):
            let until = preset.until(from: now(), in: zone())
            for member in response.members {
                source.snooze(member, until: until, key: response.idempotencyKey(for: member))
            }
        case .open:
            acknowledge(response)
            onOpen(response.members[0].taskID)
        case .dismiss:
            acknowledge(response)
        }
        center.removePendingNotificationRequests(withIdentifiers: [response.notificationID])
        center.removeDeliveredNotifications(withIdentifiers: [response.notificationID])
    }

    private func acknowledge(_ response: TaskNotificationResponse) {
        for member in response.members {
            source.acknowledge(member, key: response.idempotencyKey(for: member))
        }
    }

    // MARK: Sleep

    /// Withdraws the pending requests before the Mac sleeps. The system
    /// could show every request whose time passes during the sleep at
    /// once on wake, up to the whole horizon; without them, the reconcile
    /// after the wake finds those alerts missed and coalesces them
    /// (docs/notifications.md). A Mac that never wakes the app again shows
    /// them at the next launch.
    public func prepareForSleep() {
        guard !stopped, !sleeping else { return }
        sleeping = true
        sleepGeneration += 1
        reconcileAgain = false
        timer?.cancel()
        timer = nil
        var ledger = source.deliveryLedger
        let ids = ledger.forgetScheduled() + submitting
        guard !ids.isEmpty else { return }
        center.removePendingNotificationRequests(withIdentifiers: ids)
        source.deliveryLedger = ledger
    }

    /// Ask for a fresh listing even if the sleep notification was missed.
    public func wake() {
        guard !stopped else { return }
        sleeping = false
        source.refreshAfterWake()
    }

    // MARK: Quit

    /// Stops reconciling, as an explicit Quit asks (docs/architecture.md,
    /// "Lifecycle"). The requests the system already holds stay: it may
    /// still deliver them, and their actions start the app again.
    public func stop() {
        stopped = true
        timer?.cancel()
        timer = nil
    }
}

/// The delegate of UNUserNotificationCenter. It reduces each response to a
/// TaskNotificationResponse on the system's queue and delivers that to the
/// adapter. A response cannot be made outside the system, so the tests take
/// the same two steps: TaskNotificationResponse(actionIdentifier:userInfo:
/// notificationID:) with a notification's userInfo, then deliver(_:).
public final class TaskNotificationDelegate: NSObject, UNUserNotificationCenterDelegate, Sendable {
    private let notifications: TaskNotifications

    public init(notifications: TaskNotifications) {
        self.notifications = notifications
    }

    public func userNotificationCenter(
        _ center: UNUserNotificationCenter, didReceive response: UNNotificationResponse
    ) async {
        let request = response.notification.request
        guard
            let reduced = TaskNotificationResponse(
                actionIdentifier: response.actionIdentifier, userInfo: request.content.userInfo,
                notificationID: request.identifier)
        else { return }
        await deliver(reduced)
    }

    /// A notification that arrives while Taskline is frontmost still shows,
    /// in the list and as a banner, with its sound.
    public func userNotificationCenter(
        _ center: UNUserNotificationCenter, willPresent notification: UNNotification
    ) async -> UNNotificationPresentationOptions {
        [.banner, .list, .sound]
    }

    /// Hands a reduced response to the adapter.
    public func deliver(_ response: TaskNotificationResponse) async {
        await notifications.handle(response)
    }
}
