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
        store.followsAlerts = true
        let notifications = TaskNotifications(center: center, source: store, texts: SmokeCore.texts)
        store.onAlerts = { Task { await notifications.reconcile() } }
        let delegate = TaskNotificationDelegate(notifications: notifications)
        center.delegate = delegate
        defer {
            center.delegate = nil
            notifications.stop()
        }
        notifications.register()
        let categories = await center.notificationCategories()
        let category = try #require(categories.first { $0.identifier == TaskNotifications.category })
        #expect(
            category.actions.map(\.identifier) == [
                TaskNotifications.completeAction, "snooze.15m", "snooze.1h", "snooze.tomorrow",
            ])
        #expect(category.actions.allSatisfy { !$0.options.contains(.foreground) }, "no action opens the app")

        // A reminder two seconds ahead: the adapter hands it to the system,
        // and the system delivers it.
        let task = try await core.capture("Water the plants")
        try #require(store.addReminder(to: task.id, at: Date().addingTimeInterval(2)) != nil)
        var delivered: UNNotification?
        await eventually("the system did not deliver the reminder", timeout: .seconds(30)) {
            delivered = await center.deliveredNotifications().first { $0.request.content.threadIdentifier == task.id }
            return delivered != nil
        }
        let notification = try #require(delivered)
        let identifier = notification.request.identifier
        #expect(AlertIdentifier.isReminder(identifier))
        #expect(notification.request.content.title == "Water the plants")
        #expect(notification.request.content.categoryIdentifier == TaskNotifications.category)

        // Snooze 15 Minutes, as UNUserNotificationCenter would report it
        // for this notification: the banner goes, and the same occurrence
        // is pending again under the same identifier.
        let snooze = try #require(
            TaskNotificationResponse(
                actionIdentifier: "snooze.15m", userInfo: notification.request.content.userInfo,
                notificationID: identifier),
            "the delivered notification does not name its occurrences")
        await delegate.deliver(snooze)
        await eventually("the snoozed reminder is pending again", timeout: .seconds(30)) {
            await center.pendingNotificationRequests().contains { $0.identifier == identifier }
        }
        #expect(await center.deliveredNotifications().allSatisfy { $0.request.identifier != identifier })
        #expect(try await core.stored(task.id).revision == task.revision, "a snooze does not change the task")

        // Complete from the old banner completes the task and withdraws
        // what was scheduled.
        let complete = try #require(
            TaskNotificationResponse(
                actionIdentifier: TaskNotifications.completeAction, userInfo: notification.request.content.userInfo,
                notificationID: identifier))
        await delegate.deliver(complete)
        await eventually("the completion is acknowledged", timeout: .seconds(30)) { store.pendingCount == 0 }
        let completed = try await core.stored(task.id)
        #expect(completed.status == .completed)
        await eventually("the pending reminder is withdrawn") {
            await center.pendingNotificationRequests().allSatisfy { $0.identifier != identifier }
        }

        // An old notification never undoes a later change: after a reopen
        // elsewhere, its Complete is stale and the task stays open.
        try await core.reopenElsewhere(completed)
        let again = TaskNotificationResponse(
            action: .complete, members: complete.members, notificationID: identifier + ".again")
        await delegate.deliver(again)
        await eventually("the stale completion is answered", timeout: .seconds(30)) { store.pendingCount == 0 }
        #expect(try await core.stored(task.id).status == .open)
        #expect(store.notices.isEmpty, "a stale action is not an error")
    }
}
