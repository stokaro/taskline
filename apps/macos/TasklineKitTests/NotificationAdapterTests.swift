import Foundation
import Synchronization
import Testing
import UserNotifications

@testable import TasklineKit

/// A notification center that records what the adapter asks of it.
final class FakeNotificationCenter: NotificationCenterClient {
    /// A registered action, as plain values.
    struct Action: Equatable, Sendable {
        var identifier: String
        var title: String
        var foreground: Bool
    }

    struct State {
        var permission: NotificationPermission = .authorized
        /// The registered categories and their actions.
        var categories: [String: [Action]] = [:]
        var scheduled: [TaskNotificationRequest] = []
        var removedPending: [String] = []
        var removedDelivered: [String] = []
    }

    let state = Mutex(State())

    init(permission: NotificationPermission = .authorized) {
        state.withLock { $0.permission = permission }
    }

    func permission() async -> NotificationPermission { state.withLock { $0.permission } }

    func setNotificationCategories(_ categories: Set<UNNotificationCategory>) {
        var registered: [String: [Action]] = [:]
        for category in categories {
            registered[category.identifier] = category.actions.map {
                Action(identifier: $0.identifier, title: $0.title, foreground: $0.options.contains(.foreground))
            }
        }
        state.withLock { $0.categories = registered }
    }

    func schedule(_ notification: TaskNotificationRequest) async throws {
        state.withLock { $0.scheduled.append(notification) }
    }

    func removePendingNotificationRequests(withIdentifiers identifiers: [String]) {
        state.withLock { $0.removedPending += identifiers }
    }

    func removeDeliveredNotifications(withIdentifiers identifiers: [String]) {
        state.withLock { $0.removedDelivered += identifiers }
    }
}

/// What the adapter's callbacks were asked to do.
@MainActor
final class NotificationCalls {
    var completed: [String] = []
    var keys: [String] = []
    var opened: [String] = []
}

@MainActor
@Suite("Notification adapter")
struct NotificationAdapterTests {
    let center = FakeNotificationCenter()
    let calls = NotificationCalls()

    private func adapter(_ center: FakeNotificationCenter? = nil) -> TaskNotifications {
        TaskNotifications(
            center: center ?? self.center, completeTitle: "Выполнить",
            onComplete: { [calls] id, revision, key in
                calls.completed.append("\(id)@\(revision)")
                calls.keys.append(key)
            },
            onOpen: { [calls] id in calls.opened.append(id) })
    }

