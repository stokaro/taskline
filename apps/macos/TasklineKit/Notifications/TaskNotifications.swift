import CryptoKit
import Foundation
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

/// What the user did with a task notification. UNNotificationResponse has
/// no public initializer, so the delegate reduces each response to this
/// value, and tests send it the same way (the delegate seam).
public struct TaskNotificationResponse: Sendable, Equatable {
    public enum Action: Sendable, Equatable {
        /// The Complete button.
        case complete
        /// A click on the notification itself, which opens the task.
        case open
    }

    public var action: Action
    public var taskID: String
    /// The task's revision when the notification was posted.
    public var revision: Int64
    /// The identifier of the notification request.
    public var notificationID: String

    /// notificationID defaults to the identifier the adapter posts the
    /// task's notification with.
    public init(action: Action, taskID: String, revision: Int64, notificationID: String? = nil) {
        self.action = action
        self.taskID = taskID
        self.revision = revision
        self.notificationID = notificationID ?? TaskNotifications.identifier(of: taskID)
    }

    /// The response for an action of a notification with userInfo, or nil
    /// when it is not a task notification or not an action Taskline offers.
    public init?(actionIdentifier: String, userInfo: [AnyHashable: Any], notificationID: String? = nil) {
        let action: Action
        switch actionIdentifier {
        case TaskNotifications.completeAction: action = .complete
        case UNNotificationDefaultActionIdentifier: action = .open
        default: return nil
        }
        guard let id = userInfo[TaskNotifications.taskIDKey] as? String, !id.isEmpty,
            let revision = (userInfo[TaskNotifications.revisionKey] as? NSNumber)?.int64Value, revision > 0
        else { return nil }
        self.init(action: action, taskID: id, revision: revision, notificationID: notificationID)
    }

    /// The idempotency key of the command the response asks for. It is
    /// derived from the notification, the action and the revision the
    /// notification showed, so the system delivering one response twice,
    /// also across a relaunch, sends one command, which the core replays.
    /// A version 8 UUID (RFC 9562 §5.8) of the SHA-256 of those values.
    public var idempotencyKey: String {
        let name = ["taskline.notification-response", notificationID, action.identifier, taskID, String(revision)]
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
        case .open: UNNotificationDefaultActionIdentifier
        }
    }
}

/// A task notification to post, in values that cross to the notification
/// center's queue; request is what the system receives.
public struct TaskNotificationRequest: Sendable, Equatable {
    public var identifier: String
    public var title: String
    public var taskID: String
    /// The task's revision, which a Complete action expects.
    public var revision: Int64
    /// Seconds until the system shows it; nil shows it at once.
    public var delay: TimeInterval?

    public var request: UNNotificationRequest {
        let content = UNMutableNotificationContent()
        content.title = title
        content.categoryIdentifier = TaskNotifications.category
        content.userInfo = [
            TaskNotifications.taskIDKey: taskID, TaskNotifications.revisionKey: NSNumber(value: revision),
        ]
        let trigger = delay.map { UNTimeIntervalNotificationTrigger(timeInterval: max(1, $0), repeats: false) }
        return UNNotificationRequest(identifier: identifier, content: content, trigger: trigger)
    }
}

/// The parts of UNUserNotificationCenter the adapter uses, so unit tests
/// can drive it without the system.
public protocol NotificationCenterClient: AnyObject, Sendable {
    func permission() async -> NotificationPermission
    func setNotificationCategories(_ categories: Set<UNNotificationCategory>)
    func schedule(_ notification: TaskNotificationRequest) async throws
    func removePendingNotificationRequests(withIdentifiers identifiers: [String])
    func removeDeliveredNotifications(withIdentifiers identifiers: [String])
}

extension UNUserNotificationCenter: NotificationCenterClient {
    public func permission() async -> NotificationPermission {
        NotificationPermission(await notificationSettings().authorizationStatus)
    }

    public func schedule(_ notification: TaskNotificationRequest) async throws {
        try await add(notification.request)
    }
}

