import Foundation
import Synchronization
import UserNotifications

/// A notification center that holds requests in memory and answers with a
/// fixed permission. A test build of the app uses it in place of the
/// system's when TASKLINE_NOTIFICATION_PERMISSION names a permission, so
/// the UI tests show the denied and the not-asked states on a runner whose
/// permission nobody can set (docs/quality-and-testing.md §5.1). The
/// release app and the Debug build ignore the variable, like
/// TaskStore.completedLinger.
public final class FixedNotificationCenter: NotificationCenterClient {
    public static let variable = "TASKLINE_NOTIFICATION_PERMISSION"

    private struct State {
        var permission: NotificationPermission
        var pending: [String: TaskNotificationRequest] = [:]
    }

    private let state: Mutex<State>
    /// What a request for permission is answered with.
    private let answer: NotificationPermission

    public init(permission: NotificationPermission, answer: NotificationPermission = .authorized) {
        state = Mutex(State(permission: permission))
        self.answer = answer
    }

    /// The center environment asks for in the app with the identifier
    /// bundleID: denied, notDetermined or authorized, in a test build only.
    public static func from(environment: [String: String], bundleID: String?) -> FixedNotificationCenter? {
        guard let bundleID, bundleID != CorePaths.releaseBundleID, bundleID != CorePaths.developmentBundleID else {
            return nil
        }
        switch environment[variable] {
        case "denied": return FixedNotificationCenter(permission: .denied, answer: .denied)
        case "notDetermined": return FixedNotificationCenter(permission: .notDetermined)
        case "authorized": return FixedNotificationCenter(permission: .authorized)
        default: return nil
        }
    }

    public func permission() async -> NotificationPermission { state.withLock { $0.permission } }

    public func requestPermission() async -> NotificationPermission {
        state.withLock { state in
            if state.permission == .notDetermined { state.permission = answer }
            return state.permission
        }
    }

    public func setNotificationCategories(_ categories: Set<UNNotificationCategory>) {}

    public func schedule(_ notification: TaskNotificationRequest) async throws {
        state.withLock { $0.pending[notification.identifier] = notification }
    }

    public func pendingIdentifiers() async -> Set<String> { state.withLock { Set($0.pending.keys) } }

    public func deliveredIdentifiers() async -> Set<String> { [] }

    public func removePendingNotificationRequests(withIdentifiers identifiers: [String]) {
        state.withLock { state in
            for identifier in identifiers { state.pending[identifier] = nil }
        }
    }

    public func removeDeliveredNotifications(withIdentifiers identifiers: [String]) {}
}
