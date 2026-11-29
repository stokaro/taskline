import Foundation
import TasklineKit
import Testing
import UserNotifications

/// One native notification with a Complete action, end to end except for
/// the click: the host has the permission, the system delivers the
/// notification, and its Complete action completes the task through the
/// core. A click on the banner's button cannot be automated without taking
/// over the screen; the test sends the action through the delegate's seam
/// instead, and the lane records the click as a gap.
/// The fixed test identifier whose notification permission the owner
/// allowed once (`make native-notifications-setup`).
private let granted = "com.stokaro.taskline.test.granted"

@MainActor
@Suite("Notification smoke, permission granted", .serialized)
struct GrantedSmokeTests {
    @Test func completesTheTaskThroughTheCore() async throws {
        #expect(Bundle.main.bundleIdentifier == granted, "the tests run in another host")
        let center = UNUserNotificationCenter.current()
        let permission = await center.permission()
        try #require(
            permission == .authorized,
            Comment(
                rawValue: "notifications are \(permission) for \(granted); "
                    + "run make native-notifications-setup and allow them"))

        try await SmokeCore.run { core in
            try await completeThroughTheCore(core, center: center)
        }
    }

    private func completeThroughTheCore(_ core: SmokeCore, center: UNUserNotificationCenter) async throws {
        let store = core.store
        let notifications = TaskNotifications(
            center: center, completeTitle: "Complete",
            onComplete: { id, revision, key in store.complete(id, atRevision: revision, key: key) })
        let delegate = TaskNotificationDelegate(notifications: notifications)
        center.delegate = delegate
        defer { center.delegate = nil }
        notifications.register()
        let categories = await center.notificationCategories()
        let category = try #require(categories.first { $0.identifier == TaskNotifications.category })
        #expect(category.actions.map(\.identifier) == [TaskNotifications.completeAction])
        #expect(category.actions.first?.options.contains(.foreground) == false, "Complete does not open the app")

        let task = try await core.capture("Water the plants")
        let identifier = TaskNotifications.identifier(of: task.id)
        #expect(try await notifications.post(task, after: .seconds(1)) == .posted(identifier: identifier))

        var delivered: UNNotification?
        await eventually("the system did not deliver the notification", timeout: .seconds(30)) {
            delivered = await center.deliveredNotifications().first { $0.request.identifier == identifier }
            return delivered != nil
        }
        let notification = try #require(delivered)
        #expect(notification.request.content.title == "Water the plants")
        #expect(notification.request.content.categoryIdentifier == TaskNotifications.category)
        // The Complete button, as UNUserNotificationCenter would report it
        // for this notification.
        let action = try #require(
            TaskNotificationResponse(
                actionIdentifier: TaskNotifications.completeAction, userInfo: notification.request.content.userInfo,
                notificationID: notification.request.identifier),
            "the delivered notification does not name its task and revision")
        #expect(action == TaskNotificationResponse(action: .complete, taskID: task.id, revision: task.revision))
        await delegate.deliver(action)
        await eventually("the completion is acknowledged", timeout: .seconds(30)) { store.pendingCount == 0 }
        let completed = try await core.stored(task.id)
        #expect(completed.status == .completed)
        await eventually("the notification is withdrawn") {
            await center.deliveredNotifications().allSatisfy { $0.request.identifier != identifier }
        }

        // An old notification never undoes a later change: after a reopen
        // elsewhere, its Complete is refused as a revision conflict.
        try await core.reopenElsewhere(completed)
        await delegate.deliver(action)
        await eventually("the stale completion is answered", timeout: .seconds(30)) { store.pendingCount == 0 }
        #expect(try await core.stored(task.id).status == .open)
        #expect(
            store.notices.contains {
                if case .changedElsewhere = $0.kind { return true }
                return false
            })
    }
}