/// The native notification adapter of docs/notifications.md: Swift owns the
/// category, the posting and the callbacks; the core owns the task. A
/// notification carries the task's ID and the revision it showed, and its
/// Complete action completes the task at that revision through the store's
/// outbox, so an old notification never undoes a later change made
/// elsewhere: the core refuses it as a revision conflict.
///
/// Scheduling reminders is P1-04b. Until then nothing in the app posts a
/// notification; the notification smoke tests post one.
@MainActor
public final class TaskNotifications {
    nonisolated public static let category = "task"
    nonisolated public static let completeAction = "complete"
    nonisolated static let taskIDKey = "task_id"
    nonisolated static let revisionKey = "revision"

    public enum PostOutcome: Sendable, Equatable {
        case posted(identifier: String)
        /// The user did not allow notifications; nothing was posted.
        case notAllowed(NotificationPermission)
    }

    let center: any NotificationCenterClient
    private let completeTitle: String
    private let onComplete: @MainActor (_ taskID: String, _ revision: Int64, _ key: String) -> Void
    /// Shows the task of a notification the user clicked.
    public var onOpen: @MainActor (_ taskID: String) -> Void

    /// completeTitle is the localized title of the Complete button, which the
    /// app's String Catalog holds.
    public init(
        center: any NotificationCenterClient, completeTitle: String,
        onComplete: @escaping @MainActor (_ taskID: String, _ revision: Int64, _ key: String) -> Void,
        onOpen: @escaping @MainActor (_ taskID: String) -> Void = { _ in }
    ) {
        self.center = center
        self.completeTitle = completeTitle
        self.onComplete = onComplete
        self.onOpen = onOpen
    }

    /// Registers the task category with its Complete action. The app does
    /// this at launch, before a response can arrive. Complete runs without
    /// bringing the app forward; snoozing arrives with reminders (P1-04b).
    public func register() {
        let complete = UNNotificationAction(identifier: Self.completeAction, title: completeTitle, options: [])
        center.setNotificationCategories([
            UNNotificationCategory(identifier: Self.category, actions: [complete], intentIdentifiers: [])
        ])
    }

    /// The notification identifier of a task, stable so a later
    /// notification replaces an earlier one and both can be withdrawn.
    nonisolated public static func identifier(of taskID: String) -> String { "task.\(taskID)" }

    /// Posts a notification for task after delay, or at once. It asks for
    /// nothing: without permission it reports why and posts nothing.
    public func post(_ task: IPC.TaskSummary, after delay: Duration? = nil) async throws -> PostOutcome {
        let permission = await center.permission()
        guard permission.allowsDelivery else { return .notAllowed(permission) }
        let identifier = Self.identifier(of: task.id)
        try await center.schedule(
            TaskNotificationRequest(
                identifier: identifier, title: task.title, taskID: task.id, revision: task.revision,
                delay: delay.map(Self.seconds)))
        return .posted(identifier: identifier)
    }

    /// Acts on a response: Complete queues the completion, with the key the
    /// response derives, and withdraws the task's notifications; a click
    /// opens the task.
    public func handle(_ response: TaskNotificationResponse) {
        switch response.action {
        case .complete:
            onComplete(response.taskID, response.revision, response.idempotencyKey)
            withdraw(response.taskID)
        case .open:
            onOpen(response.taskID)
        }
    }

    /// Removes the task's pending and delivered notifications.
    public func withdraw(_ taskID: String) {
        let identifier = Self.identifier(of: taskID)
        center.removePendingNotificationRequests(withIdentifiers: [identifier])
        center.removeDeliveredNotifications(withIdentifiers: [identifier])
    }

    nonisolated private static func seconds(_ duration: Duration) -> TimeInterval {
        let (seconds, attoseconds) = duration.components
        return TimeInterval(seconds) + TimeInterval(attoseconds) / 1e18
    }
}

/// The delegate of UNUserNotificationCenter. It reduces each response to a
/// TaskNotificationResponse on the system's queue and delivers that to the
/// adapter. A response cannot be made outside the system, so the smoke
/// tests take the same two steps: TaskNotificationResponse(actionIdentifier:
/// userInfo:) with a delivered notification's userInfo, then deliver(_:).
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
    /// in the list and as a banner.
    public func userNotificationCenter(
        _ center: UNUserNotificationCenter, willPresent notification: UNNotification
    ) async -> UNNotificationPresentationOptions {
        [.banner, .list]
    }

    /// Hands a reduced response to the adapter.
    public func deliver(_ response: TaskNotificationResponse) async {
        await notifications.handle(response)
    }
}