    @Test func registersTheCompleteAction() {
        adapter().register()
        let categories = center.state.withLock { $0.categories }
        #expect(
            categories == [
                TaskNotifications.category: [
                    .init(identifier: TaskNotifications.completeAction, title: "Выполнить", foreground: false)
                ]
            ], "one category with Complete, under the app's localized title, which does not open the app")
    }

    @Test func postsTheTaskWithItsRevision() async throws {
        let task = FakeCore.newTask(id: "t-1", title: "Water the plants")
        let outcome = try await adapter().post(task, after: .milliseconds(10))
        #expect(outcome == .posted(identifier: "task.t-1"))
        let scheduled = try #require(center.state.withLock { $0.scheduled }.first)
        #expect(scheduled.delay == 0.01)
        // What the system receives.
        let request = scheduled.request
        #expect(request.identifier == "task.t-1")
        #expect(request.content.title == "Water the plants")
        #expect(request.content.categoryIdentifier == TaskNotifications.category)
        #expect(request.content.userInfo["task_id"] as? String == "t-1")
        #expect((request.content.userInfo["revision"] as? NSNumber)?.int64Value == task.revision)
        let trigger = try #require(request.trigger as? UNTimeIntervalNotificationTrigger)
        #expect(trigger.timeInterval == 1, "the system's shortest interval")
        #expect(!trigger.repeats)
    }

    @Test(arguments: [NotificationPermission.denied, .notDetermined])
    func postsNothingWithoutPermission(_ permission: NotificationPermission) async throws {
        let center = FakeNotificationCenter(permission: permission)
        let outcome = try await adapter(center).post(FakeCore.newTask(id: "t-2", title: "Call the plumber"))
        #expect(outcome == .notAllowed(permission))
        #expect(center.state.withLock { $0.scheduled }.isEmpty, "the adapter never asks for permission itself")
    }

    @Test func completeQueuesTheCompletionAndWithdrawsTheNotification() {
        let response = TaskNotificationResponse(action: .complete, taskID: "t-3", revision: 7)
        adapter().handle(response)
        #expect(calls.completed == ["t-3@7"])
        #expect(calls.keys == [response.idempotencyKey])
        #expect(center.state.withLock { $0.removedPending } == ["task.t-3"])
        #expect(center.state.withLock { $0.removedDelivered } == ["task.t-3"])
    }

    /// One response delivered twice, also after a relaunch, sends one
    /// command: its key comes from the notification, the action and the
    /// revision, and is a UUID the core accepts as an idempotency key.
    @Test func aResponseDerivesItsKey() throws {
        let response = TaskNotificationResponse(action: .complete, taskID: "t-3", revision: 7)
        let key = response.idempotencyKey
        #expect(key == TaskNotificationResponse(action: .complete, taskID: "t-3", revision: 7).idempotencyKey)
        let named = TaskNotificationResponse(action: .complete, taskID: "t-3", revision: 7, notificationID: "task.t-3")
        #expect(key == named.idempotencyKey, "the identifier the adapter posts with")
        let uuid = try #require(UUID(uuidString: key))
        #expect(uuid.uuidString.lowercased() == key, "the lowercase canonical form")
        #expect(key[key.index(key.startIndex, offsetBy: 14)] == "8", "version 8")
        #expect("89ab".contains(key[key.index(key.startIndex, offsetBy: 19)]), "the RFC 9562 variant")

        let others = [
            TaskNotificationResponse(action: .complete, taskID: "t-3", revision: 8),
            TaskNotificationResponse(action: .complete, taskID: "t-4", revision: 7),
            TaskNotificationResponse(action: .open, taskID: "t-3", revision: 7),
            TaskNotificationResponse(action: .complete, taskID: "t-3", revision: 7, notificationID: "other"),
        ]
        #expect(Set(others.map(\.idempotencyKey)).count == others.count)
        #expect(!others.map(\.idempotencyKey).contains(key))
    }

    /// The delegate's two steps: reduce the action and the notification's
    /// userInfo as UNUserNotificationCenter reports them, then deliver.
    @Test func theDelegateReducesAResponse() async throws {
        let delegate = TaskNotificationDelegate(notifications: adapter())
        let info: [AnyHashable: Any] = ["task_id": "t-4", "revision": NSNumber(value: Int64(3))]
        let complete = try #require(
            TaskNotificationResponse(actionIdentifier: TaskNotifications.completeAction, userInfo: info))
        #expect(complete == TaskNotificationResponse(action: .complete, taskID: "t-4", revision: 3))
        let open = try #require(
            TaskNotificationResponse(actionIdentifier: UNNotificationDefaultActionIdentifier, userInfo: info))
        await delegate.deliver(complete)
        await delegate.deliver(open)
        #expect(calls.completed == ["t-4@3"])
        #expect(calls.opened == ["t-4"])

        // Not Taskline's: another action, another notification, no revision.
        #expect(
            TaskNotificationResponse(actionIdentifier: UNNotificationDismissActionIdentifier, userInfo: info) == nil)
        #expect(TaskNotificationResponse(actionIdentifier: "snooze", userInfo: info) == nil)
        #expect(
            TaskNotificationResponse(actionIdentifier: TaskNotifications.completeAction, userInfo: ["other": 1]) == nil)
        #expect(
            TaskNotificationResponse(actionIdentifier: TaskNotifications.completeAction, userInfo: ["task_id": "t-5"])
                == nil)
        #expect(
            TaskNotificationResponse(
                actionIdentifier: TaskNotifications.completeAction,
                userInfo: ["task_id": "t-6", "revision": NSNumber(value: 0)]) == nil)
    }

    @Test func permissionFollowsTheSystemStatus() {
        #expect(NotificationPermission(.authorized) == .authorized)
        #expect(NotificationPermission(.provisional).allowsDelivery)
        #expect(!NotificationPermission(.denied).allowsDelivery)
        #expect(!NotificationPermission(.notDetermined).allowsDelivery)
    }
}

@Suite("Dock icon policy")
struct DockIconPolicyTests {
    /// The defaults of one test. A suite named by an absolute path keeps
    /// its file at that path, here in a scratch directory, so a test never
    /// writes to ~/Library/Preferences, where removing a domain still
    /// leaves an empty file. The test removes the domain when it ends, and
    /// the directory goes with the test.
    private let scratch: ScratchDirectory
    private let suite: String

    init() throws {
        scratch = try ScratchDirectory()
        suite = scratch.path + "/defaults"
    }

    private func defaults(_ value: Any?) throws -> UserDefaults {
        let defaults = try #require(UserDefaults(suiteName: suite))
        if let value { defaults.set(value, forKey: DockIconPolicy.defaultsKey) }
        return defaults
    }

    private func removeSuite() {
        UserDefaults().removePersistentDomain(forName: suite)
    }

    @Test func showsTheIconByDefault() throws {
        defer { removeSuite() }
        var policy = DockIconPolicy(defaults: try defaults(nil))
        #expect(policy.showsDockIcon)
        #expect(policy.activation == .regular)
        policy.windowClosed("main")
        #expect(policy.activation == .regular)
    }

    /// With the icon hidden only the main window brings it back, while it is
    /// open; a launch argument gives the value as text.
    @Test(arguments: [false, true])
    func hidesTheIconUntilTheMainWindowOpens(asText: Bool) throws {
        defer { removeSuite() }
        var policy = DockIconPolicy(defaults: try defaults(asText ? "NO" : false))
        #expect(policy.activation == .accessory)
        policy.windowOpened("main")
        #expect(policy.activation == .regular)
        policy.windowOpened("main")
        policy.windowClosed("main")
        #expect(policy.activation == .accessory)
    }
}
